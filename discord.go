package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"time"
	"unicode/utf16"

	"github.com/bwmarrin/discordgo"
)

func discordSession() (*discordgo.Session, error) {
	token := os.Getenv("DISCORD_BOT_TOKEN")
	if token == "" {
		return nil, errors.New("set DISCORD_BOT_TOKEN")
	}
	return discordgo.New("Bot " + token)
}

func classify(c config, bot string, roles []string, m *discordgo.Message) (event, bool) {
	if m == nil || m.GuildID != c.guild || m.ChannelID != c.channel || m.Author == nil || m.Author.Bot || m.Author.ID == bot || m.WebhookID != "" ||
		(m.Type != discordgo.MessageTypeDefault && m.Type != discordgo.MessageTypeReply) {
		return event{}, false
	}
	e := event{ID: m.ID, Guild: m.GuildID, Channel: m.ChannelID, Author: m.Author.ID, Role: "guest", Content: m.Content, Time: m.Timestamp.UTC().Format(time.RFC3339Nano)}
	if e.Author == c.owner {
		e.Role = "owner"
	}
	if m.Type == discordgo.MessageTypeReply && m.MessageReference != nil {
		e.ReplyTo = m.MessageReference.MessageID
		if parent := m.ReferencedMessage; parent != nil && parent.Author != nil && parent.Author.ID == bot {
			e.Trigger = "reply"
		}
	}
	body := m.Content
	for _, u := range m.Mentions {
		if u != nil && u.ID == bot {
			e.Trigger = "mention"
			body = strings.NewReplacer("<@"+bot+">", "", "<@!"+bot+">", "").Replace(body)
			break
		}
	}
	for _, id := range m.MentionRoles {
		if id != c.guild && slices.Contains(roles, id) {
			e.Trigger = "mention"
			body = strings.ReplaceAll(body, "<@&"+id+">", "")
		}
	}
	e.Mentioned = e.Trigger == "mention"
	switch strings.ToLower(strings.TrimSpace(body)) {
	case "ping":
		e.Trigger = "ping"
	case "こんにちは", "こんばんは", "おはよう", "hello", "hi":
		e.Trigger = "greeting"
	}
	return e, true
}

func (s *store) reply(ctx context.Context, d *discordgo.Session, e event, body string) error {
	if strings.TrimSpace(body) == "" || len(utf16.Encode([]rune(body))) > 2000 {
		return errors.New("reply must contain 1–2000 Discord text units")
	}
	m := discordgo.Message{ID: e.ID, ChannelID: e.Channel, GuildID: e.Guild}
	sent, err := d.ChannelMessageSendComplex(e.Channel, &discordgo.MessageSend{Content: body, Reference: m.Reference(),
		AllowedMentions: &discordgo.MessageAllowedMentions{Parse: []discordgo.AllowedMentionType{}}}, discordgo.WithContext(ctx))
	if err != nil {
		return err
	}
	if sent == nil || sent.ID == "" {
		return &sentReplyError{errors.New("missing Discord message ID")}
	}
	if err := s.recordReply(sent.ID, e.ID, body); err != nil {
		return &sentReplyError{fmt.Errorf("message %s: %w", sent.ID, err)}
	}
	return nil
}

type sentReplyError struct{ cause error }

func (e *sentReplyError) Error() string {
	return "Discord accepted the reply; verify before retrying: " + e.cause.Error()
}

func (s *store) acknowledgeMention(ctx context.Context, d *discordgo.Session, e event) {
	if err := d.MessageReactionAdd(e.Channel, e.ID, "👀", discordgo.WithContext(ctx)); err != nil && ctx.Err() == nil {
		log.Printf("reaction to %s: %v", e.ID, err)
		if err := s.reply(ctx, d, e, "呼んでくれてありがと、見てるよ！"); err != nil {
			log.Printf("mention reply to %s: %v", e.ID, err)
		}
	}
}

func listen(ctx context.Context, s *store, d *discordgo.Session, ready chan<- struct{}) error {
	lock, err := os.OpenFile(filepath.Join(s.cfg.dir, "listen.lock"), os.O_CREATE|os.O_RDWR, 0600)
	if err != nil {
		return err
	}
	defer lock.Close()
	if err = syscall.Flock(int(lock.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		return fmt.Errorf("acquire listener lock: %w", err)
	}
	d.Identify.Intents = discordgo.IntentsGuilds | discordgo.IntentsGuildMessages | discordgo.IntentsMessageContent
	d.StateEnabled = false
	d.SyncEvents = true
	fatal := make(chan error, 1)
	fail := func(err error) {
		select {
		case fatal <- err:
		default:
		}
	}
	mentions := make(chan event, 64)
	feedbackCtx, stopFeedback := context.WithCancel(ctx)
	feedbackDone := make(chan struct{})
	go func() {
		defer close(feedbackDone)
		for {
			select {
			case <-feedbackCtx.Done():
				return
			case e := <-mentions:
				s.acknowledgeMention(feedbackCtx, d, e)
			}
		}
	}()
	defer func() { stopFeedback(); <-feedbackDone }()
	var bot string
	var roles []string
	d.AddHandler(func(_ *discordgo.Session, r *discordgo.Ready) {
		bot = r.User.ID
		roles = nil
		log.Printf("listening in channel %s as %s", s.cfg.channel, bot)
	})
	d.AddHandler(func(_ *discordgo.Session, g *discordgo.GuildCreate) {
		if g.ID != s.cfg.guild {
			return
		}
		roles = nil
		for _, member := range g.Members {
			if member.User != nil && member.User.ID == bot {
				roles = member.Roles
				log.Printf("loaded %d bot roles", len(roles))
				break
			}
		}
	})
	d.AddHandler(func(_ *discordgo.Session, m *discordgo.GuildMemberUpdate) {
		if m.GuildID == s.cfg.guild && m.User != nil && m.User.ID == bot {
			roles = m.Roles
		}
	})
	d.AddHandler(func(_ *discordgo.Session, m *discordgo.MessageCreate) {
		e, ok := classify(s.cfg, bot, roles, m.Message)
		if !ok {
			return
		}
		fresh, err := s.record(e)
		if err != nil {
			fail(err)
			return
		}
		if fresh {
			if e.Mentioned {
				select {
				case mentions <- e:
				case <-feedbackCtx.Done():
					return
				}
			}
			if err := json.NewEncoder(os.Stdout).Encode(e); err != nil {
				fail(err)
			}
		}
	})
	if err := d.Open(); err != nil {
		return err
	}
	defer d.Close()
	if ready != nil {
		ready <- struct{}{}
	}
	workerCtx, cancel := context.WithCancel(ctx)
	done := make(chan struct{})
	go func() {
		defer close(done)
		if err := guestLoop(workerCtx, s, d); err != nil {
			fail(err)
		}
	}()
	defer func() { cancel(); <-done }()
	select {
	case <-ctx.Done():
		return nil
	case err := <-fatal:
		return err
	}
}
