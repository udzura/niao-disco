package main

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"log"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"time"
)

func recordPowerEvent(ctx context.Context, c config, event string, at time.Time) error {
	if event != "sleep" && event != "wake" {
		return errors.New("expected power-event sleep or wake")
	}
	native, err := workerRunning(c.dir, "power-iokit")
	if err != nil || native {
		return err
	}
	running, err := workerRunning(c.dir, "listen")
	if !running || err != nil {
		return err
	}
	s, err := openStore(c)
	if err != nil {
		return err
	}
	defer s.Close()
	return s.postPowerEvent(ctx, event, at)
}

func (s *store) postPowerEvent(ctx context.Context, event string, at time.Time) error {
	var message string
	switch event {
	case "sleep":
		message = "🌙 <t:%d:t> にスリープに入るよ。"
	case "wake":
		message = "☀️ <t:%d:t> に復帰したよ！"
	default:
		return errors.New("expected power-event sleep or wake")
	}
	key := fmt.Sprintf("%s:%d", event, at.Unix())
	if err := s.queuePowerTransition(ctx, event, key, fmt.Sprintf(message, at.Unix()), at); err != nil {
		return err
	}
	if event == "wake" {
		return nil
	}
	// Both backends acknowledge sleep when the handler returns.
	// Give the existing worker a short opportunity to send the durable item.
	wait, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	tick := time.NewTicker(100 * time.Millisecond)
	defer tick.Stop()
	for {
		select {
		case <-wait.Done():
			return ctx.Err()
		case <-tick.C:
			var state string
			err := s.QueryRowContext(wait, "SELECT state FROM outbox WHERE guild=? AND channel=? AND source='power' AND item_key=?", s.cfg.guild, s.cfg.channel, key).Scan(&state)
			if wait.Err() != nil {
				return ctx.Err()
			}
			if err != nil || (state != "pending" && state != "sending") {
				return err
			}
		}
	}
}

// Keep the exact start time alongside the existing second-resolution outbox
// key. A qualifying wake is also the durable request for a Codex thought.
const powerSleepSchema = `CREATE TABLE IF NOT EXISTS power_sleeps (
	sleep_id INTEGER PRIMARY KEY REFERENCES outbox(id), started_ns INTEGER NOT NULL,
	long_wake_id INTEGER UNIQUE REFERENCES outbox(id));`

func (s *store) queuePowerTransition(ctx context.Context, event, key, body string, at time.Time) error {
	tx, err := s.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	result, err := s.insertOutbox(ctx, tx, "power", key, body)
	if err != nil {
		return err
	}
	count, err := result.RowsAffected()
	if err != nil || count == 0 {
		return err
	}
	id, err := result.LastInsertId()
	if err != nil {
		return err
	}
	if event == "sleep" {
		_, err = tx.ExecContext(ctx, "INSERT INTO power_sleeps(sleep_id,started_ns) VALUES(?,?)", id, at.UnixNano())
	} else {
		err = s.matchLongSleep(ctx, tx, id, at)
	}
	if err != nil {
		return err
	}
	return tx.Commit()
}

func (s *store) matchLongSleep(ctx context.Context, tx *sql.Tx, wakeID int64, at time.Time) error {
	var id int64
	var key string
	var start sql.NullInt64
	err := tx.QueryRowContext(ctx, `SELECT o.id,o.item_key,p.started_ns FROM outbox o
		LEFT JOIN power_sleeps p ON p.sleep_id=o.id
		WHERE o.guild=? AND o.channel=? AND o.source='power' AND o.id<? ORDER BY o.id DESC LIMIT 1`,
		s.cfg.guild, s.cfg.channel, wakeID).Scan(&id, &key, &start)
	if errors.Is(err, sql.ErrNoRows) {
		return nil
	}
	if err != nil {
		return err
	}
	raw, sleep := strings.CutPrefix(key, "sleep:")
	if !sleep {
		return nil
	}
	if !start.Valid {
		// A sleep recorded before the upgrade has only whole Unix seconds.
		sec, err := strconv.ParseInt(raw, 10, 64)
		if err != nil {
			return nil
		}
		start.Int64 = time.Unix(sec, 0).UnixNano()
	}
	if at.Sub(time.Unix(0, start.Int64)) < 4*time.Hour {
		return nil
	}
	_, err = tx.ExecContext(ctx, `INSERT INTO power_sleeps(sleep_id,started_ns,long_wake_id) VALUES(?,?,?)
		ON CONFLICT(sleep_id) DO UPDATE SET long_wake_id=excluded.long_wake_id`, id, start.Int64, wakeID)
	return err
}

// Hold the lock for the complete subscription lifetime. The external hook
// and local status can then tell whether this profile actually has a monitor.
func startLocalPowerMonitor(ctx context.Context, s *store, subscribe func(func(string)) (func(), error)) (func(), error) {
	lock, err := os.OpenFile(filepath.Join(s.cfg.dir, "power-iokit.lock"), os.O_CREATE|os.O_RDWR, 0600)
	if err != nil {
		return nil, err
	}
	if err := syscall.Flock(int(lock.Fd()), syscall.LOCK_EX); err != nil {
		lock.Close()
		return nil, err
	}
	stop, err := subscribe(func(event string) {
		if err := s.postPowerEvent(ctx, event, time.Now()); err != nil && ctx.Err() == nil {
			log.Printf("IOKit %s notification: %v", event, err)
		}
	})
	if err != nil {
		lock.Close()
		return nil, err
	}
	return func() {
		stop()
		lock.Close()
	}, nil
}
