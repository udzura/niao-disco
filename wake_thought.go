package main

import (
	"context"
	"fmt"
	"strings"
)

// Wait for the ordinary wake announcement to reach Discord. Its nonce ties
// one thought to one wake, including across notifier restarts and handoffs.
const waitingWakeThought = `FROM power_sleeps p JOIN outbox w ON w.id=p.long_wake_id
	WHERE w.guild=? AND w.channel=? AND w.state='sent'
	AND NOT EXISTS (SELECT 1 FROM outbox t WHERE t.guild=w.guild AND t.channel=w.channel
		AND t.source='wake-thought' AND t.item_key=w.nonce)`

func notifyWakeThought(ctx context.Context, s *store, thread string) error {
	var token string
	err := s.QueryRowContext(ctx, "SELECT w.nonce "+waitingWakeThought+`
		AND NOT EXISTS (SELECT 1 FROM notifications WHERE thread=? AND message_id='wake-thought:'||w.nonce)
		ORDER BY w.id LIMIT 1`, s.cfg.guild, s.cfg.channel, thread).Scan(&token)
	if err != nil {
		return err
	}
	prompt := fmt.Sprintf("Niao が4時間以上のスリープから復帰しました。Discord のみんなに向けて「今日の一言」を日本語で一文、あなた自身の言葉で考えてください。%s 朝とは限りません。個人情報や非公開の会話を含めず、見出しを除いた本文だけを ./niao-disco wake-thought --id %s の標準入力に渡してください。投稿は送信ワーカーが担当します。", discordTone, token)
	if err := queueMessage(ctx, thread, prompt); err != nil {
		return err
	}
	_, err = s.ExecContext(ctx, "INSERT OR IGNORE INTO notifications(thread,message_id) VALUES(?,?)", thread, "wake-thought:"+token)
	return err
}

func (s *store) finishWakeThought(ctx context.Context, token, body string) error {
	if err := validateOutboxBody(body); err != nil {
		return err
	}
	var id int64
	if err := s.QueryRowContext(ctx, "SELECT w.id "+waitingWakeThought+" AND w.nonce=?", s.cfg.guild, s.cfg.channel, token).Scan(&id); err != nil {
		return fmt.Errorf("wake thought unavailable: %w", err)
	}
	return s.enqueue(ctx, "wake-thought", token, "今日の一言\n"+strings.TrimSpace(body))
}
