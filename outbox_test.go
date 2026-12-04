package main

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/bwmarrin/discordgo"
)

func TestOutboxDelivery(t *testing.T) {
	ctx := context.Background()
	c := config{guild: "1", channel: "2", owner: "3", dir: t.TempDir()}
	s, err := openStore(c)
	if err != nil {
		t.Fatal(err)
	}
	for _, body := range []string{"first", "duplicate"} {
		if err := s.enqueue(ctx, "feed", "key", body); err != nil {
			t.Fatal(err)
		}
	}
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	s, err = openStore(c)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	if err := s.enqueue(ctx, "feed", "other", "next"); err != nil {
		t.Fatal(err)
	}
	d, err := discordgo.New("Bot test")
	if err != nil {
		t.Fatal(err)
	}
	var nonce string
	if err := s.QueryRow("SELECT nonce FROM outbox WHERE item_key='key'").Scan(&nonce); err != nil {
		t.Fatal(err)
	}
	calls := 0
	d.Client.Transport = transportFunc(func(r *http.Request) (*http.Response, error) {
		var msg struct {
			discordgo.MessageSend
			Nonce   string
			Enforce bool `json:"enforce_nonce"`
		}
		if err := json.NewDecoder(r.Body).Decode(&msg); err != nil {
			t.Fatal(err)
		}
		if r.Method != "POST" || !strings.HasSuffix(r.URL.Path, "/channels/2/messages") || msg.Reference != nil || msg.AllowedMentions == nil || msg.AllowedMentions.Parse == nil || len(msg.AllowedMentions.Parse) != 0 || !msg.Enforce {
			t.Fatal(msg)
		}
		status, body := 200, `{"id":"42"}`
		calls++
		switch calls {
		case 1, 2:
			if msg.Content != "first" || msg.Nonce != nonce {
				t.Fatal(msg)
			}
			if calls == 1 {
				status = 504
				body = "{}"
			}
		case 3:
			if msg.Content != "next" || msg.Nonce == nonce {
				t.Fatal(msg)
			}
			return nil, errors.New("connection interrupted")
		default:
			t.Fatal("duplicate delivery")
		}
		return &http.Response{StatusCode: status, Header: http.Header{}, Body: io.NopCloser(strings.NewReader(body))}, nil
	})
	for range 2 {
		if err := s.deliverNext(ctx, d); err != nil {
			t.Fatal(err)
		}
	}
	if err := s.deliverNext(ctx, d); !errors.Is(err, sql.ErrNoRows) {
		t.Fatal(err)
	}
	var sent, uncertain int
	if err := s.QueryRow("SELECT count(*) FILTER (WHERE state='sent' AND message_id='42'), count(*) FILTER (WHERE state='uncertain') FROM outbox").Scan(&sent, &uncertain); err != nil || sent != 1 || uncertain != 1 || calls != 3 {
		t.Fatal(sent, uncertain, calls, err)
	}
}

func TestNewsWaitsForCodex(t *testing.T) {
	for _, tc := range []struct{ source, input, want string }{
		{"news", "original", "summary"},
		{"rss:example", "Title\nhttps://example.org/article", "Title\nsummary\nhttps://example.org/article"},
	} {
		t.Run(tc.source, func(t *testing.T) {
			ctx := context.Background()
			s, err := openStore(config{guild: "1", channel: "2", owner: "3", dir: t.TempDir()})
			if err != nil {
				t.Fatal(err)
			}
			defer s.Close()
			if _, err := s.Exec(notificationSchema); err != nil {
				t.Fatal(err)
			}
			if err := s.enqueue(ctx, tc.source, "a", tc.input); err != nil {
				t.Fatal(err)
			}
			// A pending item created by an older producer must wait too.
			if _, err := s.Exec("UPDATE outbox SET state='pending'"); err != nil {
				t.Fatal(err)
			}
			if err := s.deliverNext(ctx, nil); !errors.Is(err, sql.ErrNoRows) {
				t.Fatal(err)
			}
			dir := t.TempDir()
			if err := os.WriteFile(filepath.Join(dir, "codex"), []byte("#!/bin/sh\ncase \"$6\" in *サブエージェント*model=gpt-6.2-sol*reasoning_effort=xhigh*fork_turns=none*"+discordTone+"*news-summary*) exit 0;; *) exit 1;; esac\n"), 0700); err != nil {
				t.Fatal(err)
			}
			t.Setenv("PATH", dir)
			if err := notifyNews(ctx, s, "test"); err != nil {
				t.Fatal(err)
			}
			if err := notifyNews(ctx, s, "test"); !errors.Is(err, sql.ErrNoRows) {
				t.Fatal(err)
			}
			var token string
			if err := s.QueryRow("SELECT nonce FROM outbox").Scan(&token); err != nil {
				t.Fatal(err)
			}
			if tc.source == "rss:example" && s.finishNews(ctx, token, tc.input) == nil {
				t.Fatal("accepted unsummarized RSS input")
			}
			if err := s.finishNews(ctx, token, "summary"); err != nil {
				t.Fatal(err)
			}
			if err := s.finishNews(ctx, token, "overwrite"); err == nil {
				t.Fatal("replaced summary")
			}
			d, err := discordgo.New("Bot test")
			if err != nil {
				t.Fatal(err)
			}
			d.Client.Transport = transportFunc(func(r *http.Request) (*http.Response, error) {
				var msg discordgo.MessageSend
				if err := json.NewDecoder(r.Body).Decode(&msg); err != nil || msg.Content != tc.want {
					t.Fatal(msg.Content, err)
				}
				return &http.Response{StatusCode: 200, Header: http.Header{}, Body: io.NopCloser(strings.NewReader(`{"id":"42"}`))}, nil
			})
			if err := s.deliverNext(ctx, d); err != nil {
				t.Fatal(err)
			}
			if err := s.deliverNext(ctx, d); !errors.Is(err, sql.ErrNoRows) {
				t.Fatal(err)
			}
		})
	}
}

func TestGitHubPollerMentionsOnlyOwner(t *testing.T) {
	s, err := openStore(config{guild: "1", channel: "2", owner: "3", dir: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	d, err := discordgo.New("Bot test")
	if err != nil {
		t.Fatal(err)
	}
	d.Client.Transport = transportFunc(func(r *http.Request) (*http.Response, error) {
		var msg discordgo.MessageSend
		if err := json.NewDecoder(r.Body).Decode(&msg); err != nil {
			t.Fatal(err)
		}
		if msg.Content != "<@3> title @everyone <@4>" || msg.AllowedMentions == nil || len(msg.AllowedMentions.Parse) != 0 || strings.Join(msg.AllowedMentions.Users, ",") != "3" {
			t.Fatal(msg)
		}
		return &http.Response{StatusCode: 200, Header: http.Header{}, Body: io.NopCloser(strings.NewReader(`{"id":"42"}`))}, nil
	})
	ctx := context.Background()
	if err := s.enqueue(ctx, "github-poller", "example", "title @everyone <@4>"); err != nil {
		t.Fatal(err)
	}
	if err := s.deliverNext(ctx, d); err != nil {
		t.Fatal(err)
	}
}

func TestRSSRetryAfterModeChange(t *testing.T) {
	s, err := openStore(config{guild: "1", channel: "2", dir: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	for _, tc := range []struct{ first, retry, state string }{
		{"rss:blog", "rss-notify:blog", "summarizing"},
		{"rss-notify:blog", "rss:blog", "pending"},
	} {
		key := tc.state
		for _, source := range []string{tc.first, tc.retry} {
			if err := s.enqueue(t.Context(), source, key, "Title\nhttps://example.org/article"); err != nil {
				t.Fatal(err)
			}
		}
		var count int
		var state, source string
		if err := s.QueryRow("SELECT count(*),min(state),min(source) FROM outbox WHERE item_key=?", key).Scan(&count, &state, &source); err != nil || count != 1 || state != tc.state || source != tc.first {
			t.Fatal(tc, count, state, source, err)
		}
	}
}
