package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// Isolate settings loaded by the CLI (which normally starts a new process).
func settingsDirectory(t *testing.T) {
	t.Helper()
	t.Chdir(t.TempDir())
	for _, key := range []string{"NIAO_CHANNEL_IDS", "NIAO_CONFIG", "DISCORD_GUILD_ID", "DISCORD_CHANNEL_ID", "DISCORD_OWNER_ID", "DISCORD_BOT_TOKEN", "NIAO_STATE_DIR", "NIAO_GUEST_MODEL", "NIAO_DB_WARN_MIB", "NIAO_IOKIT_POWER_MONITOR"} {
		t.Setenv(key, "")
		if err := os.Unsetenv(key); err != nil {
			t.Fatal(err)
		}
	}
}

func TestFileSettingsPrecedence(t *testing.T) {
	settingsDirectory(t)
	t.Setenv("DISCORD_CHANNEL_ID", "9")
	if err := os.WriteFile(".env", []byte("DISCORD_GUILD_ID=1\nDISCORD_CHANNEL_ID=2\nDISCORD_OWNER_ID=3\nDISCORD_BOT_TOKEN=fixture"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile("niao.toml", []byte("[discord]\nguild_id='4'\nchannel_id='5'\nchannel_ids=['2','6','2']\n[local]\nstate_dir='state'\niokit_power_monitor=true\n[guest]\nmodel='tiny'\n[sqlite]\nwarn_mib=2"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := loadSettings(""); err != nil {
		t.Fatal(err)
	}
	c, err := readConfig()
	if err != nil || c.guild != "4" || c.channel != "9" || !c.watches("2") || !c.watches("6") || c.watches("9") || len(c.watched()) != 2 || c.owner != "3" || c.dir != "state" || !c.iokitPowerMonitor {
		t.Fatalf("config: %+v %v", c, err)
	}
	if n, err := warningThreshold(); n != 2*mib || err != nil {
		t.Fatalf("threshold: %d %v", n, err)
	}
	if os.Getenv("DISCORD_BOT_TOKEN") != "fixture" || os.Getenv("NIAO_GUEST_MODEL") != "tiny" {
		t.Fatal("missing token or model")
	}
}

func TestCustomConfigCLI(t *testing.T) {
	settingsDirectory(t)
	dir, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, "my bot.toml")
	if err := os.WriteFile(path, []byte("[local]\nstate_dir='custom-state'"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := run(t.Context(), []string{"local", "status", "--config", path}); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat("custom-state/local.lock"); err != nil {
		t.Fatal(err)
	}
	if os.Getenv("NIAO_CONFIG") != path {
		t.Fatal("missing worker config path")
	}
	msg := noticeWithConfig("run ./niao-disco next", path)
	if !strings.Contains(msg, "--config '"+path+"' next") {
		t.Fatal(msg)
	}
}

func TestMissingAndInvalidConfig(t *testing.T) {
	settingsDirectory(t)
	if err := loadSettings(""); err != nil {
		t.Fatal(err)
	}
	if err := loadSettings("missing.toml"); err == nil {
		t.Fatal("missing explicit file accepted")
	}
	for _, body := range []string{"[sqlite]\nwarn_mib=0", "[sqlite]\nwarn_mib='abc'", "[sqlite]\nwarn_mb=10", "[local"} {
		if err := os.WriteFile("niao.toml", []byte(body), 0600); err != nil {
			t.Fatal(err)
		}
		if err := loadSettings(""); err == nil {
			t.Fatalf("accepted %q", body)
		}
	}
}
