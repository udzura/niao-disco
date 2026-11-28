package main

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"os"
	"strconv"
	"strings"
	"unicode/utf16"

	"github.com/bwmarrin/discordgo"
)

const mib = 1 << 20

func warningThreshold() (int64, error) {
	raw := os.Getenv("NIAO_DB_WARN_MIB")
	if raw == "" {
		return 0, nil
	}
	n, err := strconv.ParseUint(raw, 10, 43)
	if err != nil || n == 0 {
		return 0, errors.New("NIAO_DB_WARN_MIB must be a positive integer in MiB")
	}
	return int64(n) * mib, nil
}

// One row per destination tracks one continuous period above the threshold.
// A new random ID makes a delayed Codex turn harmless after the warning clears.
const warningSchema = `CREATE TABLE IF NOT EXISTS size_warnings(
	guild TEXT NOT NULL, channel TEXT NOT NULL, owner TEXT NOT NULL,
	id TEXT NOT NULL UNIQUE DEFAULT (lower(hex(randomblob(12)))),
	limit_bytes INTEGER NOT NULL, queued_thread TEXT NOT NULL DEFAULT '',
	state TEXT NOT NULL DEFAULT 'pending', PRIMARY KEY(guild,channel,owner))`

func checkSizeWarning(ctx context.Context, s *store, thread string, limit int64) error {
	if _, err := s.ExecContext(ctx, warningSchema); err != nil {
		return err
	}
	size, err := logicalSize(s.DB)
	if err != nil {
		return err
	}
	c := s.cfg
	if _, err := s.ExecContext(ctx, `DELETE FROM size_warnings WHERE guild=? AND channel=? AND owner=? AND (limit_bytes<>? OR ?<=limit_bytes)`, c.guild, c.channel, c.owner, limit, size); err != nil {
		return err
	}
	if size <= limit {
		return nil
	}
	_, err = s.ExecContext(ctx, `INSERT INTO size_warnings(guild,channel,owner,limit_bytes) VALUES(?,?,?,?) ON CONFLICT(guild,channel,owner) DO NOTHING`, c.guild, c.channel, c.owner, limit)
	if err != nil {
		return err
	}
	var id string
	err = s.QueryRowContext(ctx, `SELECT id FROM size_warnings WHERE guild=? AND channel=? AND owner=? AND state='pending' AND queued_thread<>?`, c.guild, c.channel, c.owner, thread).Scan(&id)
	if errors.Is(err, sql.ErrNoRows) {
		return nil
	}
	if err != nil {
		return err
	}
	msg := fmt.Sprintf("niao-disco の SQLite 容量警告です。計測時の論理サイズ %d bytes、設定した閾値 %d MiB を超えました。この数値を基に、状況がわかる短い Discord 通知文をあなたの言葉で作成してください。%s 本文を ./niao-disco send-alert --id %s の標準入力に渡してください。", size, limit/mib, discordTone, id)
	if err := queueMessage(ctx, thread, msg); err != nil {
		return err
	}
	_, err = s.ExecContext(ctx, "UPDATE size_warnings SET queued_thread=? WHERE id=?", thread, id)
	return err
}

func (s *store) sendWarning(ctx context.Context, d *discordgo.Session, id, body string) error {
	limit, err := warningThreshold()
	if err != nil {
		return err
	}
	if limit == 0 {
		return errors.New("database size warnings are disabled")
	}
	if strings.TrimSpace(body) == "" || len(utf16.Encode([]rune(body))) > 2000 {
		return errors.New("warning must contain 1–2000 Discord text units")
	}
	c := s.cfg
	res, err := s.ExecContext(ctx, `UPDATE size_warnings SET state='sending' WHERE id=? AND guild=? AND channel=? AND owner=? AND limit_bytes=? AND state='pending'`, id, c.guild, c.channel, c.owner, limit)
	if err != nil {
		return err
	}
	n, err := res.RowsAffected()
	if err != nil {
		return err
	}
	if n == 0 {
		return errors.New("warning expired, already claimed, or outside this channel")
	}
	_, err = d.ChannelMessageSendComplex(c.channel, &discordgo.MessageSend{Content: body, AllowedMentions: &discordgo.MessageAllowedMentions{Parse: []discordgo.AllowedMentionType{}}}, discordgo.WithContext(ctx), discordgo.WithRestRetries(0))
	if err != nil {
		var rest *discordgo.RESTError
		if errors.As(err, &rest) && rest.Response != nil && rest.Response.StatusCode >= 400 && rest.Response.StatusCode < 500 {
			_, resetErr := s.Exec("UPDATE size_warnings SET state='pending',queued_thread='' WHERE id=?", id)
			return errors.Join(err, resetErr)
		}
		return fmt.Errorf("warning delivery uncertain; check Discord before retrying: %w", err)
	}
	_, err = s.Exec("UPDATE size_warnings SET state='sent' WHERE id=?", id)
	return err
}
