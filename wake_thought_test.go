package main

import (
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/bwmarrin/discordgo"
)

func TestWakeThoughtThreshold(t *testing.T) {
	for _, tc := range []struct {
		name    string
		elapsed time.Duration
		want    int
	}{
		{"short", 4*time.Hour - time.Nanosecond, 0},
		{"exact", 4 * time.Hour, 1},
		{"overnight", 10 * time.Hour, 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c := config{guild: "1", channel: "2", dir: t.TempDir()}
			s, err := openStore(c)
			if err != nil {
				t.Fatal(err)
			}
			start := time.Unix(500, 123456789)
			if err := s.queuePowerTransition(t.Context(), "sleep", "sleep:500", "sleep", start); err != nil {
				t.Fatal(err)
			}
			if err := s.Close(); err != nil {
				t.Fatal(err)
			}
			s, err = openStore(c)
			if err != nil {
				t.Fatal(err)
			}
			defer s.Close()
			end := start.Add(tc.elapsed)
			for _, at := range []time.Time{end, end, end.Add(5 * time.Hour)} {
				if err := s.postPowerEvent(t.Context(), "wake", at); err != nil {
					t.Fatal(err)
				}
			}
			var count int
			if err := s.QueryRow("SELECT count(long_wake_id) FROM power_sleeps").Scan(&count); err != nil || count != tc.want {
				t.Fatal(count, err)
			}
		})
	}
}

func TestWakeThoughtDelivery(t *testing.T) {
	ctx := t.Context()
	s, err := openStore(config{guild: "1", channel: "2", dir: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	if _, err := s.Exec(notificationSchema); err != nil {
		t.Fatal(err)
	}
	// Upgrade while asleep: the last sleep exists only in the old outbox.
	if err := s.enqueue(ctx, "power", "sleep:100", "sleep"); err != nil {
		t.Fatal(err)
	}
	if err := s.postPowerEvent(ctx, "wake", time.Unix(14500, 0)); err != nil {
		t.Fatal(err)
	}
	if err := notifyWakeThought(ctx, s, "thread"); !errors.Is(err, sql.ErrNoRows) {
		t.Fatal(err)
	}
	d, err := discordgo.New("Bot test")
	if err != nil {
		t.Fatal(err)
	}
	var posted []string
	d.Client.Transport = transportFunc(func(r *http.Request) (*http.Response, error) {
		var msg discordgo.MessageSend
		if err := json.NewDecoder(r.Body).Decode(&msg); err != nil {
			t.Fatal(err)
		}
		posted = append(posted, msg.Content)
		return &http.Response{StatusCode: 200, Header: http.Header{}, Body: io.NopCloser(strings.NewReader(`{"id":"42"}`))}, nil
	})
	for range 2 {
		if err := s.deliverNext(ctx, d); err != nil {
			t.Fatal(err)
		}
	}
	var token string
	if err := s.QueryRow("SELECT nonce FROM outbox WHERE item_key='wake:14500'").Scan(&token); err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	t.Setenv("PATH", dir)
	script := fmt.Sprintf("#!/bin/sh\ncase \"$6\" in *今日の一言*'wake-thought --id %s'*) exit 0;; *) exit 1;; esac\n", token)
	if err := os.WriteFile(filepath.Join(dir, "codex"), []byte(script), 0700); err != nil {
		t.Fatal(err)
	}
	if err := notifyWakeThought(ctx, s, "thread"); err != nil {
		t.Fatal(err)
	}
	if err := notifyWakeThought(ctx, s, "thread"); !errors.Is(err, sql.ErrNoRows) {
		t.Fatal(err)
	}
	if err := s.finishWakeThought(ctx, token, "ひと息ついていこう。"); err != nil {
		t.Fatal(err)
	}
	if err := s.finishWakeThought(ctx, token, "もう一度"); !errors.Is(err, sql.ErrNoRows) {
		t.Fatal(err)
	}
	if err := s.deliverNext(ctx, d); err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(posted, []string{"sleep", "☀️ <t:14500:t> に復帰したよ！", "今日の一言\nひと息ついていこう。"}) {
		t.Fatal(posted)
	}
}
