package main

import (
	"database/sql"
	"errors"
	"os"
	"testing"

	"github.com/bwmarrin/discordgo"
)

func TestTrustedInboxIsolation(t *testing.T) {
	settingsDirectory(t)

	if err := os.WriteFile("niao.toml", []byte("[discord]\nguild_id='1'\nchannel_id='2'\nowner_id='3'\ntrusted_user_ids=['4','5']\n"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := loadSettings(""); err != nil {
		t.Fatal(err)
	}
	c, err := readConfig()
	if err != nil {
		t.Fatal(err)
	}
	s, err := openStore(c)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	for _, post := range []struct{ id, user, body, role string }{
		{"10", "3", "ping", "owner"}, {"11", "4", "hello", "trusted"}, {"12", "5", "ping", "trusted"}, {"13", "6", "ping", "guest"}, {"14", "4", "!chat hello", "trusted"}, {"15", "4", "ping", "trusted"},
	} {
		e, ok := classify(c, "9", nil, &discordgo.Message{ID: post.id, Author: &discordgo.User{ID: post.user}, GuildID: "1", ChannelID: "2", Content: post.body})
		if !ok || e.Role != post.role {
			t.Fatal(e)
		}
		if _, err := s.record(e); err != nil {
			t.Fatal(err)
		}
	}
	for scope, want := range map[string]string{"owner": "10", "4": "11", "5": "12", "guest": "13"} {
		if e, err := s.next(scope); err != nil || e.ID != want {
			t.Fatal(scope, e, err)
		}
	}
	if err := s.ack("12", "4"); err == nil {
		t.Fatal("cross-user ack")
	}
	if _, err := s.sessionMessage("10", "4"); !errors.Is(err, sql.ErrNoRows) {
		t.Fatal("owner reply target exposed", err)
	}
	history, err := s.conversation("15", "4")
	if err != nil || len(history) != 2 || history[0].ID != "11" || history[1].Role != "trusted" {
		t.Fatal(history, err)
	}
	if err := s.ack("13", "guest"); err != nil {
		t.Fatal(err)
	}
	if e, err := s.next("guest"); err != nil || e.ID != "14" {
		t.Fatal(e, err)
	}
	if err := s.ackCurrent("11"); err == nil {
		t.Fatal("acked wrong request")
	}
	for _, id := range []string{"10", "11", "12", "15"} {
		if _, err := s.currentMessage(id); err != nil {
			t.Fatal(id, err)
		}
		if id == "11" {
			if _, err := s.conversation("10", "session"); !errors.Is(err, sql.ErrNoRows) {
				t.Fatal("trusted read owner history", err)
			}
			if _, err := s.conversation("11", "session"); err != nil {
				t.Fatal(err)
			}

			if _, err := s.currentMessage("10"); err == nil {
				t.Fatal("wrong reply target permitted")
			}
		}
		if err := s.ackCurrent(id); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := s.next("session"); !errors.Is(err, sql.ErrNoRows) {
		t.Fatal(err)
	}
	if _, err := s.record(event{ID: "20", Guild: "1", Channel: "2", Author: "4", Role: "trusted", Trigger: "mention"}); err != nil {
		t.Fatal(err)
	}
	s.cfg.trusted = nil
	if _, err := s.next("session"); !errors.Is(err, sql.ErrNoRows) {
		t.Fatal("revoked event delivered", err)
	}
	if _, err := s.next("4"); !errors.Is(err, sql.ErrNoRows) {
		t.Fatal("revoked inbox exposed", err)
	}
}

func TestTrustedNotification(t *testing.T) {
	const thread = "aaaaaaaa-bbbb-4ccc-8ddd-eeeeeeeeeeee"
	s, err := openStore(config{guild: "1", channel: "2", owner: "3", dir: t.TempDir(), trusted: []string{"4"}})
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	if _, err := s.Exec(notificationSchema); err != nil {
		t.Fatal(err)
	}
	if _, err := s.record(event{ID: "12", Guild: "1", Channel: "2", Author: "4", Role: "trusted", Trigger: "mention"}); err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	t.Setenv("PATH", dir)
	t.Setenv("EXPECTED", thread)
	t.Setenv("EXPECTED_NOTICE", inboxNotice)
	if err := os.WriteFile(dir+"/codex", []byte("#!/bin/sh\n[ \"$3\" = \"$EXPECTED\" ] && [ \"$6\" = \"$EXPECTED_NOTICE\" ]"), 0700); err != nil {
		t.Fatal(err)
	}
	if err := notifyPending(t.Context(), s, thread); err != nil {
		t.Fatal(err)
	}
	if err := notifyPending(t.Context(), s, thread); !errors.Is(err, sql.ErrNoRows) {
		t.Fatal(err)
	}
}
