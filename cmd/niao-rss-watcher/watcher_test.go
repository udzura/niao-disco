package main

import (
	"context"
	"database/sql"
	"errors"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

type transport func(*http.Request) (*http.Response, error)

func (f transport) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func TestPollFeed(t *testing.T) {
	db, err := sql.Open("sqlite3", ":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	_, err = db.Exec("CREATE TABLE initialized(feed TEXT PRIMARY KEY);CREATE TABLE seen(feed TEXT,key TEXT,PRIMARY KEY(feed,key))")
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	f := feed{"news", "https://example.org/atom"}
	xml := "<invalid"
	client := &http.Client{Transport: transport(func(r *http.Request) (*http.Response, error) {
		return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(xml)), Header: http.Header{}, Request: r}, nil
	})}
	var calls []string
	failing := false
	enqueue := func(key, body string) error {
		calls = append(calls, key)
		if failing {
			return errors.New("enqueue failed")
		}
		if body != "更新\nhttps://example.org/new" {
			t.Fatal(body)
		}
		return nil
	}
	if err := pollFeed(ctx, db, client, f, enqueue); err == nil {
		t.Fatal("invalid baseline accepted")
	}
	const start = `<feed xmlns="http://www.w3.org/2005/Atom"><entry><title>old</title><id>a</id></entry>`
	xml = start + "</feed>"
	if err := pollFeed(ctx, db, client, f, enqueue); err != nil || len(calls) != 0 {
		t.Fatal(calls, err)
	}
	xml = start + `<entry><title>更新</title><link href="/new"/></entry></feed>`
	failing = true
	if err := pollFeed(ctx, db, client, f, enqueue); err == nil {
		t.Fatal("failure lost")
	}
	failing = false
	for range 2 {
		if err := pollFeed(ctx, db, client, f, enqueue); err != nil {
			t.Fatal(err)
		}
	}
	if len(calls) != 2 || calls[0] != calls[1] || calls[0] != "https://example.org/new" {
		t.Fatal(calls)
	}
}

func TestAgentLifecycle(t *testing.T) {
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
		if err := manageAgent(op, path, "/bin/watcher", 600, home, "gui/501", ctl); err != nil {
			t.Fatal(err)
		}
	}
	if got := strings.Join(calls, ","); got != "enable,bootstrap,enable,disable,bootout,disable,enable,bootstrap" {
		t.Fatal(got)
	}
	calls = nil
	if err := manageAgent("enable", path, "/bin/watcher", 300, home, "gui/501", ctl); err != nil {
		t.Fatal(err)
	}
	if strings.Join(calls, ",") != "bootout,enable,bootstrap" {
		t.Fatal(calls)
	}
}
