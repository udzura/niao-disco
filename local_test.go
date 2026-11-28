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
	c := config{"1", "2", "3", t.TempDir()}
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
			if got, err := s.record(e); err != nil || got != want {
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
	s, err := openStore(config{"1", "2", "3", t.TempDir()})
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
