package main

import (
	"context"
	"errors"
	"slices"
	"strconv"
	"testing"
	"time"

	"github.com/bwmarrin/discordgo"
)

func TestRecoverMissedMentions(t *testing.T) {
	s, err := openStore(config{guild: "1", channel: "2", owner: "3", dir: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	base := (time.Now().Add(-time.Hour).UnixMilli() - 1420070400000) << 22
	id := func(n int) string { return strconv.FormatInt(base+int64(n), 10) }
	// The old listener advanced past missed messages as soon as a live event arrived.
	if _, err := s.Exec("INSERT INTO listener_cursor VALUES('1','2',?)", id(199)); err != nil {
		t.Fatal(err)
	}
	if _, err := s.record(event{ID: id(199), Guild: "1", Channel: "2"}); err != nil {
		t.Fatal(err)
	}
	cursor, err := s.recoveryStart("2", time.Now())
	if err != nil || cursor != "0" {
		t.Fatal(cursor, err)
	}
	var accepted []string
	receive := func(e event) error {
		fresh, err := s.record(e)
		if fresh.accepted {
			accepted = append(accepted, e.ID)
		}
		return err
	}
	failPage := errors.New("interrupted")
	interrupted := true
	fetch := func(before string) ([]*discordgo.Message, error) {
		if before == id(100) {
			if interrupted {
				return nil, failPage
			}
			mention := func(messageID string) *discordgo.Message {
				return &discordgo.Message{ID: messageID, ChannelID: "2", Author: &discordgo.User{ID: "3"}, Mentions: []*discordgo.User{{ID: "9"}}}
			}
			return []*discordgo.Message{mention(id(99)), mention(id(98)), mention(discordTimeID(time.Now().Add(-49 * time.Hour)))}, nil
		}
		if before != "" {
			t.Fatal(before)
		}
		var page []*discordgo.Message
		for i := 199; i >= 100; i-- {
			m := &discordgo.Message{ID: id(i), ChannelID: "2", Author: &discordgo.User{ID: "3"}, Content: "ping"}
			if i == 198 {
				m.Author = &discordgo.User{ID: "9", Bot: true}
				m.Type = discordgo.MessageTypeReply
				m.MessageReference = &discordgo.MessageReference{MessageID: id(99)}
			}
			if i == 120 || i == 199 {
				m.Mentions = []*discordgo.User{{ID: "9"}}
			}
			if i == 190 {
				m.MentionRoles = []string{"8"}
			}
			page = append(page, m)
		}
		return page, nil
	}
	if err := s.recoverMentions("2", cursor, "9", []string{"8"}, fetch, receive); !errors.Is(err, failPage) {
		t.Fatal(err)
	}
	interrupted = false
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	wake := make(chan struct{}, 1)
	wake <- struct{}{}
	passes := 0
	runRecovery(ctx, "2", wake, func() error {
		if err := s.recoverMentions("2", cursor, "9", []string{"8"}, fetch, receive); err != nil {
			t.Fatal(err)
		}
		passes++
		if passes == 1 {
			wake <- struct{}{}
		} else {
			cancel()
		}
		return nil
	})
	if passes != 2 || !slices.Equal(accepted, []string{id(98), id(120), id(190)}) {
		t.Fatal(passes, accepted)
	}
	now := time.Now()
	if start, err := s.recoveryStart("7", now); err != nil || start != discordTimeID(now) {
		t.Fatal(start, err)
	}
}

func TestCatchupStart(t *testing.T) {
	now := time.Now().Truncate(time.Millisecond)
	first, err := strconv.ParseInt(discordTimeID(now.Add(-48*time.Hour)), 10, 64)
	if err != nil {
		t.Fatal(err)
	}
	floor := strconv.FormatInt(first-1, 10)
	for _, tc := range []struct{ after, want string }{
		{discordTimeID(now.Add(-72 * time.Hour)), floor},
		{floor, floor},
		{discordTimeID(now.Add(-time.Hour)), discordTimeID(now.Add(-time.Hour))},
	} {
		if got := catchupStart(tc.after, now); got != tc.want {
			t.Fatalf("got %s want %s", got, tc.want)
		}
	}
}
