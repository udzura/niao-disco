package main

import (
	"context"
	"crypto/rand"
	"database/sql"
	"errors"
	"fmt"
	"log"
	"net"
	"strings"
	"time"
	"unicode/utf16"
	"unicode/utf8"

	"github.com/bwmarrin/discordgo"
)

const outboxSchema = `CREATE TABLE IF NOT EXISTS outbox (
	id INTEGER PRIMARY KEY, guild TEXT NOT NULL, channel TEXT NOT NULL,
	source TEXT NOT NULL, item_key TEXT NOT NULL, body TEXT NOT NULL, nonce TEXT NOT NULL,
	state TEXT NOT NULL DEFAULT 'pending', message_id TEXT, retry_at INTEGER NOT NULL DEFAULT 0,
	UNIQUE(guild,channel,source,item_key));
	CREATE INDEX IF NOT EXISTS outbox_pending ON outbox(guild,channel,id) WHERE state='pending';
 CREATE TABLE IF NOT EXISTS news_summaries (item INTEGER PRIMARY KEY REFERENCES outbox(id), body TEXT NOT NULL);`

func (s *store) enqueue(ctx context.Context, source, key, body string) error {
	_, err := s.insertOutbox(ctx, s.DB, source, key, body)
	return err
}

type outboxWriter interface {
	ExecContext(context.Context, string, ...any) (sql.Result, error)
}

func (s *store) insertOutbox(ctx context.Context, db outboxWriter, source, key, body string) (sql.Result, error) {
	if strings.TrimSpace(source) == "" || strings.TrimSpace(key) == "" {
		return nil, errors.New("enqueue requires --source and --key")
	}
	if source == "github-poller" {
		body = "<@" + s.cfg.owner + "> " + body
	}
	if err := validateOutboxBody(body); err != nil {
		return nil, err
	}
	state := "pending"
	if source == "news" || strings.HasPrefix(source, "rss:") {
		state = "summarizing"
	}
	// A poll may retry an already queued article after notify_only changes.
	// Check the other mode in the same SQLite write as the insert.
	otherSource := source
	if name, ok := strings.CutPrefix(source, "rss:"); ok {
		otherSource = "rss-notify:" + name
	} else if name, ok := strings.CutPrefix(source, "rss-notify:"); ok {
		otherSource = "rss:" + name
	}
	return db.ExecContext(ctx, `INSERT INTO outbox(guild,channel,source,item_key,body,nonce,state)
		SELECT ?1,?2,?3,?4,?5,?6,?7 WHERE NOT EXISTS (
			SELECT 1 FROM outbox WHERE guild=?1 AND channel=?2 AND source=?8 AND item_key=?4
		) ON CONFLICT(guild,channel,source,item_key) DO NOTHING`,
		s.cfg.guild, s.cfg.channel, source, key, body, rand.Text()[:25], state, otherSource)
}

func validateOutboxBody(body string) error {
	if !utf8.ValidString(body) || strings.TrimSpace(body) == "" || len(utf16.Encode([]rune(body))) > 2000 {
		return errors.New("message must contain 1–2000 Discord text units of UTF-8 text")
	}
	return nil
}

func outboxLoop(ctx context.Context, s *store, d *discordgo.Session) error {
	// listen holds the exclusive listener lock. A leftover claim might already
	// have reached Discord before the old process exited.
	res, err := s.ExecContext(ctx, `UPDATE outbox SET state='uncertain' WHERE guild=? AND channel=? AND state='sending'`, s.cfg.guild, s.cfg.channel)
	if err != nil {
		return err
	}
	if n, err := res.RowsAffected(); err != nil {
		return err
	} else if n > 0 {
		log.Printf("outbox: %d interrupted deliveries need verification", n)
	}
	for ctx.Err() == nil {
		err := s.deliverNext(ctx, d)
		if errors.Is(err, sql.ErrNoRows) {
			select {
			case <-ctx.Done():
				return nil
			case <-time.After(time.Second):
			}
		} else if err != nil {
			return err
		}
	}
	return nil
}

func (s *store) deliverNext(ctx context.Context, d *discordgo.Session) error {
	var id int64
	var body, nonce, source string
	err := s.QueryRowContext(ctx, `UPDATE outbox SET state='sending' WHERE id=(
		SELECT id FROM outbox WHERE guild=? AND channel=? AND state='pending' AND retry_at<=?
		AND (source!='power' OR NOT EXISTS (
			SELECT 1 FROM outbox prior WHERE prior.guild=outbox.guild AND prior.channel=outbox.channel
			AND prior.source='power' AND prior.state='pending' AND prior.id<outbox.id))
		AND (NOT `+summarySource+` OR EXISTS(SELECT 1 FROM news_summaries WHERE item=outbox.id))
		ORDER BY id LIMIT 1) RETURNING id,coalesce((SELECT news_summaries.body FROM news_summaries WHERE item=outbox.id),body),nonce,source`, s.cfg.guild, s.cfg.channel, time.Now().UnixMilli()).Scan(&id, &body, &nonce, &source)
	if err != nil {
		return err
	}

	var mentionUser string
	if source == "github-poller" {
		mentionUser = s.cfg.owner
	}
	messageID, sendErr := postMessage(ctx, d, s.cfg.channel, body, nil, mentionUser, nonce, discordgo.WithRestRetries(0), discordgo.WithRetryOnRatelimit(false))
	state := "sent"
	var retryAt int64
	if sendErr != nil {
		var limit *discordgo.RateLimitError
		var rest *discordgo.RESTError
		var dial *net.OpError
		var uncertain *uncertainReplyError
		switch {
		case (source == "power" || source == "wake-thought") && !errors.As(sendErr, &uncertain) && errors.As(sendErr, &dial) && dial.Op == "dial":
			// Wi-Fi can still be reconnecting after wake. No request was sent.
			state = "pending"
			retryAt = time.Now().Add(5 * time.Second).UnixMilli()
		case errors.As(sendErr, &limit):
			state = "pending"
			retryAt = time.Now().Add(max(limit.RetryAfter, time.Second)).UnixMilli()
		case errors.As(sendErr, &rest) && rest.Response.StatusCode >= 400 && rest.Response.StatusCode < 500:
			state = "failed"
		default:
			state = "uncertain"
		}
		log.Printf("outbox item %d: %s: %v", id, state, sendErr)
	}
	// Persist a received acknowledgement even if the listener is shutting down.
	_, err = s.Exec(`UPDATE outbox SET state=?,message_id=nullif(?,''),retry_at=? WHERE id=?`, state, messageID, retryAt, id)
	if err != nil {
		return fmt.Errorf("finish outbox item %d: %w", id, err)
	}
	return nil
}
