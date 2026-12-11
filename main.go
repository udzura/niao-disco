package main

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"log"
	"os"
	"os/signal"
	"strings"
	"syscall"
	"time"

	"github.com/bwmarrin/discordgo"
)

func run(ctx context.Context, args []string) error {
	const usage = "usage: niao-disco [--config PATH] local {start|stop|restart|status} [--thread UUID] | power-event {sleep|wake} | wake-thought --id ID < text | listen | notify [--thread UUID] | next [--wait 30s] | ack MESSAGE_ID | context --for MESSAGE_ID | lookup MESSAGE_ID_OR_LINK | send --reply-to MESSAGE_ID | enqueue --source SOURCE --key KEY < text | news-input --id ID | news-summary --id ID < text | send-alert --id ALERT_ID < text"
	global := flag.NewFlagSet("niao-disco", flag.ContinueOnError)
	configPath := os.Getenv("NIAO_CONFIG")
	global.StringVar(&configPath, "config", configPath, "settings file (default niao.toml)")
	global.Usage = func() { fmt.Fprintln(global.Output(), usage); global.PrintDefaults() }
	if err := global.Parse(args); err != nil {
		return err
	}
	args = global.Args()
	if len(args) == 0 {
		return errors.New(usage)
	}

	cmd := args[0]
	flags := flag.NewFlagSet(cmd, flag.ContinueOnError)
	flags.StringVar(&configPath, "config", configPath, "settings file (default niao.toml)")
	var wait time.Duration
	var target, thread, source, key string
	switch cmd {
	case "notify":
		flags.StringVar(&thread, "thread", os.Getenv("CODEX_THREAD_ID"), "Codex session to notify")
	case "next":
		flags.DurationVar(&wait, "wait", 0, "maximum time to wait for an owner event")
	case "context":
		flags.StringVar(&target, "for", "", "owner message ID")
	case "enqueue":
		flags.StringVar(&source, "source", "", "producer name")
		flags.StringVar(&key, "key", "", "stable item key")
	case "news-input", "news-summary":
		flags.StringVar(&target, "id", "", "news item ID")
	case "wake-thought":
		flags.StringVar(&target, "id", "", "wake notification ID")
	case "send-alert":
		flags.StringVar(&target, "id", "", "pending size warning ID")
	case "send":
		flags.StringVar(&target, "reply-to", "", "original Discord message ID")
	case "ack", "lookup", "listen", "local", "local-run", "power-event":
	default:
		return errors.New(usage)
	}
	if err := flags.Parse(args[1:]); err != nil {
		return err
	}
	positional := cmd == "ack" || cmd == "lookup" || cmd == "power-event"
	if (positional && flags.NArg() != 1) || (cmd != "local" && cmd != "local-run" && !positional && flags.NArg() != 0) || ((cmd == "send" || cmd == "send-alert" || cmd == "context" || cmd == "news-input" || cmd == "news-summary" || cmd == "wake-thought") && target == "") || wait < 0 {
		return errors.New(usage)
	}
	if cmd == "local" {
		return localCommand(flags.Args(), configPath)
	}
	if err := loadSettings(configPath); err != nil {
		return err
	}
	c, err := readConfig()
	if err != nil {
		return err
	}
	if cmd == "power-event" {
		return recordPowerEvent(ctx, c, flags.Arg(0), time.Now())
	}
	s, err := openStore(c)
	if err != nil {
		return err
	}
	defer s.Close()
	switch cmd {
	case "lookup":
		d, err := discordSession()
		if err != nil {
			return err
		}
		raw := flags.Arg(0)
		if snowflake(raw) {
			var channel string
			err := s.QueryRow(`SELECT channel FROM events WHERE guild=? AND id=?
				UNION ALL SELECT e.channel FROM replies r JOIN events e ON e.id=r.parent WHERE e.guild=? AND r.id=? LIMIT 1`, c.guild, raw, c.guild, raw).Scan(&channel)
			if err == nil {
				if !c.watches(channel) {
					return errors.New("message outside monitored channels")
				}
				raw = fmt.Sprintf("https://discord.com/channels/%s/%s/%s", c.guild, channel, raw)
			} else if !errors.Is(err, sql.ErrNoRows) {
				return err
			}
		}
		result, err := lookup(ctx, d, c, raw)
		if err != nil {
			return err
		}
		return json.NewEncoder(os.Stdout).Encode(result)
	case "local-run":
		if flags.NArg() != 1 {
			return errors.New("expected a thread ID")
		}
		return runLocal(ctx, s, flags.Arg(0))
	case "notify":
		return notifyOwner(ctx, s, thread, nil)
	case "ack":
		return s.ackCurrent(flags.Arg(0))
	case "next":
		deadline := time.Now().Add(wait)
		for {
			e, err := s.next("session")
			if err == nil {
				permission := ownerPolicy
				if e.Role == "trusted" {
					permission = trustedPolicy
				}
				return json.NewEncoder(os.Stdout).Encode(struct {
					event
					Permission string `json:"permission"`
					ResponseTo string `json:"respond_to_message_id"`
				}{e, permission, e.ID})
			}
			if !errors.Is(err, sql.ErrNoRows) {
				return err
			}
			left := time.Until(deadline)
			if left <= 0 {
				return nil
			}
			select {
			case <-ctx.Done():
				return ctx.Err()
			case <-time.After(min(left, 250*time.Millisecond)):
			}
		}
	case "listen":
		d, err := discordSession()
		if err != nil {
			return err
		}
		return listen(ctx, s, d, nil)
	case "context":
		messages, err := s.conversation(target, "session")
		if err != nil {
			return err
		}
		return json.NewEncoder(os.Stdout).Encode(messages)
	case "news-input":
		var input string
		if err := s.QueryRowContext(ctx, "SELECT body FROM outbox WHERE "+waitingNews+" AND nonce=?", c.guild, c.channel, target).Scan(&input); err != nil {
			return err
		}
		return json.NewEncoder(os.Stdout).Encode(struct {
			Body string `json:"body"`
		}{input})
	case "send", "send-alert", "enqueue", "news-summary", "wake-thought":
		body, err := io.ReadAll(io.LimitReader(os.Stdin, 8001))
		if err != nil {
			return err
		}
		if len(body) > 8000 {
			return errors.New("message too long")
		}
		if cmd == "wake-thought" {
			return s.finishWakeThought(ctx, target, string(body))
		}
		if cmd == "news-summary" {
			return s.finishNews(ctx, target, strings.TrimSuffix(string(body), "\n"))
		}
		if cmd == "enqueue" {
			return s.enqueue(ctx, source, key, strings.TrimSuffix(string(body), "\n"))
		}
		d, err := discordSession()
		if err != nil {
			return err
		}
		if cmd == "send-alert" {
			return s.sendWarning(ctx, d, target, strings.TrimSuffix(string(body), "\n"))
		}
		e, err := s.currentMessage(target)
		if err != nil {
			return fmt.Errorf("find original session message: %w", err)
		}
		return s.reply(ctx, d, e, strings.TrimSuffix(string(body), "\n"))
	}
	return nil
}

func main() {
	discordgo.Logger = func(_ int, _ int, format string, args ...interface{}) { log.Printf(format, args...) }
	ctx, cancel := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer cancel()
	if err := run(ctx, os.Args[1:]); err != nil && !errors.Is(err, flag.ErrHelp) {
		log.Print(err)
		os.Exit(1)
	}
}
