package main

import (
	"bytes"
	"context"
	"database/sql"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"time"
	"unicode/utf16"

	_ "github.com/mattn/go-sqlite3"
	"github.com/mmcdole/gofeed"
)

func poll(ctx context.Context, c config, dir, bot string) error {
	state := filepath.Join(dir, ".niao-rss")
	if err := os.MkdirAll(state, 0700); err != nil {
		return err
	}
	lock, err := os.OpenFile(filepath.Join(state, "poll.lock"), os.O_CREATE|os.O_RDWR, 0600)
	if err != nil {
		return err
	}
	defer lock.Close()
	if err := syscall.Flock(int(lock.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		if errors.Is(err, syscall.EWOULDBLOCK) {
			return nil
		}
		return err
	}
	dbURL := url.URL{Scheme: "file", Path: filepath.Join(state, "feeds.sqlite3")}
	db, err := sql.Open("sqlite3", dbURL.String())
	if err != nil {
		return err
	}
	defer db.Close()
	if _, err = db.ExecContext(ctx, `CREATE TABLE IF NOT EXISTS initialized(feed TEXT PRIMARY KEY);
		CREATE TABLE IF NOT EXISTS seen(feed TEXT,key TEXT,PRIMARY KEY(feed,key))`); err != nil {
		return err
	}
	client := &http.Client{Timeout: 30 * time.Second}
	var failures []error
	for _, f := range c.Feeds {
		if err := ctx.Err(); err != nil {
			return err
		}
		if err := pollFeed(ctx, db, client, f, func(key, body string) error {
			source := "rss:" + f.Name
			if f.NotifyOnly {
				source = "rss-notify:" + f.Name
			}
			cmd := exec.CommandContext(ctx, bot, "enqueue", "--source", source, "--key", key)
			cmd.Dir = dir
			cmd.Stdin = strings.NewReader(body)
			cmd.Stderr = os.Stderr
			return cmd.Run()
		}); err != nil {
			failures = append(failures, fmt.Errorf("feed %q: %w", f.Name, err))
		}
	}
	return errors.Join(failures...)
}

func pollFeed(ctx context.Context, db *sql.DB, client *http.Client, f feed, enqueue func(string, string) error) error {
	req, err := http.NewRequestWithContext(ctx, "GET", f.URL, nil)
	if err != nil {
		return err
	}
	res, err := client.Do(req)
	if err != nil {
		return err
	}
	defer res.Body.Close()
	if res.StatusCode != 200 {
		return fmt.Errorf("HTTP %d", res.StatusCode)
	}
	const limit = 8 << 20
	raw, err := io.ReadAll(io.LimitReader(res.Body, limit+1))
	if err != nil {
		return err
	}
	if len(raw) > limit {
		return errors.New("feed exceeds 8 MiB")
	}
	parsed, err := gofeed.NewParser().Parse(bytes.NewReader(raw))
	if err != nil {
		return err
	}
	// Commit the baseline and its seen keys together, even for an empty feed.
	// If a later poll rolls back after enqueue, the outbox deduplicates its keys.
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	result, err := tx.ExecContext(ctx, "INSERT OR IGNORE INTO initialized(feed) VALUES(?)", f.Name)
	if err != nil {
		return err
	}
	first, err := result.RowsAffected()
	if err != nil {
		return err
	}
	for _, item := range parsed.Items {
		link := strings.TrimSpace(item.Link)
		if u, err := res.Request.URL.Parse(link); link != "" && err == nil && (u.Scheme == "https" || u.Scheme == "http") {
			link = u.String()
		} else {
			link = ""
		}
		key := strings.TrimSpace(item.GUID)
		if key == "" {
			key = link
		}
		if key == "" {
			continue
		}
		result, err := tx.ExecContext(ctx, "INSERT OR IGNORE INTO seen(feed,key) VALUES(?,?)", f.Name, key)
		if err != nil {
			return err
		}
		added, err := result.RowsAffected()
		if err != nil {
			return err
		}
		if first == 1 || added == 0 {
			continue
		}
		title := strings.Join(strings.Fields(item.Title), " ")
		// Preserve the fetch URL intact when an entry has a very long headline.
		units := utf16.Encode([]rune(title))
		titleLimit := max(0, min(300, 1999-len(utf16.Encode([]rune(link)))))
		if len(units) > titleLimit {
			title = ""
			if titleLimit > 0 {
				title = string(utf16.Decode(units[:titleLimit-1])) + "…"
			}
		}
		body := strings.TrimSpace(title + "\n" + link)
		if body == "" {
			body = key
		}

		if err := enqueue(key, body); err != nil {
			return err
		}
	}
	return tx.Commit()
}
