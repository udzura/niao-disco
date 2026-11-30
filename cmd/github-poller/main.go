package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"log"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"regexp"
	"strings"
	"syscall"

	"github.com/BurntSushi/toml"
	"github.com/joho/godotenv"
	"github.com/udzura/niao-disco/internal/launchagent"
)

var agent = launchagent.Agent{Label: "jp.niao.github-poller", StateDir: ".github-poller", LogName: "poller.log"}
var repoName = regexp.MustCompile(`^[a-zA-Z0-9-]{1,39}/[a-zA-Z0-9_.-]{1,100}$`)

type config struct {
	Repos    []string `toml:"repos"`
	Interval int      `toml:"interval_seconds"`
}

func load(path string) (config, error) {
	c := config{Interval: 3600}
	meta, err := toml.DecodeFile(path, &c)
	if err != nil {
		return c, err
	}
	if len(meta.Undecoded()) != 0 || c.Interval < 1 || c.Interval > 2147483647 || len(c.Repos) == 0 {
		return c, errors.New("expected repos and an optional positive interval_seconds")
	}
	seen := map[string]bool{}
	for i, name := range c.Repos {
		name = strings.ToLower(name)
		if !repoName.MatchString(name) || strings.HasSuffix(name, "/.") || strings.HasSuffix(name, "/..") || seen[name] {
			return c, fmt.Errorf("invalid or repeated owner/repo: %q", name)
		}
		c.Repos[i] = name
		seen[name] = true
	}
	return c, nil
}

func run(ctx context.Context, args []string) error {
	const usage = "usage: github-poller {run|enable|disable|status} [--config github-poller.toml]"
	if len(args) == 0 {
		return errors.New(usage)
	}
	flags := flag.NewFlagSet(args[0], flag.ContinueOnError)
	conf := flags.String("config", "github-poller.toml", "subscription settings")
	if err := flags.Parse(args[1:]); err != nil {
		return err
	}
	if flags.NArg() != 0 {
		return errors.New(usage)
	}
	path, err := filepath.Abs(*conf)
	if err != nil {
		return err
	}
	switch args[0] {
	case "disable", "status":
		return agent.Manage(ctx, args[0], path, "", 0)
	case "enable", "run":
	default:
		return errors.New(usage)
	}
	c, err := load(path)
	if err != nil {
		return err
	}
	exe, err := os.Executable()
	if err != nil {
		return err
	}
	bot := filepath.Join(filepath.Dir(exe), "niao-disco")
	if _, err := exec.LookPath(bot); err != nil {
		return fmt.Errorf("locate sibling niao-disco: %w", err)
	}
	if args[0] == "enable" {
		return agent.Manage(ctx, "enable", path, exe, c.Interval)
	}
	dir := filepath.Dir(path)
	token := os.Getenv("GITHUB_POLLER_TOKEN")
	if token == "" {
		settings, err := godotenv.Read(filepath.Join(dir, ".env"))
		if err != nil && !errors.Is(err, os.ErrNotExist) {
			return errors.New("could not read .env")
		}
		token = settings["GITHUB_POLLER_TOKEN"]
	}
	return poll(ctx, filepath.Join(dir, agent.StateDir), c.Repos, githubAPI{base: "https://api.github.com", token: token}, func(r report) error {
		cmd := exec.CommandContext(ctx, bot, "enqueue", "--source", r.Source, "--key", r.Key)
		cmd.Dir = dir
		cmd.Stdin = strings.NewReader(r.Body)
		cmd.Stderr = os.Stderr
		return cmd.Run()
	})
}

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	if err := run(ctx, os.Args[1:]); err != nil && !errors.Is(err, flag.ErrHelp) {
		log.Print(err)
		os.Exit(1)
	}
}
