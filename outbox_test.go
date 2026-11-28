package main

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strings"
	"testing"

	"github.com/bwmarrin/discordgo"
)

func TestOutboxDelivery(t *testing.T) {
	ctx := context.Background()
	c := config{"1", "2", "3", t.TempDir()}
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
