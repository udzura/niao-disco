package main

import (
	"context"
	"io"
	"net/http"
	"strings"
	"testing"

	"github.com/bwmarrin/discordgo"
)

func TestLiveLookup(t *testing.T) {
	c := config{guild: "1", channel: "2"}
	d, err := discordgo.New("Bot test")
	if err != nil {
		t.Fatal(err)
	}
	responses := map[string]string{
		"3":             `{"id":"3","type":11,"parent_id":"2","guild_id":"1"}`,
		"4":             `{"id":"4","type":0,"guild_id":"1"}`,
		"3/messages/11": `{"id":"11","channel_id":"3","message_reference":{"message_id":"10","channel_id":"3"}}`,
		"3/messages/10": `{"id":"10","message_snapshots":[{"message":{"content":"forwarded"}}]}`,
		"2/messages/3":  `{"id":"3","content":"","embeds":[{"description":"root text"}]}`,
	}
	d.Client.Transport = transportFunc(func(r *http.Request) (*http.Response, error) {
		_, path, _ := strings.Cut(r.URL.Path, "/channels/")
		raw, ok := responses[path]
		if !ok || r.Method != "GET" {
			t.Fatalf("unexpected request %s", r.URL)
		}
		return &http.Response{StatusCode: 200, Header: http.Header{}, Body: io.NopCloser(strings.NewReader(raw))}, nil
	})
	res, err := lookup(context.Background(), d, c, "https://discord.com/channels/1/3/11")
	if err != nil || len(res.Messages) != 2 || res.Messages[1].Forwarded[0].Content != "forwarded" || res.ThreadStarter.Embeds[0].Description != "root text" {
		t.Fatal(res, err)
	}
	for _, link := range []string{"https://discord.com/channels/1/4/11", "https://discord.com/channels/8/3/11", "../messages/11"} {
		if _, err := lookup(context.Background(), d, c, link); err == nil {
			t.Fatalf("accepted %s", link)
		}
	}
}
