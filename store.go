package main

import (
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"time"

	_ "github.com/mattn/go-sqlite3"
)

type config struct {
	iokitPowerMonitor          bool
	guild, channel, owner, dir string
	channels, trusted          []string
	mentionLimits              map[string]int
}

func (c config) watched() []string {
	if len(c.channels) == 0 {
		return []string{c.channel}
	}
	return c.channels
}

func (c config) watches(channel string) bool { return slices.Contains(c.watched(), channel) }

func (c config) channelJSON() string {
	b, _ := json.Marshal(c.watched())
	return string(b)
}

func readConfig() (config, error) {
	var c config
	c.iokitPowerMonitor = os.Getenv("NIAO_IOKIT_POWER_MONITOR") == "true"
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
	if raw := os.Getenv("NIAO_CHANNEL_IDS"); raw != "" {
		var ids []string
		if err := json.Unmarshal([]byte(raw), &ids); err != nil {
			return c, err
		}
		for _, id := range ids {
			if !snowflake(id) {
				return c, errors.New("channel_ids must contain Discord channel IDs")
			}
			if !slices.Contains(c.channels, id) {
				c.channels = append(c.channels, id)
			}
		}
	}
	if raw := os.Getenv("NIAO_TRUSTED_IDS"); raw != "" {
		if err := json.Unmarshal([]byte(raw), &c.trusted); err != nil {
			return c, err
		}
	}
	for _, id := range c.trusted {
		if !snowflake(id) || id == c.owner {
			return c, errors.New("trusted_user_ids must contain non-owner Discord user IDs")
		}
	}
	if raw := os.Getenv("NIAO_TRUSTED_MENTION_LIMITS"); raw != "" {
		if err := json.Unmarshal([]byte(raw), &c.mentionLimits); err != nil {
			return c, err
		}
		for id, limit := range c.mentionLimits {
			if !slices.Contains(c.trusted, id) || limit < 1 {
				return c, errors.New("trusted_mention_limits requires registered trusted user IDs and positive integer limits")
			}
		}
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
		CREATE INDEX IF NOT EXISTS replies_parent ON replies(parent);` + outboxSchema + powerSleepSchema + mentionSchema + recoverySchema)
	if err == nil {
		err = ensureMentionLimitColumn(db)
	}
	if err != nil {
		db.Close()
		return nil, err
	}
	return &store{db, c}, nil
}

// Older databases already have windows in progress, all with the original limit of ten.
func ensureMentionLimitColumn(db *sql.DB) error {
	const hasColumn = `SELECT count(*) FROM pragma_table_info('trusted_mentions') WHERE name='window_limit'`
	var count int
	if err := db.QueryRow(hasColumn).Scan(&count); err != nil || count != 0 {
		return err
	}
	_, err := db.Exec("ALTER TABLE trusted_mentions ADD COLUMN window_limit INTEGER NOT NULL DEFAULT 10")
	if err != nil {
		// Another process may have completed the migration since the initial check.
		if db.QueryRow(hasColumn).Scan(&count) == nil && count == 1 {
			return nil
		}
	}
	return err
}

type recordResult struct {
	limit      int
	accepted   bool
	limitUntil time.Time // Set only for the first rejected mention in a window.
}

func (s *store) record(e event) (recordResult, error) {
	return s.recordAt(e, time.Now())
}

const mentionWindow = 5 * time.Hour
const defaultMentionLimit = 10
const mentionSchema = `CREATE TABLE IF NOT EXISTS trusted_mentions (
	guild TEXT NOT NULL, channel TEXT NOT NULL, author TEXT NOT NULL,
	start_ms INTEGER NOT NULL, attempts INTEGER NOT NULL, window_limit INTEGER NOT NULL DEFAULT 10, notified_thread TEXT NOT NULL DEFAULT '',
	PRIMARY KEY(guild,channel,author));`

func (s *store) recordAt(e event, now time.Time) (recordResult, error) {
	data, err := json.Marshal(e)
	if err != nil {
		return recordResult{}, err
	}
	tx, err := s.Begin()
	if err != nil {
		return recordResult{}, err
	}
	defer tx.Rollback()
	res, err := tx.Exec(`INSERT INTO events(id,guild,channel,author,role,pending,payload)
		VALUES(?,?,?,?,?,?,?) ON CONFLICT(id) DO NOTHING`, e.ID, e.Guild, e.Channel, e.Author, e.Role, e.Trigger != "", string(data))
	if err != nil {
		return recordResult{}, err
	}
	n, err := res.RowsAffected()
	if err != nil || n == 0 {
		return recordResult{}, err
	}
	result := recordResult{accepted: true}
	if e.Role == "trusted" && e.Mentioned {
		// Use the original notification channel as the shared quota key, preserving active windows on upgrade.
		limit, ok := s.cfg.mentionLimits[e.Author]
		if !ok {
			limit = defaultMentionLimit
		}
		var attempts int
		var startMS int64
		err = tx.QueryRow(`INSERT INTO trusted_mentions(guild,channel,author,start_ms,attempts,window_limit) VALUES(?1,?2,?3,?4,1,?6)
			ON CONFLICT(guild,channel,author) DO UPDATE SET
			  window_limit=CASE WHEN start_ms<=?5 THEN excluded.window_limit ELSE window_limit END,
			  attempts=CASE WHEN start_ms<=?5 THEN 1 ELSE attempts+1 END,
			  notified_thread=CASE WHEN start_ms<=?5 THEN '' ELSE notified_thread END,
			  start_ms=CASE WHEN start_ms<=?5 THEN excluded.start_ms ELSE start_ms END
			RETURNING attempts,start_ms,window_limit`, e.Guild, s.cfg.channel, e.Author, now.UnixMilli(), now.Add(-mentionWindow).UnixMilli(), limit).Scan(&attempts, &startMS, &limit)
		if err != nil {
			return recordResult{}, err
		}
		if attempts > limit {
			result.accepted = false
			if attempts-1 == limit {
				result.limit = limit
				result.limitUntil = time.UnixMilli(startMS).Add(mentionWindow)
			}
			_, err = tx.Exec(`UPDATE events SET pending=0,payload=json_set(payload,'$.rate_limited',1,'$.content','') WHERE id=?`, e.ID)
			if err != nil {
				return recordResult{}, err
			}
		}
	}
	return result, tx.Commit()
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

// Keep the author's role in the log while routing explicit chat to Ollama.
// Older events can lack a trigger, hence SQLite's null-safe IS NOT.
const codexTrigger = `json_extract(payload,'$.trigger') IS NOT 'chat' AND json_extract(payload,'$.rate_limited') IS NOT 1`

// A recorded role must still match the current allowlist. Registration never
// promotes a user's old guest messages into the Codex inbox.
func (s *store) inbox(scope string) (string, string) {
	switch scope {
	case "session":
		roles := map[string]string{s.cfg.owner: "owner"}
		for _, id := range s.cfg.trusted {
			roles[id] = "trusted"
		}
		allowed, _ := json.Marshal(roles)
		return "EXISTS(SELECT 1 FROM json_each(?) AS a WHERE a.key=events.author AND a.value=events.role) AND " + codexTrigger, string(allowed)
	case "owner":
		return "role='owner' AND author=? AND " + codexTrigger, s.cfg.owner
	case "guest":
		return `((role='guest' AND author<>?1) OR ((role='owner' AND author=?1 OR role='trusted' AND author<>?1) AND json_extract(payload,'$.trigger')='chat'))`, s.cfg.owner
	default:
		if slices.Contains(s.cfg.trusted, scope) {
			return "role='trusted' AND author=? AND " + codexTrigger, scope
		}
		return "0 AND author=?", ""
	}
}

func (s *store) next(scope string) (event, error) {
	filter, author := s.inbox(scope)
	return decode(s.QueryRow(`SELECT payload FROM events WHERE `+filter+` AND guild=?2 AND channel IN (SELECT value FROM json_each(?3)) AND pending=1 ORDER BY seq LIMIT 1`,
		author, s.cfg.guild, s.cfg.channelJSON()))
}

// A chat turn can only reply to or acknowledge the request currently at the
// head of its shared inbox, even if its text cites a different message ID.
func (s *store) currentMessage(id string) (event, error) {
	e, err := s.next("session")
	if err == nil && e.ID != id {
		return event{}, errors.New("message is not the current Codex request")
	}
	return e, err
}

func (s *store) ackCurrent(id string) error {
	if _, err := s.currentMessage(id); err != nil {
		return err
	}
	return s.ack(id, "session")
}

func (s *store) ack(id, scope string) error {
	filter, author := s.inbox(scope)
	res, err := s.Exec(`UPDATE events SET pending=0 WHERE `+filter+` AND guild=?2 AND channel IN (SELECT value FROM json_each(?3)) AND id=?4`, author, s.cfg.guild, s.cfg.channelJSON(), id)
	if err != nil {
		return err
	}
	n, err := res.RowsAffected()
	if err == nil && n == 0 {
		return errors.New("message outside configured inbox")
	}
	return err
}

// reportSQLiteSize opens an existing database read-only. Its logical page count
// includes committed WAL pages even before they reach the main file.
func reportSQLiteSize(w io.Writer, dir string) error {
	path, err := filepath.Abs(filepath.Join(dir, "events.sqlite3"))
	if err != nil {
		return err
	}
	if _, err = os.Stat(path); os.IsNotExist(err) {
		_, err = fmt.Fprintln(w, "sqlite=absent")
		return err
	} else if err != nil {
		return err
	}
	u := url.URL{Scheme: "file", Path: path, RawQuery: "mode=ro&_busy_timeout=5000"}
	db, err := sql.Open("sqlite3", u.String())
	if err != nil {
		return err
	}
	defer db.Close()
	var total int64
	logical, err := logicalSize(db)
	if err != nil {
		return err
	}
	for _, suffix := range []string{"", "-wal", "-shm"} {
		info, err := os.Stat(path + suffix)
		if suffix != "" && os.IsNotExist(err) {
			continue
		}
		if err != nil {
			return err
		}
		total += info.Size()
	}
	_, err = fmt.Fprintf(w, "sqlite_logical=%.1f KiB  sqlite_files_total=%.1f KiB (DB + WAL + SHM)\n", float64(logical)/1024, float64(total)/1024)
	return err
}

func logicalSize(db *sql.DB) (int64, error) {
	var size int64
	err := db.QueryRow("SELECT page_size * page_count FROM pragma_page_size, pragma_page_count").Scan(&size)
	return size, err
}
