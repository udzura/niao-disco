package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"

	"github.com/BurntSushi/toml"
	"github.com/joho/godotenv"
)

// Keep secrets in the environment. TOML configures the same runtime settings
// as the legacy .env file, so foreground commands and workers share one loader.
type fileSettings struct {
	Discord struct {
		Guild         string            `toml:"guild_id"`
		Channels      []string          `toml:"channel_ids"`
		Channel       string            `toml:"channel_id"`
		Owner         string            `toml:"owner_id"`
		TrustedIDs    []string          `toml:"trusted_user_ids"`
		MentionLimits map[string]int    `toml:"trusted_mention_limits"`
		LegacyTrusted map[string]string `toml:"trusted"`
	} `toml:"discord"`
	Local struct {
		StateDir          string `toml:"state_dir"`
		IOKitPowerMonitor bool   `toml:"iokit_power_monitor"`
	} `toml:"local"`
	Guest struct {
		Model string `toml:"model"`
	} `toml:"guest"`
	SQLite struct {
		WarnMiB *int64 `toml:"warn_mib"`
	} `toml:"sqlite"`
}

func loadSettings(path string) error {
	dotenv, err := godotenv.Read(".env")
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return errors.New("could not load .env; check its syntax and permissions")
	}
	if path == "" {
		path = dotenv["NIAO_CONFIG"]
	}
	explicit := path != ""
	if !explicit {
		path = "niao.toml"
	}
	var settings fileSettings
	meta, err := toml.DecodeFile(path, &settings)
	switch {
	case err == nil:
		if unknown := meta.Undecoded(); len(unknown) > 0 {
			return fmt.Errorf("%s: unknown setting %s", path, unknown[0])
		}
	case !explicit && errors.Is(err, os.ErrNotExist):
		// Existing installations may have only a .env file.
	default:
		return fmt.Errorf("load %s: %w", path, err)
	}
	if err := os.Setenv("NIAO_IOKIT_POWER_MONITOR", strconv.FormatBool(settings.Local.IOKitPowerMonitor)); err != nil {
		return err
	}
	channels, err := json.Marshal(settings.Discord.Channels)
	if err != nil {
		return err
	}
	if err := os.Setenv("NIAO_CHANNEL_IDS", string(channels)); err != nil {
		return err
	}
	ids := settings.Discord.TrustedIDs
	for id := range settings.Discord.LegacyTrusted {
		ids = append(ids, id)
	}
	limits, err := json.Marshal(settings.Discord.MentionLimits)
	if err != nil {
		return err
	}
	if err := os.Setenv("NIAO_TRUSTED_MENTION_LIMITS", string(limits)); err != nil {
		return err
	}
	trusted, err := json.Marshal(ids)
	if err != nil {
		return err
	}
	if err := os.Setenv("NIAO_TRUSTED_IDS", string(trusted)); err != nil {
		return err
	}
	values := map[string]string{
		"DISCORD_GUILD_ID":   settings.Discord.Guild,
		"DISCORD_CHANNEL_ID": settings.Discord.Channel,
		"DISCORD_OWNER_ID":   settings.Discord.Owner,
		"NIAO_GUEST_MODEL":   settings.Guest.Model,
		"NIAO_STATE_DIR":     settings.Local.StateDir,
	}
	if n := settings.SQLite.WarnMiB; n != nil {
		if *n <= 0 || *n >= (1<<43) {
			return fmt.Errorf("%s: sqlite.warn_mib must be a positive MiB threshold", path)
		}
		values["NIAO_DB_WARN_MIB"] = strconv.FormatInt(*n, 10)
	}
	for key, value := range values {
		if _, ok := os.LookupEnv(key); !ok && value != "" {
			if err := os.Setenv(key, value); err != nil {
				return err
			}
		}
	}
	if explicit {
		abs, err := filepath.Abs(path)
		if err != nil {
			return err
		}
		if err = os.Setenv("NIAO_CONFIG", abs); err != nil {
			return err
		}
	}
	for key, value := range dotenv {
		if _, ok := os.LookupEnv(key); !ok {
			if err := os.Setenv(key, value); err != nil {
				return err
			}
		}
	}
	return nil
}

// Codex runs subsequent commands in its own environment. Carry the profile in
// the command itself; setting it only on the notifier would select the default DB.
func noticeWithConfig(message, path string) string {
	if path == "" {
		return message
	}
	quoted := "'" + strings.ReplaceAll(path, "'", "'\"'\"'") + "'"
	return strings.ReplaceAll(message, "./niao-disco ", "./niao-disco --config "+quoted+" ")
}
