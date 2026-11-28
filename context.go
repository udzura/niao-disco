package main

import "fmt"

func (s *store) ownerMessage(id string) (event, error) {
	return decode(s.QueryRow("SELECT payload FROM events WHERE id=? AND guild=? AND channel=? AND role='owner' AND author=?", id, s.cfg.guild, s.cfg.channel, s.cfg.owner))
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
func (s *store) conversation(id string) ([]conversationMessage, error) {
	target, err := s.ownerMessage(id)
	if err != nil {
		return nil, fmt.Errorf("find original owner message: %w", err)
	}
	const recentMessages = 12
	rows, err := s.Query(`WITH owner_posts AS (
		SELECT id,payload FROM events WHERE guild=? AND channel=? AND role='owner' AND author=?
	), conversation(id,role,parent,content) AS (
		SELECT id,'owner',coalesce(json_extract(payload,'$.reply_to'),''),json_extract(payload,'$.content') FROM owner_posts
		UNION ALL
		SELECT r.id,'bot',r.parent,r.content FROM replies r JOIN owner_posts p ON p.id=r.parent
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
		s.cfg.guild, s.cfg.channel, s.cfg.owner, id, id, recentMessages, target.ReplyTo, target.ReplyTo)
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
