package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"log"
	"net/url"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"syscall"

	"github.com/BurntSushi/toml"
	"github.com/udzura/niao-disco/internal/launchagent"
)

var agent = launchagent.Agent{Label: "jp.niao.rss-watcher", StateDir: ".niao-rss", LogName: "watcher.log"}

type feed struct {
	Name, URL  string
	NotifyOnly bool `toml:"notify_only"`
}
type config struct {
	Interval int    `toml:"interval_seconds"`
	Feeds    []feed `toml:"feeds"`
}

func loadConfig(path string) (config, error) {
	c := config{Interval: 600}
	meta, err := toml.DecodeFile(path, &c)
	if err != nil {
		return c, err
	}
	if unknown := meta.Undecoded(); len(unknown) > 0 {
		return c, fmt.Errorf("unknown setting %s", unknown[0])
	}
	if c.Interval < 1 || c.Interval > 2147483647 || len(c.Feeds) == 0 {
		return c, errors.New("set a positive interval_seconds and at least one [[feeds]] subscription")
	}
	names := map[string]bool{}
	for _, f := range c.Feeds {
		u, err := url.Parse(f.URL)
		if strings.TrimSpace(f.Name) == "" || names[f.Name] || err != nil || u.Host == "" || (u.Scheme != "http" && u.Scheme != "https") {
			return c, fmt.Errorf("invalid feed name or URL, or repeated name: %q", f.Name)
		}
		names[f.Name] = true
	}
	return c, nil
}

func run(ctx context.Context, args []string) error {
	const usage = "usage: niao-rss-watcher {run|status|enable|disable} [--config rss.toml]"
	if len(args) == 0 {
		return errors.New(usage)
	}
	flags := flag.NewFlagSet(args[0], flag.ContinueOnError)
	p := flags.String("config", "rss.toml", "subscription settings")
	if err := flags.Parse(args[1:]); err != nil {
		return err
	}
	if flags.NArg() != 0 {
		return errors.New(usage)
	}
	path, err := filepath.Abs(*p)
	if err != nil {
		return err
	}
	switch args[0] {
	case "run", "enable":
		c, err := loadConfig(path)
		if err != nil {
			return err
		}
		exe, err := os.Executable()
		if err != nil {
			return err
		}
		bot := filepath.Join(filepath.Dir(exe), "niao-disco")
		if st, err := os.Stat(bot); err != nil || !st.Mode().IsRegular() || st.Mode().Perm()&0111 == 0 {
			return fmt.Errorf("build executable %s next to the watcher", bot)
		}
		if args[0] == "run" {
			return poll(ctx, c, filepath.Dir(path), bot)
		}
		return agent.Manage(ctx, "enable", path, exe, c.Interval)
	case "status", "disable":
		return agent.Manage(ctx, args[0], path, "", 0)
	default:
		return errors.New(usage)
	}
}

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	if err := run(ctx, os.Args[1:]); err != nil && !errors.Is(err, flag.ErrHelp) {
		log.Print(err)
		os.Exit(1)
	}
}
