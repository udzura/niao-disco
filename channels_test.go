package main

import (
	"database/sql"
	"errors"
	"testing"
	"time"
)

func TestSharedInboxAndNotificationChannels(t *testing.T) {
	s, err := openStore(config{guild: "1", channel: "2", channels: []string{"4", "5"}, owner: "3", dir: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	for _, e := range []event{
		{ID: "10", Channel: "2"}, {ID: "11", Channel: "4"}, {ID: "12", Channel: "5"},
	} {
		e.Guild, e.Author, e.Role, e.Trigger = "1", "3", "owner", "ping"
		if _, err := s.record(e); err != nil {
			t.Fatal(err)
		}
	}
	for _, id := range []string{"11", "12"} {
		e, err := s.currentMessage(id)
		if err != nil {
			t.Fatal(err)
		}
		history, err := s.conversation(id, "session")
		if err != nil || len(history) != 1 || history[0].ID != id {
			t.Fatal(history, err)
		}
		cursor, err := s.recoveryCursor(e.Channel, time.Now())
		if err != nil || cursor != id {
			t.Fatal(cursor, err)
		}
		if err := s.ackCurrent(id); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := s.next("session"); !errors.Is(err, sql.ErrNoRows) {
		t.Fatal(err)
	}
	for _, source := range []string{"rss:test", "github-poller"} {
		if err := s.enqueue(t.Context(), source, "key", "body"); err != nil {
			t.Fatal(err)
		}
		var channel string
		if err := s.QueryRow("SELECT channel FROM outbox WHERE source=?", source).Scan(&channel); err != nil || channel != "2" {
			t.Fatal(channel, err)
		}
	}
}
