package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"sync"
	"syscall"
	"time"
)

// A STOP command requests a graceful shutdown. The server closes it after both
// workers have released their locks. Status uses the locks without connecting.
func runLocal(parent context.Context, s *store, thread string) error {
	d, err := discordSession()
	if err != nil {
		return err
	}
	ctx, cancel := context.WithCancel(parent)
	ready := make(chan struct{}, 2)
	result := make(chan error, 2)
	var wg sync.WaitGroup
	wg.Add(2)
	go func() { defer wg.Done(); result <- listen(ctx, s, d, ready) }()
	go func() { defer wg.Done(); result <- notifyOwner(ctx, s, thread, ready) }()
	defer func() { cancel(); wg.Wait() }()
	for i := 0; i < 2; i++ {
		select {
		case <-ready:
		case err := <-result:
			return err
		case <-ctx.Done():
			return nil
		}
	}
	if s.cfg.iokitPowerMonitor {
		stop, err := startLocalPowerMonitor(ctx, s, subscribeSystemPower)
		if err != nil {
			return fmt.Errorf("start IOKit power monitor: %w", err)
		}
		wg.Add(1)
		go func() {
			defer wg.Done()
			<-ctx.Done()
			stop()
		}()
	}
	path := filepath.Join(s.cfg.dir, "local.sock")
	// Both independent worker locks are held, so any previous socket is stale.
	if err := os.Remove(path); err != nil && !os.IsNotExist(err) {
		return err
	}
	server, err := net.Listen("unix", path)
	if err != nil {
		return err
	}
	defer server.Close()
	accepted := make(chan net.Conn)
	go func() {
		for {
			conn, err := server.Accept()
			if err != nil {
				return
			}
			conn.SetReadDeadline(time.Now().Add(time.Second))
			var request [5]byte
			_, err = io.ReadFull(conn, request[:])
			if err != nil || string(request[:]) != "STOP\n" {
				conn.Close()
				continue
			}
			select {
			case accepted <- conn:
			case <-ctx.Done():
				conn.Close()
			}
			return
		}
	}()
	select {
	case <-ctx.Done():
		return nil
	case err := <-result:
		return err
	case conn := <-accepted:
		defer conn.Close()
		server.Close()
		cancel()
		wg.Wait()
		return nil
	}
}

func workerRunning(dir, name string) (bool, error) {
	f, err := os.OpenFile(filepath.Join(dir, name+".lock"), os.O_RDWR, 0)
	if os.IsNotExist(err) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	defer f.Close()
	err = syscall.Flock(int(f.Fd()), syscall.LOCK_SH|syscall.LOCK_NB)
	if errors.Is(err, syscall.EWOULDBLOCK) {
		return true, nil
	}
	return false, err
}

func stopLocal(dir string) error {
	conn, err := net.DialTimeout("unix", filepath.Join(dir, "local.sock"), time.Second)
	if err != nil {
		return fmt.Errorf("cannot reach local manager (standalone listen/notify must be stopped separately): %w", err)
	}
	defer conn.Close()
	if _, err := io.WriteString(conn, "STOP\n"); err != nil {
		return err
	}
	conn.SetReadDeadline(time.Now().Add(30 * time.Second))
	_, err = io.Copy(io.Discard, conn)
	return err
}

func startLocal(dir, thread string) error {
	exe, err := os.Executable()
	if err != nil {
		return err
	}
	logfile, err := os.OpenFile(filepath.Join(dir, "local.log"), os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0600)
	if err != nil {
		return err
	}
	defer logfile.Close()
	cmd := exec.Command(exe, "local-run", thread)
	cmd.Stderr = logfile
	cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
	if err := cmd.Start(); err != nil {
		return err
	}
	done := make(chan error, 1)
	go func() { done <- cmd.Wait() }()
	timeout := time.NewTimer(45 * time.Second)
	defer timeout.Stop()
	tick := time.NewTicker(100 * time.Millisecond)
	defer tick.Stop()
	for {
		select {
		case err := <-done:
			return fmt.Errorf("local workers exited (%v); see %s", err, logfile.Name())
		case <-timeout.C:
			cmd.Process.Kill()
			<-done
			return fmt.Errorf("startup timed out; see %s", logfile.Name())
		case <-tick.C:
			if _, err := os.Stat(filepath.Join(dir, "local.sock")); err == nil {
				return nil
			}
		}
	}
}

func localCommand(args []string, configPath string) error {
	if len(args) == 0 {
		return errors.New("expected local start, stop, restart or status")
	}
	action := args[0]
	switch action {
	case "start", "restart", "stop", "status":
	default:
		return fmt.Errorf("unknown local action %q", action)
	}
	flags := flag.NewFlagSet("local "+action, flag.ContinueOnError)
	flags.StringVar(&configPath, "config", configPath, "settings file (default niao.toml)")
	var thread string
	if action == "start" || action == "restart" {
		flags.StringVar(&thread, "thread", "", "Codex thread UUID")
	}
	if err := flags.Parse(args[1:]); err != nil {
		return err
	}
	if flags.NArg() != 0 {
		return errors.New("unexpected local arguments")
	}
	if err := loadSettings(configPath); err != nil {
		return err
	}
	dir := stateDirectory()
	if err := os.MkdirAll(dir, 0700); err != nil {
		return err
	}
	lock, err := os.OpenFile(filepath.Join(dir, "local.lock"), os.O_CREATE|os.O_RDWR, 0600)
	if err != nil {
		return err
	}
	defer lock.Close()
	if err := syscall.Flock(int(lock.Fd()), syscall.LOCK_EX); err != nil {
		return err
	}
	l, err := workerRunning(dir, "listen")
	if err != nil {
		return err
	}
	n, err := workerRunning(dir, "notify")
	if err != nil {
		return err
	}
	threadPath := filepath.Join(dir, "local.thread")
	data, err := os.ReadFile(threadPath)
	if err != nil && !os.IsNotExist(err) {
		return err
	}
	saved := string(data)
	if action == "status" {
		iokit, err := workerRunning(dir, "power-iokit")
		if err != nil {
			return err
		}
		fmt.Printf("listen=%t notify=%t saved_thread=%s\niokit_power_monitor=%t\n", l, n, saved, iokit)
		return reportSQLiteSize(os.Stdout, dir)
	}
	if action != "stop" {
		if thread == "" {
			thread = saved
		}
		if thread == "" {
			thread = os.Getenv("CODEX_THREAD_ID")
		}
		if thread == "" {
			return errors.New("first start requires --thread UUID or CODEX_THREAD_ID")
		}
		if _, err := warningThreshold(); err != nil {
			return err
		}
		if _, err := readConfig(); err != nil {
			return err
		}
		if _, err := discordSession(); err != nil {
			return err
		}
		if _, err := exec.LookPath("codex"); err != nil {
			return err
		}
	}
	if l || n {
		if action == "start" {
			if l && n && thread == saved {
				if _, err := os.Stat(filepath.Join(dir, "local.sock")); err == nil {
					fmt.Println("already running")
					return nil
				}
			}
			return errors.New("workers already running; check local status before switching")
		}
		if err := stopLocal(dir); err != nil {
			return err
		}
	}
	if action == "stop" {
		fmt.Println("stopped")
		return nil
	}
	// Clear a socket left by an unclean exit before observing readiness.
	if err := os.Remove(filepath.Join(dir, "local.sock")); err != nil && !os.IsNotExist(err) {
		return err
	}
	if err := startLocal(dir, thread); err != nil {
		return err
	}
	tmp, err := os.CreateTemp(dir, ".thread-*")
	if err == nil {
		defer os.Remove(tmp.Name())
		_, err = tmp.WriteString(thread)
		closeErr := tmp.Close()
		if err == nil {
			err = closeErr
		}
		if err == nil {
			err = os.Rename(tmp.Name(), threadPath)
		}
	}
	if err != nil {
		return errors.Join(err, stopLocal(dir))
	}
	fmt.Printf("started listen and notify for %s\n", thread)
	return nil
}
