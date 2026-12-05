package main

import (
	"context"
	"fmt"
	"log"
	"slices"
	"strconv"
	"time"

	"github.com/bwmarrin/discordgo"
)

const recoverySchema = `CREATE TABLE IF NOT EXISTS listener_cursor (
	guild TEXT NOT NULL, channel TEXT NOT NULL, id TEXT NOT NULL,
	PRIMARY KEY(guild,channel));
CREATE TABLE IF NOT EXISTS listener_start (
	guild TEXT NOT NULL, channel TEXT NOT NULL, id TEXT NOT NULL,
	PRIMARY KEY(guild,channel));`

// A live message can arrive before history recovery. Never use its ID as a
// lower bound. Legacy channels get a full scan, new channels start at setup.
func (s *store) recoveryStart(channel string, now time.Time) (string, error) {
	_, err := s.Exec(`INSERT INTO listener_start(guild,channel,id)
		VALUES(?1,?2,CASE WHEN
			EXISTS(SELECT 1 FROM listener_cursor WHERE guild=?1 AND channel=?2) OR
			EXISTS(SELECT 1 FROM events WHERE guild=?1 AND channel=?2)
			THEN '0' ELSE ?3 END) ON CONFLICT DO NOTHING`, s.cfg.guild, channel, discordTimeID(now))
	if err != nil {
		return "", err
	}
	var id string
	err = s.QueryRow(`SELECT id FROM listener_start WHERE guild=? AND channel=?`, s.cfg.guild, channel).Scan(&id)
	return id, err
}

const catchupWindow = 48 * time.Hour

func discordTimeID(t time.Time) string {
	return strconv.FormatInt((t.UnixMilli()-1420070400000)<<22, 10)
}

// The lower bound is exclusive. Use the final ID of the preceding
// millisecond so the first millisecond of the window is included.
func catchupStart(after string, now time.Time) string {
	minID := strconv.FormatInt(((now.Add(-catchupWindow).UnixMilli()-1420070400000)<<22)-1, 10)
	if len(after) < len(minID) || len(after) == len(minID) && after < minID {
		return minID
	}
	return after
}

// A wall-clock gap detects sleep even when the gateway connection survives.
// Go's monotonic clock may stop during sleep on macOS.
func watchWake(ctx context.Context, request func()) {
	const interval = 15 * time.Second
	ticker := time.NewTicker(interval)
	defer ticker.Stop()
	last := time.Now().Round(0)
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			now := time.Now().Round(0)
			if now.Sub(last) > 2*interval {
				request()
			}
			last = now
		}
	}
}

// Each channel has a single scanner. A reconnect during a scan queues one
// more pass, and a transient failure schedules a retry even without new events.
func runRecovery(ctx context.Context, channel string, wake <-chan struct{}, scan func() error) {
	var retry <-chan time.Time
	for {
		select {
		case <-ctx.Done():
			return
		case <-wake:
		case <-retry:
		}
		if ctx.Err() != nil {
			return
		}
		retry = nil
		if err := scan(); err != nil && ctx.Err() == nil {
			log.Printf("mention recovery for channel %s: %v; retrying in one minute", channel, err)
			retry = time.After(time.Minute)
		}
	}
}

func (s *store) scanChannel(ctx context.Context, d *discordgo.Session, channel, bot string, receive func(event) error) error {
	opt := discordgo.WithContext(ctx)
	info, err := d.Channel(channel, opt)
	if err != nil {
		return err
	}
	if info.GuildID != s.cfg.guild {
		return fmt.Errorf("history channel outside configured guild")
	}
	member, err := d.GuildMember(s.cfg.guild, bot, opt)
	if err != nil {
		return err
	}
	start, err := s.recoveryStart(channel, time.Now())
	if err != nil {
		return err
	}
	return s.recoverMentions(channel, start, bot, member.Roles, func(before string) ([]*discordgo.Message, error) {
		return d.ChannelMessages(channel, 100, before, "", "", opt)
	}, receive)
}

func olderID(a, b string) bool {
	return len(a) < len(b) || len(a) == len(b) && a < b
}

func (s *store) recoverMentions(channel, start, bot string, roles []string, fetch func(string) ([]*discordgo.Message, error), receive func(event) error) error {
	floor := catchupStart(start, time.Now())
	before := ""
	replied := map[string]bool{}
	var missed []event
	checked := 0
	for {
		page, err := fetch(before)
		if err != nil {
			return err
		}
		for _, m := range page {
			if m == nil || !snowflake(m.ID) || m.ChannelID != channel ||
				(m.GuildID != "" && m.GuildID != s.cfg.guild) || (before != "" && !olderID(m.ID, before)) {
				return fmt.Errorf("unexpected Discord history page before %s", before)
			}
			before = m.ID
			if !olderID(floor, m.ID) {
				break
			}
			checked++
			// Newest first: a reply is encountered before its parent, even
			// when they fall on different pages.
			if m.Author != nil && m.Author.ID == bot && m.Type == discordgo.MessageTypeReply && m.MessageReference != nil {
				replied[m.MessageReference.MessageID] = true
			}
			m.GuildID = s.cfg.guild
			if e, ok := classify(s.cfg, bot, roles, m); ok && e.Mentioned && !replied[e.ID] {
				missed = append(missed, e)
			}
		}
		if len(page) < 100 || !olderID(floor, before) {
			break
		}
	}
	// Apply the normal atomic deduplication and quota checks in chronological order.
	for _, e := range slices.Backward(missed) {
		if olderID(catchupStart(start, time.Now()), e.ID) {
			if err := receive(e); err != nil {
				return err
			}
		}
	}
	log.Printf("mention recovery complete for channel %s: checked=%d candidates=%d", channel, checked, len(missed))
	return nil
}
