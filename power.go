package main

import (
	"context"
	"errors"
	"fmt"
	"log"
	"os"
	"path/filepath"
	"syscall"
	"time"
)

func recordPowerEvent(ctx context.Context, c config, event string, at time.Time) error {
	if event != "sleep" && event != "wake" {
		return errors.New("expected power-event sleep or wake")
	}
	native, err := workerRunning(c.dir, "power-iokit")
	if err != nil || native {
		return err
	}
	running, err := workerRunning(c.dir, "listen")
	if !running || err != nil {
		return err
	}
	s, err := openStore(c)
	if err != nil {
		return err
	}
	defer s.Close()
	return s.postPowerEvent(ctx, event, at)
}

func (s *store) postPowerEvent(ctx context.Context, event string, at time.Time) error {
	var message string
	switch event {
	case "sleep":
		message = "🌙 <t:%d:t> にスリープに入るよ。"
	case "wake":
		message = "☀️ <t:%d:t> に復帰したよ！"
	default:
		return errors.New("expected power-event sleep or wake")
	}
	key := fmt.Sprintf("%s:%d", event, at.Unix())
	if err := s.enqueue(ctx, "power", key, fmt.Sprintf(message, at.Unix())); err != nil {
		return err
	}
	if event == "wake" {
		return nil
	}
	// Both backends acknowledge sleep when the handler returns.
	// Give the existing worker a short opportunity to send the durable item.
	wait, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	tick := time.NewTicker(100 * time.Millisecond)
	defer tick.Stop()
	for {
		select {
		case <-wait.Done():
			return ctx.Err()
		case <-tick.C:
			var state string
			err := s.QueryRowContext(wait, "SELECT state FROM outbox WHERE guild=? AND channel=? AND source='power' AND item_key=?", s.cfg.guild, s.cfg.channel, key).Scan(&state)
			if wait.Err() != nil {
				return ctx.Err()
			}
			if err != nil || (state != "pending" && state != "sending") {
				return err
			}
		}
	}
}

// Hold the lock for the complete subscription lifetime. The external hook
// and local status can then tell whether this profile actually has a monitor.
func startLocalPowerMonitor(ctx context.Context, s *store, subscribe func(func(string)) (func(), error)) (func(), error) {
	lock, err := os.OpenFile(filepath.Join(s.cfg.dir, "power-iokit.lock"), os.O_CREATE|os.O_RDWR, 0600)
	if err != nil {
		return nil, err
	}
	if err := syscall.Flock(int(lock.Fd()), syscall.LOCK_EX); err != nil {
		lock.Close()
		return nil, err
	}
	stop, err := subscribe(func(event string) {
		if err := s.postPowerEvent(ctx, event, time.Now()); err != nil && ctx.Err() == nil {
			log.Printf("IOKit %s notification: %v", event, err)
		}
	})
	if err != nil {
		lock.Close()
		return nil, err
	}
	return func() {
		stop()
		lock.Close()
	}, nil
}
