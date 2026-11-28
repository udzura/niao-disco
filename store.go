package main

import (
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"strconv"

	_ "github.com/mattn/go-sqlite3"
)

type config struct{ guild, channel, owner, dir string }

func readConfig() (config, error) {
	var c config
	for _, item := range []struct {
		name string
		dest *string
	}{
		{"DISCORD_GUILD_ID", &c.guild}, {"DISCORD_CHANNEL_ID", &c.channel}, {"DISCORD_OWNER_ID", &c.owner},
	} {
		v := os.Getenv(item.name)
		n, err := strconv.ParseUint(v, 10, 64)
		if err != nil || n == 0 || strconv.FormatUint(n, 10) != v {
			return c, fmt.Errorf("set %s to a Discord numeric ID", item.name)
		}
		*item.dest = v
	}
	c.dir = stateDirectory()
	return c, nil
}

func stateDirectory() string {
	dir := os.Getenv("NIAO_STATE_DIR")
	if dir == "" {
		return ".niao-disco"
	}
	return dir
}

type event struct {
	ReplyTo   string `json:"reply_to,omitempty"`
	Mentioned bool   `json:"mentioned,omitempty"`
	ID        string `json:"message_id"`
	Guild     string `json:"guild_id"`
	Channel   string `json:"channel_id"`
	Author    string `json:"author_id"`
	Role      string `json:"role"`
	Trigger   string `json:"trigger,omitempty"`
	Content   string `json:"content"`
	Time      string `json:"timestamp"`
}

type store struct {
	*sql.DB
	cfg config
}

func openStore(c config) (*store, error) {
	if err := os.MkdirAll(c.dir, 0700); err != nil {
		return nil, err
	}
	path, err := filepath.Abs(filepath.Join(c.dir, "events.sqlite3"))
	if err != nil {
		return nil, err
	}
	u := url.URL{Scheme: "file", Path: path, RawQuery: "_busy_timeout=5000&_journal_mode=WAL"}
	db, err := sql.Open("sqlite3", u.String())
	if err != nil {
		return nil, err
	}
	_, err = db.Exec(`CREATE TABLE IF NOT EXISTS events (
		seq INTEGER PRIMARY KEY, id TEXT NOT NULL UNIQUE, guild TEXT NOT NULL, channel TEXT NOT NULL,
		author TEXT NOT NULL, role TEXT NOT NULL, pending INTEGER NOT NULL, payload TEXT NOT NULL);
		CREATE INDEX IF NOT EXISTS inbox ON events(guild,channel,role,pending,seq);
		CREATE TABLE IF NOT EXISTS replies (
			id TEXT PRIMARY KEY NOT NULL, parent TEXT NOT NULL REFERENCES events(id), content TEXT NOT NULL);
		CREATE INDEX IF NOT EXISTS replies_parent ON replies(parent)`)
	if err != nil {
		db.Close()
		return nil, err
	}
	return &store{db, c}, nil
}

func (s *store) record(e event) (bool, error) {
	data, err := json.Marshal(e)
	if err != nil {
		return false, err
	}
	res, err := s.Exec(`INSERT INTO events(id,guild,channel,author,role,pending,payload)
		VALUES(?,?,?,?,?,?,?) ON CONFLICT(id) DO NOTHING`, e.ID, e.Guild, e.Channel, e.Author, e.Role, e.Trigger != "", string(data))
	if err != nil {
		return false, err
	}
	n, err := res.RowsAffected()
	return n == 1, err
}

func decode(row *sql.Row) (event, error) {
	var e event
	var data string
	if err := row.Scan(&data); err != nil {
		return e, err
	}
	err := json.Unmarshal([]byte(data), &e)
	return e, err
}

func (s *store) next(role string) (event, error) {
	return decode(s.QueryRow(`SELECT payload FROM events WHERE guild=? AND channel=? AND role=? AND pending=1
		AND ((role='owner' AND author=?) OR (role='guest' AND author<>?)) ORDER BY seq LIMIT 1`,
		s.cfg.guild, s.cfg.channel, role, s.cfg.owner, s.cfg.owner))
}

func (s *store) ack(id, role string) error {
	res, err := s.Exec(`UPDATE events SET pending=0 WHERE id=? AND guild=? AND channel=? AND role=?
		AND ((role='owner' AND author=?) OR (role='guest' AND author<>?))`, id, s.cfg.guild, s.cfg.channel, role, s.cfg.owner, s.cfg.owner)
	if err != nil {
		return err
	}
	n, err := res.RowsAffected()
	if err == nil && n == 0 {
		return errors.New("message outside configured inbox")
	}
	return err
}
