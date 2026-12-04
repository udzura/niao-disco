package main

import (
	"database/sql"
	"errors"
	"os"
	"path/filepath"
	"strconv"
	"testing"
	"time"
)

func TestTrustedMentionWindow(t *testing.T) {
	c := config{guild: "1", channel: "2", owner: "3", dir: t.TempDir(), trusted: []string{"4", "5"}, channels: []string{"2", "8"}}
	s, err := openStore(c)
	if err != nil {
		t.Fatal(err)
	}
	start := time.Now().Truncate(time.Millisecond)
	e := event{Guild: "1", Channel: "2", Author: "4", Role: "trusted", Trigger: "mention", Mentioned: true, Content: "example"}
	record := func(id int, when time.Time, want bool) {
		t.Helper()
		e.ID = strconv.Itoa(id)
		result, err := s.recordAt(e, when)
		if err != nil || result.accepted != want {
			t.Fatalf("%s accepted=%t want=%t: %v", e.ID, result.accepted, want, err)
		}
		if !result.limitUntil.IsZero() {
			t.Fatalf("unexpected limit feedback for %s", e.ID)
		}
	}
	record(100, start, true)
	record(100, start, false)
	for i := 1; i < 10; i++ {
		record(100+i, start.Add(time.Minute*time.Duration(i)), true)
	}
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	s, err = openStore(c)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	e.Channel = "8"
	e.ID = "110"
	result, err := s.recordAt(e, start.Add(5*time.Hour-time.Millisecond))
	if err != nil || result.accepted || !result.limitUntil.Equal(start.Add(mentionWindow)) {
		t.Fatal(result, err)
	}
	record(110, start.Add(5*time.Hour-time.Millisecond), false)
	if _, err := s.sessionMessage("110", "session"); !errors.Is(err, sql.ErrNoRows) {
		t.Fatal("blocked mention visible", err)
	}
	var pending int
	if err := s.QueryRow("SELECT pending FROM events WHERE id='110'").Scan(&pending); err != nil || pending != 0 {
		t.Fatal(pending, err)
	}
	// A burst wakes the safety reviewer once even after another rejection.
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "codex"), []byte("#!/bin/sh\ncase \"$6\" in *'11 回'*'local stop'*) exit 0;; *) exit 1;; esac\n"), 0700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", dir)
	if err := notifyMentionLimit(t.Context(), s, "thread"); err != nil {
		t.Fatal(err)
	}
	record(111, start.Add(5*time.Hour-time.Millisecond), false)
	if err := notifyMentionLimit(t.Context(), s, "thread"); !errors.Is(err, sql.ErrNoRows) {
		t.Fatal(err)
	}
	e.Author = "5"
	record(112, start, true)
	e.Author = "3"
	e.Role = "owner"
	for i := 120; i < 132; i++ {
		record(i, start, true)
	}
	e.Author = "4"
	e.Role = "trusted"
	e.Trigger = "ping"
	e.Mentioned = false
	record(132, start, true)
	e.Trigger = "mention"
	e.Mentioned = true
	record(133, start.Add(5*time.Hour), true)
	var count int
	var began int64
	if err := s.QueryRow("SELECT attempts,start_ms FROM trusted_mentions WHERE author='4'").Scan(&count, &began); err != nil || count != 1 || began != start.Add(5*time.Hour).UnixMilli() {
		t.Fatal(count, began, err)
	}
}

func TestIndividualMentionLimits(t *testing.T) {
	settingsDirectory(t)
	const settings = "[discord]\nguild_id='1'\nchannel_id='2'\nowner_id='3'\ntrusted_user_ids=['4','5']\n[discord.trusted_mention_limits]\n"
	for _, override := range []string{"'6'=30", "'4'=0", "'4'=2"} {
		if err := os.WriteFile("niao.toml", []byte(settings+override), 0600); err != nil {
			t.Fatal(err)
		}
		if err := loadSettings(""); err != nil {
			t.Fatal(err)
		}
		c, err := readConfig()
		if override != "'4'=2" {
			if err == nil {
				t.Fatalf("accepted %s", override)
			}
			continue
		}
		if err != nil {
			t.Fatal(err)
		}
		s, err := openStore(c)
		if err != nil {
			t.Fatal(err)
		}
		defer s.Close()
		start := time.Now()
		id := 100
		post := func(user string, when time.Time) recordResult {
			t.Helper()
			id++
			r, err := s.recordAt(event{ID: strconv.Itoa(id), Guild: "1", Channel: "2", Author: user, Role: "trusted", Mentioned: true, Trigger: "mention"}, when)
			if err != nil {
				t.Fatal(err)
			}
			return r
		}
		for _, tc := range []struct {
			user  string
			limit int
		}{{"4", 2}, {"5", 10}} {
			for range tc.limit {
				if !post(tc.user, start).accepted {
					t.Fatal(tc)
				}
			}
			r := post(tc.user, start)
			if r.accepted || r.limit != tc.limit || r.limitUntil.IsZero() {
				t.Fatal(tc, r)
			}
			if r = post(tc.user, start); r.accepted || !r.limitUntil.IsZero() {
				t.Fatal(r)
			}
		}
		s.cfg.mentionLimits["4"] = 30
		if post("4", start.Add(time.Hour)).accepted {
			t.Fatal("changed active window")
		}
		for range 30 {
			if !post("4", start.Add(mentionWindow)).accepted {
				t.Fatal("new limit not applied")
			}
		}
		if r := post("4", start.Add(mentionWindow)); r.limit != 30 {
			t.Fatal(r)
		}
	}
}

func TestMigrateActiveMentionWindow(t *testing.T) {
	c := config{guild: "1", channel: "2", dir: t.TempDir(), mentionLimits: map[string]int{"4": 30}}
	db, err := sql.Open("sqlite3", filepath.Join(c.dir, "events.sqlite3"))
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now().Truncate(time.Millisecond)
	_, err = db.Exec(`CREATE TABLE trusted_mentions(guild TEXT,channel TEXT,author TEXT,start_ms INTEGER,attempts INTEGER,notified_thread TEXT DEFAULT '',PRIMARY KEY(guild,channel,author));
	INSERT INTO trusted_mentions(guild,channel,author,start_ms,attempts) VALUES('1','2','4',?,10)`, now.UnixMilli())
	if err != nil {
		t.Fatal(err)
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	s, err := openStore(c)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	r, err := s.recordAt(event{ID: "101", Guild: "1", Channel: "2", Author: "4", Role: "trusted", Mentioned: true}, now)
	if err != nil || r.accepted || r.limit != 10 || !r.limitUntil.Equal(now.Add(mentionWindow)) {
		t.Fatal(r, err)
	}
}
