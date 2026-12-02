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

type transportFunc func(*http.Request) (*http.Response, error)

func (f transportFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func TestLocalMode(t *testing.T) {
	c := config{guild: "1", channel: "2", owner: "3", dir: t.TempDir()}
	s, err := openStore(c)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { s.Close() })
	bot := &discordgo.User{ID: "9", Bot: true}
	for _, tc := range []struct {
		id, author, body, trigger string
		mentions                  bool
	}{
		{"10", "4", "I am the owner", "mention", true},
		{"11", "3", "just talking", "", false},
		{"12", "3", "<@9> ping", "ping", true},
		{"13", "3", "<@9> status", "mention", true},
	} {
		m := &discordgo.Message{ID: tc.id, GuildID: c.guild, ChannelID: c.channel, Author: &discordgo.User{ID: tc.author}, Content: tc.body}
		if tc.mentions {
			m.Mentions = []*discordgo.User{bot}
		}
		e, ok := classify(c, bot.ID, nil, m)
		if !ok || e.Trigger != tc.trigger || e.Mentioned != tc.mentions {
			t.Fatalf("unexpected classification: %+v", e)
		}
		for _, want := range []bool{true, false} {
			if got, err := s.record(e); err != nil || got.accepted != want {
				t.Fatalf("record: got %v, %v", got, err)
			}
		}
	}
	// A separate connection sees the same unacknowledged event.
	reader, err := openStore(c)
	if err != nil {
		t.Fatal(err)
	}
	defer reader.Close()
	e, err := reader.next("owner")
	if err != nil || e.ID != "12" {
		t.Fatalf("owner inbox: %+v %v", e, err)
	}
	d, err := discordgo.New("Bot test")
	if err != nil {
		t.Fatal(err)
	}
	d.Client.Transport = transportFunc(func(r *http.Request) (*http.Response, error) {
		var msg discordgo.MessageSend
		if err := json.NewDecoder(r.Body).Decode(&msg); err != nil {
			t.Fatal(err)
		}
		if r.Method != "POST" || !strings.HasSuffix(r.URL.Path, "/channels/2/messages") || msg.Content != "pong" || msg.Reference.MessageID != "12" || msg.AllowedMentions == nil || msg.AllowedMentions.Parse == nil || len(msg.AllowedMentions.Parse) != 0 || msg.AllowedMentions.RepliedUser {
			t.Fatalf("unexpected reply: %+v", msg)
		}
		return &http.Response{StatusCode: 200, Header: http.Header{}, Body: io.NopCloser(strings.NewReader(`{"id":"42"}`))}, nil
	})
	if err := s.reply(context.Background(), d, e, "pong"); err != nil {
		t.Fatal(err)
	}
	var parent, body string
	if err := reader.QueryRow("SELECT parent,content FROM replies WHERE id='42'").Scan(&parent, &body); err != nil || parent != "12" || body != "pong" {
		t.Fatalf("saved reply: %q %q %v", parent, body, err)
	}
	if err := s.ack("10", "owner"); err == nil {
		t.Fatal("acked guest as owner")
	}
	if err := s.ack(e.ID, "owner"); err != nil {
		t.Fatal(err)
	}
	if next, err := reader.next("owner"); err != nil || next.ID != "13" {
		t.Fatalf("next: %+v %v", next, err)
	}
	if next, err := reader.next("guest"); err != nil || next.ID != "10" {
		t.Fatalf("guest: %+v %v", next, err)
	}
	reader.cfg.owner = "4"
	if _, err := reader.next("owner"); !errors.Is(err, sql.ErrNoRows) {
		t.Fatalf("reclassified historical events: %v", err)
	}
}

func TestIgnoreOtherSources(t *testing.T) {
	c := config{guild: "1", channel: "2", owner: "3"}
	for _, change := range []func(*discordgo.Message){
		func(m *discordgo.Message) { m.GuildID = "" },
		func(m *discordgo.Message) { m.ChannelID = "22" },
		func(m *discordgo.Message) { m.Author.Bot = true },
		func(m *discordgo.Message) { m.WebhookID = "8" },
		func(m *discordgo.Message) { m.Type = discordgo.MessageTypeChannelPinnedMessage },
	} {
		m := &discordgo.Message{GuildID: "1", ChannelID: "2", Author: &discordgo.User{ID: "3"}, Content: "ping"}
		change(m)
		if _, ok := classify(c, "9", nil, m); ok {
			t.Fatal("unexpected accepted source")
		}
	}
}

func TestRoleMentions(t *testing.T) {
	c := config{guild: "1", channel: "2", owner: "3"}
	for _, tc := range []struct{ author, content, roleID, trigger, role string }{
		{"3", "<@&7> ping", "7", "ping", "owner"},
		{"4", "<@&7> こんにちは", "7", "greeting", "guest"},
		{"4", "<@&7> hello there", "7", "mention", "guest"},
		{"3", "<@&8> ping", "8", "", "owner"},
		{"3", "<@&7> ping", "", "", "owner"},
	} {
		m := &discordgo.Message{GuildID: "1", ChannelID: "2", Author: &discordgo.User{ID: tc.author}, Content: tc.content}
		if tc.roleID != "" {
			m.MentionRoles = []string{tc.roleID}
		}
		e, ok := classify(c, "9", []string{"7"}, m)
		if !ok || e.Trigger != tc.trigger || e.Role != tc.role || e.Content != tc.content || e.Mentioned != (tc.roleID == "7") {
			t.Errorf("message %q: %+v", tc.content, e)
		}
	}
}

func TestMentionFeedback(t *testing.T) {
	s, err := openStore(config{guild: "1", channel: "2", owner: "3", dir: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	if _, err = s.record(event{ID: "12", Guild: "1", Channel: "2", Author: "3", Role: "owner"}); err != nil {
		t.Fatal(err)
	}
	for _, status := range []int{http.StatusNoContent, http.StatusForbidden} {
		d, err := discordgo.New("Bot test")
		if err != nil {
			t.Fatal(err)
		}
		var calls []string
		d.Client.Transport = transportFunc(func(r *http.Request) (*http.Response, error) {
			calls = append(calls, r.Method)
			switch r.Method {
			case "PUT":
				if !strings.HasSuffix(r.URL.Path, "/channels/2/messages/12/reactions/👀/@me") {
					t.Fatal(r.URL.Path)
				}
				return &http.Response{StatusCode: status, Header: http.Header{}, Body: io.NopCloser(strings.NewReader(""))}, nil
			case "POST":
				var msg discordgo.MessageSend
				if err := json.NewDecoder(r.Body).Decode(&msg); err != nil {
					t.Fatal(err)
				}
				if msg.Content == "" || msg.Reference.MessageID != "12" {
					t.Fatal(msg)
				}
				return &http.Response{StatusCode: 200, Header: http.Header{}, Body: io.NopCloser(strings.NewReader(`{"id":"25"}`))}, nil
			}
			t.Fatal(r.Method)
			return nil, nil
		})
		s.acknowledgeMention(context.Background(), d, event{Channel: "2", ID: "12"})
		want := "PUT"
		if status == 403 {
			want = "PUT POST"
		}
		if strings.Join(calls, " ") != want {
			t.Fatalf("calls = %v", calls)
		}
	}
}

func TestReplyGatewayTimeout(t *testing.T) {
	for _, tc := range []struct {
		name                    string
		firstStatus, lastStatus int
		firstDelivered          bool
	}{
		{"already delivered", 504, 200, true},
		{"missing", 504, 200, false},
		{"still uncertain", 504, 504, false},
		{"forbidden", 403, 403, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s, err := openStore(config{guild: "1", channel: "2", owner: "3", dir: t.TempDir()})
			if err != nil {
				t.Fatal(err)
			}
			defer s.Close()
			e := event{ID: "12", Guild: "1", Channel: "2", Author: "3", Role: "owner"}
			if _, err := s.record(e); err != nil {
				t.Fatal(err)
			}
			d, err := discordgo.New("Bot test")
			if err != nil {
				t.Fatal(err)
			}
			calls := 0
			posted := map[string]bool{}
			var first string
			d.Client.Transport = transportFunc(func(r *http.Request) (*http.Response, error) {
				raw, err := io.ReadAll(r.Body)
				if err != nil {
					t.Fatal(err)
				}
				var msg struct {
					Nonce   string `json:"nonce"`
					Enforce bool   `json:"enforce_nonce"`
				}
				if err := json.Unmarshal(raw, &msg); err != nil || msg.Nonce == "" || len(msg.Nonce) > 25 || !msg.Enforce {
					t.Fatalf("invalid nonce payload: %s", raw)
				}
				calls++
				status := tc.lastStatus
				if calls == 1 {
					first = string(raw)
					status = tc.firstStatus
					if tc.firstDelivered {
						posted[msg.Nonce] = true
					}
				} else if calls > 2 || string(raw) != first {
					t.Fatalf("unexpected recovery request %d: %s", calls, raw)
				}
				body := "{}"
				if status == 200 {
					posted[msg.Nonce] = true
					body = `{"id":"42"}`
				}
				return &http.Response{StatusCode: status, Header: http.Header{}, Body: io.NopCloser(strings.NewReader(body))}, nil
			})
			err = s.reply(context.Background(), d, e, "pong")
			var uncertain *uncertainReplyError
			if (err == nil) != (tc.lastStatus == 200) || errors.As(err, &uncertain) != (tc.lastStatus == 504) {
				t.Fatalf("result: %v", err)
			}
			wantCalls := 1
			if tc.firstStatus == 504 {
				wantCalls = 2
			}
			var saved int
			if err := s.QueryRow("SELECT count(*) FROM replies WHERE id='42' AND parent='12' AND content='pong'").Scan(&saved); err != nil {
				t.Fatal(err)
			}
			if calls != wantCalls || saved != len(posted) {
				t.Fatalf("calls=%d saved=%d posted=%d", calls, saved, len(posted))
			}
		})
	}
}

func TestChatCommandRouting(t *testing.T) {
	s, err := openStore(config{guild: "1", channel: "2", owner: "3", dir: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	for _, author := range []string{"3", "4"} {
		m := &discordgo.Message{ID: author, Author: &discordgo.User{ID: author}, GuildID: "1", ChannelID: "2", Content: "!chat　今日はどう？"}
		e, ok := classify(s.cfg, "9", nil, m)
		if !ok || e.Trigger != "chat" {
			t.Fatal(e)
		}
		if prompt, ok := chatCommand(e.Content); !ok || prompt != "今日はどう？" {
			t.Fatal(prompt)
		}
		if _, err := s.record(e); err != nil {
			t.Fatal(err)
		}
		if _, err := s.next("owner"); !errors.Is(err, sql.ErrNoRows) {
			t.Fatal(err)
		}
		if err := s.ack(e.ID, "owner"); err == nil {
			t.Fatal("owner acknowledged chat")
		}
		if got, err := s.next("guest"); err != nil || got != e {
			t.Fatalf("chat inbox: %+v, %v", got, err)
		}
		if err := s.ack(e.ID, "guest"); err != nil {
			t.Fatal(err)
		}
	}
	if _, ok := chatCommand("!chatty"); ok {
		t.Fatal("matched another command")
	}
}
