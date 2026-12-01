package main

import (
	"context"
	"database/sql"
	"errors"
	"os"
	"path/filepath"
	"testing"
)

func TestNotifyPending(t *testing.T) {
	s, err := openStore(config{guild: "1", channel: "2", owner: "3", dir: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	if _, err = s.Exec(notificationSchema); err != nil {
		t.Fatal(err)
	}
	for _, e := range []event{
		{ID: "10", Guild: "1", Channel: "2", Author: "4", Role: "guest", Trigger: "mention"},
		{ID: "11", Guild: "1", Channel: "2", Author: "3", Role: "owner", Trigger: "mention", Content: "private message"},
	} {
		if _, err := s.record(e); err != nil {
			t.Fatal(err)
		}
	}
	dir := t.TempDir()
	t.Setenv("PATH", dir)
	cli := filepath.Join(dir, "codex")
	writeCLI := func(body string) {
		t.Helper()
		if err := os.WriteFile(cli, []byte("#!/bin/sh\n"+body), 0700); err != nil {
			t.Fatal(err)
		}
	}
	ctx := context.Background()
	writeCLI("exit 1")
	if err := notifyPending(ctx, s, "thread"); err == nil {
		t.Fatal("failed queue treated as delivered")
	}
	t.Setenv("EXPECTED_NOTICE", inboxNotice)
	writeCLI(`[ "$#" = 6 ] && [ "$1" = queue ] && [ "$2" = --thread ] && [ "$3" = thread ] && [ "$4" = --resume ] && [ "$5" = --message ] && [ "$6" = "$EXPECTED_NOTICE" ]`)
	if err := notifyPending(ctx, s, "thread"); err != nil {
		t.Fatal(err)
	}
	if err := notifyPending(ctx, s, "thread"); !errors.Is(err, sql.ErrNoRows) {
		t.Fatalf("unexpected second notice: %v", err)
	}
	if e, err := s.next("owner"); err != nil || e.ID != "11" {
		t.Fatalf("notification consumed event: %+v %v", e, err)
	}
}
