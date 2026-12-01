package main

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/bwmarrin/discordgo"
)

func TestSizeWarningCycle(t *testing.T) {
	t.Setenv("NIAO_DB_WARN_MIB", "1")
	dir := t.TempDir()
	t.Setenv("PATH", dir)
	output := filepath.Join(dir, "requests")
	t.Setenv("REQUESTS", output)
	if err := os.WriteFile(filepath.Join(dir, "codex"), []byte("#!/bin/sh\nprintf '%s\\n' \"$6\" >> \"$REQUESTS\"\n"), 0700); err != nil {
		t.Fatal(err)
	}
	s, err := openStore(config{guild: "1", channel: "2", owner: "3", dir: dir})
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	ctx := context.Background()
	check := func(thread string) {
		t.Helper()
		if err := checkSizeWarning(ctx, s, thread, mib); err != nil {
			t.Fatal(err)
		}
	}
	execSQL := func(q string) {
		t.Helper()
		if _, err := s.Exec(q); err != nil {
			t.Fatal(err)
		}
	}
	id := func() string {
		t.Helper()
		var v string
		if err := s.QueryRow("SELECT id FROM size_warnings").Scan(&v); err != nil {
			t.Fatal(err)
		}
		return v
	}
	check("a")
	if _, err := os.Stat(output); !os.IsNotExist(err) {
		t.Fatalf("unexpected request: %v", err)
	}
	execSQL("CREATE TABLE load(x); INSERT INTO load VALUES(zeroblob(1100000))")
	check("a")
	check("a")
	first := id()
	b, err := os.ReadFile(output)
	if err != nil || strings.Count(string(b), "send-alert --id "+first) != 1 {
		t.Fatalf("queued prompts: %q %v", b, err)
	}
	check("b") // The new handler can pick up an undelivered warning.
	d, err := discordgo.New("Bot test")
	if err != nil {
		t.Fatal(err)
	}
	calls := 0
	d.Client.Transport = transportFunc(func(r *http.Request) (*http.Response, error) {
		calls++
		var msg discordgo.MessageSend
		if err := json.NewDecoder(r.Body).Decode(&msg); err != nil {
			t.Fatal(err)
		}
		if !strings.HasSuffix(r.URL.Path, "/channels/2/messages") || msg.Content != "Codex が作った通知" || msg.AllowedMentions == nil || msg.AllowedMentions.Parse == nil || len(msg.AllowedMentions.Parse) != 0 {
			t.Fatalf("unexpected alert %v", msg)
		}
		return &http.Response{StatusCode: 200, Header: http.Header{}, Body: io.NopCloser(strings.NewReader(`{"id":"42"}`))}, nil
	})
	if err = s.sendWarning(ctx, d, first, "Codex が作った通知"); err != nil {
		t.Fatal(err)
	}
	if err = s.sendWarning(ctx, d, first, "duplicate"); err == nil || calls != 1 {
		t.Fatal("duplicate send")
	}
	check("c")
	execSQL("DELETE FROM load")
	execSQL("VACUUM")
	check("c")
	execSQL("INSERT INTO load VALUES(zeroblob(1100000))")
	check("c")
	if id() == first {
		t.Fatal("old warning reused")
	}
	b, err = os.ReadFile(output)
	if err != nil || strings.Count(string(b), "send-alert --id ") != 3 {
		t.Fatalf("queued prompts: %q %v", b, err)
	}
}
