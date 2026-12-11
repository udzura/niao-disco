package main

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/bwmarrin/discordgo"
)

func TestPowerNotificationsAcrossSleep(t *testing.T) {
	ctx := context.Background()
	c := config{guild: "1", channel: "2", dir: t.TempDir()}
	at := time.Unix(1000, 0)
	if err := recordPowerEvent(ctx, c, "wake", at); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(c.dir, "events.sqlite3")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("inactive listener created a database: %v", err)
	}
	lock, err := os.Create(filepath.Join(c.dir, "listen.lock"))
	if err != nil {
		t.Fatal(err)
	}
	defer lock.Close()
	if err := syscall.Flock(int(lock.Fd()), syscall.LOCK_EX); err != nil {
		t.Fatal(err)
	}
	for _, event := range []string{"sleep", "wake", "wake"} {
		if err := recordPowerEvent(ctx, c, event, at); err != nil {
			t.Fatal(err)
		}
	}

	s, err := openStore(c)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	d, err := discordgo.New("Bot test")
	if err != nil {
		t.Fatal(err)
	}
	var sent []string
	offline := true
	d.Client.Transport = transportFunc(func(r *http.Request) (*http.Response, error) {
		if offline {
			return nil, &net.OpError{Op: "dial", Err: syscall.ENETUNREACH}
		}
		var msg discordgo.MessageSend
		if err := json.NewDecoder(r.Body).Decode(&msg); err != nil {
			t.Fatal(err)
		}
		sent = append(sent, msg.Content)
		return &http.Response{StatusCode: 200, Header: http.Header{}, Body: io.NopCloser(strings.NewReader(`{"id":"42"}`))}, nil
	})
	if err := s.deliverNext(ctx, d); err != nil {
		t.Fatal(err)
	}
	if err := s.deliverNext(ctx, d); !errors.Is(err, sql.ErrNoRows) {
		t.Fatalf("wake overtook pending sleep: %v", err)
	}
	offline = false
	if _, err := s.Exec("UPDATE outbox SET retry_at=0"); err != nil {
		t.Fatal(err)
	}
	for range 2 {
		if err := s.deliverNext(ctx, d); err != nil {
			t.Fatal(err)
		}
	}
	if sent[0] != "🌙 <t:1000:t> にスリープに入るよ。" || sent[1] != "☀️ <t:1000:t> に復帰したよ！" {
		t.Fatal(sent)
	}
	if err := s.deliverNext(ctx, d); !errors.Is(err, sql.ErrNoRows) {
		t.Fatalf("duplicate notification: %v", err)
	}
}
