package main

import (
	"database/sql"
	"errors"
	"fmt"
)

func (s *store) sessionMessage(id, scope string) (event, error) {
	filter, author := s.inbox(scope)
	return decode(s.QueryRow("SELECT payload FROM events WHERE id=? AND guild=? AND channel IN (SELECT value FROM json_each(?)) AND "+filter, id, s.cfg.guild, s.cfg.channelJSON(), author))
}

func (s *store) recordReply(id, parent, content string) error {
	_, err := s.Exec("INSERT INTO replies(id,parent,content) VALUES(?,?,?) ON CONFLICT(id) DO NOTHING", id, parent, content)
	return err
}

type conversationMessage struct {
	ID      string `json:"message_id"`
	Role    string `json:"role"`
	ReplyTo string `json:"reply_to,omitempty"`
	Content string `json:"content"`
}

// Keep the explicitly referenced exchange even when unrelated messages have
// pushed it out of the recent window. Discord snowflakes are decimal strings:
// compare length first to preserve numeric order without integer overflow.
func (s *store) conversation(id, scope string) ([]conversationMessage, error) {
	if scope == "session" {
		current, err := s.next(scope)
		if err != nil && !errors.Is(err, sql.ErrNoRows) {
			return nil, err
		}
		if err == nil && current.Role == "trusted" {
			scope = current.Author
		}
	}
	target, err := s.sessionMessage(id, scope)
	if err != nil {
		return nil, fmt.Errorf("find original session message: %w", err)
	}
	if scope == "session" {
		scope = "owner"
		if target.Role == "trusted" {
			scope = target.Author
		}
	}
	filter, author := s.inbox(scope)
	const recentMessages = 12
	rows, err := s.Query(`WITH user_posts AS (
		SELECT id,role,payload FROM events WHERE guild=? AND channel=? AND `+filter+`
	), conversation(id,role,parent,content) AS (
		SELECT id,role,coalesce(json_extract(payload,'$.reply_to'),''),json_extract(payload,'$.content') FROM user_posts
		UNION ALL
		SELECT r.id,'bot',r.parent,r.content FROM replies r JOIN user_posts p ON p.id=r.parent
	), history AS (
		SELECT * FROM conversation WHERE (length(id),id)<=(length(?),?)
	), recent AS (
		SELECT * FROM history ORDER BY length(id) DESC,id DESC LIMIT ?
	), selected AS (
		SELECT * FROM recent
		UNION
		SELECT * FROM history WHERE id=? OR id IN (SELECT parent FROM history WHERE id=? AND role='bot')
	)
	SELECT id,role,parent,content FROM selected ORDER BY length(id),id`,
		s.cfg.guild, target.Channel, author, id, id, recentMessages, target.ReplyTo, target.ReplyTo)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var messages []conversationMessage
	for rows.Next() {
		var m conversationMessage
		if err := rows.Scan(&m.ID, &m.Role, &m.ReplyTo, &m.Content); err != nil {
			return nil, err
		}
		messages = append(messages, m)
	}
	return messages, rows.Err()
}
