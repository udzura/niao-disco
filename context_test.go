package main

import (
	"database/sql"
	"errors"
	"slices"
	"strconv"
	"testing"

	"github.com/bwmarrin/discordgo"
)

func TestContextAfterHandoff(t *testing.T) {
	c := config{guild: "1", channel: "2", owner: "3", dir: t.TempDir()}
	s, err := openStore(c)
	if err != nil {
		t.Fatal(err)
	}
	post := func(id, author, channel, role string) {
		t.Helper()
		if _, err := s.record(event{ID: id, Guild: "1", Channel: channel, Author: author, Role: role, Content: "post " + id}); err != nil {
			t.Fatal(err)
		}
	}
	addReply := func(id, parent string) {
		t.Helper()
		if err := s.recordReply(id, parent, "reply "+id); err != nil {
			t.Fatal(err)
		}
	}
	// Older event payloads omit reply_to. Both an approval notice and a final
	// reply can be sent for one owner request.
	post("90", "3", "2", "owner")
	addReply("91", "90")
	addReply("92", "90")
	for i := 100; i <= 115; i++ {
		post(strconv.Itoa(i), "3", "2", "owner")
	}
	post("116", "4", "2", "guest")
	addReply("117", "116")
	post("118", "3", "8", "owner")
	addReply("119", "118")
	post("120", "5", "2", "owner")
	addReply("121", "120")
	m := &discordgo.Message{ID: "122", GuildID: "1", ChannelID: "2", Author: &discordgo.User{ID: "3"},
		Type: discordgo.MessageTypeReply, Content: "指摘の2点目は？", MessageReference: &discordgo.MessageReference{MessageID: "92"},
		ReferencedMessage: &discordgo.Message{Author: &discordgo.User{ID: "9", Bot: true}}}
	e, ok := classify(c, "9", nil, m)
	if !ok || e.Trigger != "reply" || e.ReplyTo != "92" {
		t.Fatalf("reply event: %+v", e)
	}
	if _, err := s.record(e); err != nil {
		t.Fatal(err)
	}
	addReply("123", "122")
	post("124", "3", "2", "owner")
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	reader, err := openStore(c)
	if err != nil {
		t.Fatal(err)
	}
	defer reader.Close()
	messages, err := reader.conversation("122", "owner")
	if err != nil {
		t.Fatal(err)
	}
	var ids []string
	for _, m := range messages {
		ids = append(ids, m.ID)
	}
	want := []string{"90", "92", "105", "106", "107", "108", "109", "110", "111", "112", "113", "114", "115", "122"}
	if !slices.Equal(ids, want) {
		t.Fatalf("history IDs: %v", ids)
	}
	if messages[1] != (conversationMessage{ID: "92", Role: "bot", ReplyTo: "90", Content: "reply 92"}) {
		t.Fatal(messages[1])
	}
	for _, id := range []string{"116", "118", "120", "999"} {
		if _, err := reader.conversation(id, "owner"); !errors.Is(err, sql.ErrNoRows) {
			t.Errorf("out-of-scope target %s: %v", id, err)
		}
	}
	// A fresh process can still pick up the request after reading history.
	next, err := reader.next("owner")
	if err != nil || next.ID != "122" {
		t.Fatalf("next: %+v %v", next, err)
	}
}

func TestContextOnExistingDatabase(t *testing.T) {
	c := config{guild: "1", channel: "2", owner: "3", dir: t.TempDir()}
	db, err := sql.Open("sqlite3", c.dir+"/events.sqlite3")
	if err != nil {
		t.Fatal(err)
	}
	_, err = db.Exec(`CREATE TABLE events(seq INTEGER PRIMARY KEY,id TEXT NOT NULL UNIQUE,guild TEXT NOT NULL,channel TEXT NOT NULL,
		author TEXT NOT NULL,role TEXT NOT NULL,pending INTEGER NOT NULL,payload TEXT NOT NULL);
		INSERT INTO events VALUES(1,'10','1','2','3','owner',0,'{"message_id":"10","guild_id":"1","channel_id":"2","author_id":"3","role":"owner","content":"old"}')`)
	if err != nil {
		t.Fatal(err)
	}
	db.Close()
	s, err := openStore(c)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	got, err := s.conversation("10", "owner")
	if err != nil || len(got) != 1 || got[0].Content != "old" {
		t.Fatalf("legacy context: %v %v", got, err)
	}
}
