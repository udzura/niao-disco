package main

import (
	"fmt"
	"slices"
	"strconv"
	"time"

	"github.com/bwmarrin/discordgo"
)

const recoverySchema = `CREATE TABLE IF NOT EXISTS listener_cursor (
	guild TEXT NOT NULL, channel TEXT NOT NULL, id TEXT NOT NULL,
	PRIMARY KEY(guild,channel));`

func (s *store) recoveryCursor(channel string, now time.Time) (string, error) {
	// Upgrade from the last recorded event. A new installation starts at setup.
	start := discordTimeID(now)
	_, err := s.Exec(`INSERT INTO listener_cursor(guild,channel,id)
		VALUES(?,?,COALESCE((SELECT id FROM events WHERE guild=? AND channel=?
		ORDER BY length(id) DESC,id DESC LIMIT 1),?)) ON CONFLICT DO NOTHING`,
		s.cfg.guild, channel, s.cfg.guild, channel, start)
	if err != nil {
		return "", err
	}
	var id string
	err = s.QueryRow(`SELECT id FROM listener_cursor WHERE guild=? AND channel=?`, s.cfg.guild, channel).Scan(&id)
	return id, err
}

const catchupWindow = 48 * time.Hour

func discordTimeID(t time.Time) string {
	return strconv.FormatInt((t.UnixMilli()-1420070400000)<<22, 10)
}

// ChannelMessages(after) is exclusive. Use the final ID of the preceding
// millisecond so the first millisecond of the window is included.
func catchupStart(after string, now time.Time) string {
	minID := strconv.FormatInt(((now.Add(-catchupWindow).UnixMilli()-1420070400000)<<22)-1, 10)
	if len(after) < len(minID) || len(after) == len(minID) && after < minID {
		return minID
	}
	return after
}

func (s *store) advanceCursor(channel, id string) error {
	_, err := s.Exec(`UPDATE listener_cursor SET id=?1 WHERE guild=?2 AND channel=?3
		AND (length(id),id)<(length(?1),?1)`, id, s.cfg.guild, channel)
	return err
}

func (s *store) recoverMentions(channel, after, bot string, roles []string, fetch func(string) ([]*discordgo.Message, error), receive func(event) error) error {
	for {
		after = catchupStart(after, time.Now())
		page, err := fetch(after)
		if err != nil {
			return err
		}
		// Discord returns each page newest first. Record in conversation order.
		slices.Reverse(page)
		for _, m := range page {
			if m == nil || !snowflake(m.ID) || m.ChannelID != channel ||
				(len(m.ID) < len(after) || len(m.ID) == len(after) && m.ID <= after) {
				return fmt.Errorf("unexpected Discord history page after %s", after)
			}
			// Guild ID is omitted on messages returned by the channel REST API.
			if m.GuildID == "" {
				m.GuildID = s.cfg.guild
			}
			if e, ok := classify(s.cfg, bot, roles, m); ok && e.Mentioned {
				if err := receive(e); err != nil {
					return err
				}
			}
			after = m.ID
		}
		if len(page) > 0 {
			if err := s.advanceCursor(channel, after); err != nil {
				return err
			}
		}
		if len(page) < 100 {
			return nil
		}
	}
}
