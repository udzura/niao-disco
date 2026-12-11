package main

import (
	"context"
	"errors"
	"fmt"
	"time"
)

func recordPowerEvent(ctx context.Context, c config, event string, at time.Time) error {
	var message string
	switch event {
	case "sleep":
		message = "🌙 <t:%d:t> にスリープに入るよ。"
	case "wake":
		message = "☀️ <t:%d:t> に復帰したよ！"
	default:
		return errors.New("expected power-event sleep or wake")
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
	key := fmt.Sprintf("%s:%d", event, at.Unix())
	if err := s.enqueue(ctx, "power", key, fmt.Sprintf(message, at.Unix())); err != nil {
		return err
	}
	if event == "wake" {
		return nil
	}
	// SleepWatcher releases the sleep acknowledgement when this hook exits.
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
			err := s.QueryRowContext(wait, "SELECT state FROM outbox WHERE guild=? AND channel=? AND source='power' AND item_key=?", c.guild, c.channel, key).Scan(&state)
			if wait.Err() != nil {
				return ctx.Err()
			}
			if err != nil || (state != "pending" && state != "sending") {
				return err
			}
		}
	}
}
