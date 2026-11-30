package launchagent

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestAgentLifecycle(t *testing.T) {
	agent := Agent{Label: "jp.niao.rss-watcher", StateDir: ".niao-rss", LogName: "watcher.log"}
	home := t.TempDir()
	path := filepath.Join(home, "news & events", "rss.toml")
	loaded := false
	var calls []string
	ctl := func(args ...string) (string, error) {
		if args[0] == "print" {
			if loaded {
				return "state = waiting", nil
			}
			return "Could not find service", errors.New("absent")
		}
		calls = append(calls, args[0])
		switch args[0] {
		case "bootstrap":
			data, err := os.ReadFile(args[2])
			if err != nil || !strings.Contains(string(data), "news &amp; events") {
				t.Fatal(string(data), err)
			}
			loaded = true
		case "bootout":
			loaded = false
		}
		return "", nil
	}
	for _, op := range []string{"enable", "enable", "disable", "disable", "enable"} {
		if err := agent.manageAgent(op, path, "/bin/watcher", 600, home, "gui/501", ctl); err != nil {
			t.Fatal(err)
		}
	}
	if got := strings.Join(calls, ","); got != "enable,bootstrap,enable,disable,bootout,disable,enable,bootstrap" {
		t.Fatal(got)
	}
	calls = nil
	if err := agent.manageAgent("enable", path, "/bin/watcher", 300, home, "gui/501", ctl); err != nil {
		t.Fatal(err)
	}
	if strings.Join(calls, ",") != "bootout,enable,bootstrap" {
		t.Fatal(calls)
	}
}
