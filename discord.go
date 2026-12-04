package main

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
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
	if m == nil || m.GuildID != c.guild || !c.watches(m.ChannelID) || m.Author == nil || m.Author.Bot || m.Author.ID == bot || m.WebhookID != "" ||
		(m.Type != discordgo.MessageTypeDefault && m.Type != discordgo.MessageTypeReply) {
		return event{}, false
	}
	e := event{ID: m.ID, Guild: m.GuildID, Channel: m.ChannelID, Author: m.Author.ID, Role: "guest", Content: m.Content, Time: m.Timestamp.UTC().Format(time.RFC3339Nano)}
	if e.Author == c.owner {
		e.Role = "owner"
	} else if slices.Contains(c.trusted, e.Author) {
		e.Role = "trusted"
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
	if _, ok := chatCommand(m.Content); ok {
		e.Trigger = "chat"
		return e, true
	}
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
	id, err := postMessage(ctx, d, e.Channel, body, m.Reference(), "", rand.Text()[:25])
	if err != nil {
		return err
	}
	if err := s.recordReply(id, e.ID, body); err != nil {
		return &sentReplyError{fmt.Errorf("message %s: %w", id, err)}
	}
	return nil
}

func postMessage(ctx context.Context, d *discordgo.Session, channel, body string, ref *discordgo.MessageReference, mentionUser, nonce string, options ...discordgo.RequestOption) (string, error) {
	mentions := &discordgo.MessageAllowedMentions{Parse: []discordgo.AllowedMentionType{}}
	if mentionUser != "" {
		mentions.Users = []string{mentionUser}
	}
	payload := struct {
		discordgo.MessageSend
		Nonce        string `json:"nonce"`
		EnforceNonce bool   `json:"enforce_nonce"`
	}{
		MessageSend: discordgo.MessageSend{Content: body, Reference: ref,
			AllowedMentions: mentions},
		Nonce: nonce, EnforceNonce: true,
	}
	endpoint := discordgo.EndpointChannelMessages(channel)
	options = append(options, discordgo.WithContext(ctx))
	response, err := d.RequestWithBucketID(http.MethodPost, endpoint, &payload, endpoint, options...)
	var rest *discordgo.RESTError
	if errors.As(err, &rest) && rest.Response.StatusCode == http.StatusGatewayTimeout {
		// Discord only retains nonces for a few minutes. Reconcile immediately
		// and avoid a delayed retry if Discord is rate limiting this request.
		recovery, cancel := context.WithTimeout(ctx, 15*time.Second)
		defer cancel()
		response, err = d.RequestWithBucketID(http.MethodPost, endpoint, &payload, endpoint,
			discordgo.WithContext(recovery), discordgo.WithRestRetries(0), discordgo.WithRetryOnRatelimit(false))
		if err != nil {
			return "", &uncertainReplyError{err}
		}
	}
	if err != nil {
		return "", err
	}
	var sent struct {
		ID string `json:"id"`
	}
	if err := json.Unmarshal(response, &sent); err != nil {
		return "", &sentReplyError{err}
	}
	if sent.ID == "" {
		return "", &sentReplyError{errors.New("missing Discord message ID")}
	}
	return sent.ID, nil
}

type uncertainReplyError struct{ cause error }

func (e *uncertainReplyError) Error() string {
	return "reply delivery unknown after HTTP 504; check Discord before retrying: " + e.cause.Error()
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
	type mentionFeedback struct {
		event  event
		result recordResult
	}
	mentions := make(chan mentionFeedback, 64)
	feedbackCtx, stopFeedback := context.WithCancel(ctx)
	feedbackDone := make(chan struct{})
	go func() {
		defer close(feedbackDone)
		for {
			select {
			case <-feedbackCtx.Done():
				return
			case feedback := <-mentions:
				if feedback.result.limitUntil.IsZero() {
					s.acknowledgeMention(feedbackCtx, d, feedback.event)
				} else {
					body := fmt.Sprintf("この5時間のメンション上限（%d回）に達したよ。<t:%d:t> からまた呼んでね！", feedback.result.limit, (feedback.result.limitUntil.UnixMilli()+999)/1000)
					if err := s.reply(feedbackCtx, d, feedback.event, body); err != nil {
						log.Printf("mention limit reply to %s: %v", feedback.event.ID, err)
					}
				}
			}
		}
	}()
	defer func() { stopFeedback(); <-feedbackDone }()
	type recoveryState struct {
		after    string
		caughtUp atomic.Bool
	}
	recovery := make(map[string]*recoveryState)
	for _, channel := range s.cfg.watched() {
		after, err := s.recoveryCursor(channel, time.Now())
		if err != nil {
			return err
		}
		recovery[channel] = &recoveryState{after: after}
	}
	type identity struct {
		bot   string
		roles []string
		known bool
	}
	var first identity
	var guildOnce sync.Once
	guildReady := make(chan struct{})
	var bot string
	var roles []string
	d.AddHandler(func(_ *discordgo.Session, r *discordgo.Ready) {
		bot = r.User.ID
		roles = nil
		log.Printf("listening in channels %v as %s", s.cfg.watched(), bot)
	})
	d.AddHandler(func(_ *discordgo.Session, g *discordgo.GuildCreate) {
		if g.ID != s.cfg.guild {
			return
		}
		roles = nil
		known := false
		for _, member := range g.Members {
			if member.User != nil && member.User.ID == bot {
				known = true
				roles = member.Roles
				log.Printf("loaded %d bot roles", len(roles))
				break
			}
		}
		guildOnce.Do(func() { first = identity{bot, slices.Clone(roles), known}; close(guildReady) })
	})
	d.AddHandler(func(_ *discordgo.Session, m *discordgo.GuildMemberUpdate) {
		if m.GuildID == s.cfg.guild && m.User != nil && m.User.ID == bot {
			roles = m.Roles
		}
	})
	receive := func(e event) error {
		result, err := s.record(e)
		if err != nil || (!result.accepted && result.limitUntil.IsZero()) {
			return err
		}
		if e.Mentioned {
			select {
			case mentions <- mentionFeedback{e, result}:
			case <-feedbackCtx.Done():
				return feedbackCtx.Err()
			}
		}
		if !result.accepted {
			return nil
		}
		return json.NewEncoder(os.Stdout).Encode(e)
	}
	d.AddHandler(func(_ *discordgo.Session, m *discordgo.MessageCreate) {
		if e, ok := classify(s.cfg, bot, roles, m.Message); ok {
			if err := receive(e); err != nil {
				fail(err)
				return
			}
			if recovery[e.Channel].caughtUp.Load() {
				if err := s.advanceCursor(e.Channel, e.ID); err != nil {
					fail(err)
				}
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
	var workers sync.WaitGroup
	for channel, state := range recovery {
		workers.Go(func() {
			select {
			case <-guildReady:
			case <-workerCtx.Done():
				return
			}
			who := first
			after := state.after
			for workerCtx.Err() == nil {
				var recoverErr error
				if !who.known {
					member, err := d.GuildMember(s.cfg.guild, who.bot, discordgo.WithContext(workerCtx))
					if err == nil {
						who.roles, who.known = member.Roles, true
					}
					recoverErr = err
				}
				if recoverErr == nil {
					info, err := d.Channel(channel, discordgo.WithContext(workerCtx))
					if err != nil {
						recoverErr = err
					} else if info.GuildID != s.cfg.guild {
						fail(errors.New("history channel outside configured guild"))
						return
					}
				}
				if recoverErr == nil {
					recoverErr = s.recoverMentions(channel, after, who.bot, who.roles, func(cursor string) ([]*discordgo.Message, error) {
						return d.ChannelMessages(channel, 100, "", cursor, "", discordgo.WithContext(workerCtx))
					}, receive)
				}
				if recoverErr == nil {
					state.caughtUp.Store(true)
					log.Printf("mention recovery complete for channel %s", channel)
					return
				}
				if workerCtx.Err() != nil {
					return
				}
				log.Printf("mention recovery for channel %s: %v; retrying in one minute", channel, recoverErr)
				select {
				case <-workerCtx.Done():
					return
				case <-time.After(time.Minute):
				}
				if cursor, err := s.recoveryCursor(channel, time.Now()); err == nil {
					after = cursor
				}
			}
		})
	}
	for _, loop := range []func(context.Context, *store, *discordgo.Session) error{guestLoop, outboxLoop} {
		workers.Go(func() {
			if err := loop(workerCtx, s, d); err != nil && workerCtx.Err() == nil {
				fail(err)
			}
		})
	}
	defer func() { cancel(); stopFeedback(); workers.Wait() }()
	select {
	case <-ctx.Done():
		return nil
	case err := <-fatal:
		return err
	}
}
