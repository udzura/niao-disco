package launchagent

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"text/template"
)

type Agent struct{ Label, StateDir, LogName string }

var agentTemplate = template.Must(template.New("agent").Parse(`<?xml version="1.0" encoding="UTF-8"?>
<!DOCTYPE plist PUBLIC "-//Apple//DTD PLIST 1.0//EN" "http://www.apple.com/DTDs/PropertyList-1.0.dtd">
<plist version="1.0"><dict>
<key>Label</key><string>{{html .Label}}</string>
<key>ProgramArguments</key><array><string>{{html .Exe}}</string><string>run</string><string>--config</string><string>{{html .Config}}</string></array>
<key>WorkingDirectory</key><string>{{html .Dir}}</string>
<key>StartInterval</key><integer>{{.Interval}}</integer>
<key>RunAtLoad</key><true/>
<key>StandardErrorPath</key><string>{{html .Log}}</string>
</dict></plist>
`))

type launchctl func(...string) (string, error)

func (a Agent) Manage(ctx context.Context, action, path, exe string, interval int) error {
	if runtime.GOOS != "darwin" {
		return errors.New("launchd management requires macOS")
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return err
	}
	ctl := func(args ...string) (string, error) {
		out, err := exec.CommandContext(ctx, "/bin/launchctl", args...).CombinedOutput()
		return string(out), err
	}
	return a.manageAgent(action, path, exe, interval, home, fmt.Sprintf("gui/%d", os.Getuid()), ctl)
}

func (a Agent) manageAgent(action, path, exe string, interval int, home, domain string, ctl launchctl) error {
	label := a.Label
	plist := filepath.Join(home, "Library", "LaunchAgents", label+".plist")
	target := domain + "/" + label
	current, err := os.ReadFile(plist)
	installed := err == nil
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	info, err := ctl("print", target)
	loaded := err == nil
	if err != nil && !strings.Contains(info, "Could not find service") {
		return fmt.Errorf("launchctl print: %w: %s", err, info)
	}
	call := func(args ...string) error {
		out, err := ctl(args...)
		if err != nil {
			return fmt.Errorf("launchctl %s: %w: %s", args[0], err, strings.TrimSpace(out))
		}
		return nil
	}
	switch action {
	case "status":
		overrides, err := ctl("print-disabled", domain)
		if err != nil {
			return fmt.Errorf("launchctl print-disabled: %w: %s", err, overrides)
		}
		disabled := false
		for line := range strings.Lines(overrides) {
			key, value, ok := strings.Cut(line, "=>")
			if ok && strings.TrimSpace(key) == `"`+label+`"` {
				disabled = strings.TrimSpace(value) == "disabled"
			}
		}
		fmt.Printf("installed=%t loaded=%t disabled=%t\n", installed, loaded, disabled)
		for line := range strings.Lines(info) {
			if strings.HasPrefix(line, "\tstate =") || strings.HasPrefix(line, "\tlast exit code =") {
				fmt.Println(strings.TrimSpace(line))
			}
		}
		return nil
	case "disable":
		if err := call("disable", target); err != nil {
			return err
		}
		if loaded {
			return call("bootout", target)
		}
		return nil
	case "enable":
		dir := filepath.Dir(path)
		state := filepath.Join(dir, a.StateDir)
		if err := os.MkdirAll(state, 0700); err != nil {
			return err
		}
		var b bytes.Buffer
		if err := agentTemplate.Execute(&b, struct {
			Label, Exe, Config, Dir, Log string
			Interval                     int
		}{label, exe, path, dir, filepath.Join(state, a.LogName), interval}); err != nil {
			return err
		}
		changed := !bytes.Equal(current, b.Bytes())
		if changed {
			if err := os.MkdirAll(filepath.Dir(plist), 0700); err != nil {
				return err
			}
			tmp, err := os.CreateTemp(filepath.Dir(plist), label+"-*.tmp")
			if err != nil {
				return err
			}
			defer os.Remove(tmp.Name())
			_, err = tmp.Write(b.Bytes())
			if err = errors.Join(err, tmp.Close()); err != nil {
				return err
			}
			if loaded {
				if err := call("bootout", target); err != nil {
					return err
				}
			}
			if err = os.Rename(tmp.Name(), plist); err != nil {
				return err
			}
		}
		if err := call("enable", target); err != nil {
			return err
		}
		if loaded && !changed {
			return nil
		}
		return call("bootstrap", domain, plist)
	default:
		return fmt.Errorf("unknown action %q", action)
	}
}
