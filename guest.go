package main

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"net/http"
	"os"
	"strings"
	"time"

	"github.com/bwmarrin/discordgo"
)

func chatCommand(content string) (string, bool) {
	fields := strings.Fields(content)
	if len(fields) == 0 || fields[0] != "!chat" {
		return "", false
	}
	return strings.TrimSpace(strings.TrimPrefix(strings.TrimSpace(content), "!chat")), true
}

func guestText(ctx context.Context, e event, model string) (string, error) {
	prompt := e.Content
	switch e.Trigger {
	case "chat":
		prompt, _ = chatCommand(e.Content)
		if prompt == "" {
			return "「!chat 今日の気分は？」みたいに、話したいことを書いてね。", nil
		}
	case "ping":
		return "pong", nil
	case "greeting":
		return "やっほー！", nil
	}
	if model == "" {
		return "今は挨拶と ping に返事できるよ。気軽に声をかけてね！", nil
	}
	payload, err := json.Marshal(map[string]any{
		"model": model, "stream": false, "think": false, "options": map[string]int{"num_predict": 300},
		"messages": []map[string]string{
			{"role": "system", "content": "あなたは Discord で雑談する Niao です。" + discordTone + "返事は簡潔に。ツールや作業環境へのアクセスはありません。"},
			{"role": "user", "content": prompt},
		},
	})
	if err != nil {
		return "", err
	}
	ctx, cancel := context.WithTimeout(ctx, 90*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, "POST", "http://127.0.0.1:11434/api/chat", bytes.NewReader(payload))
	if err != nil {
		return "", err
	}
	req.Header.Set("Content-Type", "application/json")
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		return "", err
	}
	defer res.Body.Close()
	if res.StatusCode != 200 {
		return "", fmt.Errorf("Ollama returned %s", res.Status)
	}
	var out struct{ Message struct{ Content string } }
	if err = json.NewDecoder(res.Body).Decode(&out); err != nil {
		return "", err
	}
	body := strings.TrimSpace(out.Message.Content)
	if body == "" {
		return "", errors.New("Ollama returned empty content")
	}
	// Even a non-BMP rune fits into two UTF-16 units.
	runes := []rune(body)
	if len(runes) > 1000 {
		body = string(runes[:999]) + "…"
	}
	return body, nil
}

func guestLoop(ctx context.Context, s *store, d *discordgo.Session) error {
	for ctx.Err() == nil {
		e, err := s.next("guest")
		switch {
		case errors.Is(err, sql.ErrNoRows):
			select {
			case <-ctx.Done():
				return nil
			case <-time.After(time.Second):
			}
			continue
		case err != nil:
			return err
		}
		body, err := guestText(ctx, e, os.Getenv("NIAO_GUEST_MODEL"))
		if err != nil {
			log.Printf("guest chat %s: %v", e.ID, err)
			body = "今はちょっと雑談モデルにつながらないみたい。また声をかけてね。"
		}
		if ctx.Err() != nil {
			return nil
		}
		if err = s.reply(ctx, d, e, body); err != nil {
			var rest *discordgo.RESTError
			var sent *sentReplyError
			var uncertain *uncertainReplyError
			if errors.As(err, &sent) || errors.As(err, &uncertain) {
				log.Printf("guest reply %s: %v", e.ID, err)
			} else if ctx.Err() != nil {
				return nil
			} else if errors.As(err, &rest) && rest.Response.StatusCode == http.StatusNotFound {
				log.Printf("guest reply target %s disappeared", e.ID)
			} else {
				log.Printf("guest reply %s: %v; retrying in 30s", e.ID, err)
				select {
				case <-ctx.Done():
					return nil
				case <-time.After(30 * time.Second):
				}
				continue
			}
		}
		if err := s.ack(e.ID, "guest"); err != nil {
			return err
		}
	}
	return nil
}
