package main

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strconv"
	"strings"

	"github.com/bwmarrin/discordgo"
)

func snowflake(s string) bool {
	n, err := strconv.ParseUint(s, 10, 64)
	return err == nil && n > 0 && strconv.FormatUint(n, 10) == s
}

type messageLocation struct{ channel, id string }

func lookupTarget(c config, raw string) (messageLocation, error) {
	if snowflake(raw) {
		return messageLocation{c.watched()[0], raw}, nil
	}
	u, err := url.Parse(strings.Trim(raw, "<>"))
	if err == nil && u.Scheme == "https" && u.Host == "discord.com" && u.User == nil {
		p := strings.Split(strings.TrimPrefix(u.Path, "/"), "/")
		if len(p) == 4 && p[0] == "channels" && p[1] == c.guild && snowflake(p[2]) && snowflake(p[3]) {
			return messageLocation{p[2], p[3]}, nil
		}
	}
	return messageLocation{}, errors.New("expected a message ID or a Discord message link in the configured server")
}

type liveMessage struct {
	ID          string                         `json:"message_id"`
	Channel     string                         `json:"channel_id"`
	Author      string                         `json:"author,omitempty"`
	AuthorID    string                         `json:"author_id,omitempty"`
	Content     string                         `json:"content"`
	Embeds      []*discordgo.MessageEmbed      `json:"embeds,omitempty"`
	Attachments []*discordgo.MessageAttachment `json:"attachments,omitempty"`
	Forwarded   []liveMessage                  `json:"forwarded,omitempty"`
	Reference   *discordgo.MessageReference    `json:"reference,omitempty"`
}

func liveContent(m *discordgo.Message) liveMessage {
	out := liveMessage{ID: m.ID, Channel: m.ChannelID, Content: m.Content, Reference: m.MessageReference, Embeds: m.Embeds, Attachments: m.Attachments}
	if m.Author != nil {
		out.Author = m.Author.Username
		out.AuthorID = m.Author.ID
	}
	for _, snap := range m.MessageSnapshots {
		if snap.Message != nil {
			out.Forwarded = append(out.Forwarded, liveContent(snap.Message))
		}
	}
	return out
}

type lookupResult struct {
	Messages      []liveMessage `json:"messages"`
	ThreadStarter *liveMessage  `json:"thread_starter,omitempty"`
	Warnings      []string      `json:"warnings,omitempty"`
}

func lookup(ctx context.Context, d *discordgo.Session, c config, raw string) (lookupResult, error) {
	var out lookupResult
	start, err := lookupTarget(c, raw)
	if err != nil {
		return out, err
	}
	opt := discordgo.WithContext(ctx)
	parent := start.channel
	if !c.watches(start.channel) {
		thread, err := d.Channel(start.channel, opt)
		if err != nil {
			return out, err
		}
		if !thread.IsThread() || !c.watches(thread.ParentID) || thread.GuildID != c.guild {
			return out, errors.New("message outside the configured channel and its threads")
		}
		parent = thread.ParentID
	} else if start.channel != c.channel {
		info, err := d.Channel(start.channel, opt)
		if err != nil {
			return out, err
		}
		if info.GuildID != c.guild {
			return out, errors.New("channel outside configured server")
		}
	}
	at := start
	seen := map[messageLocation]bool{}
	for {
		m, err := d.ChannelMessage(at.channel, at.id, opt)
		if err != nil {
			if len(out.Messages) == 0 {
				return out, err
			}
			out.Warnings = append(out.Warnings, fmt.Sprintf("read referenced message %s: %v", at.id, err))
			break
		}
		seen[at] = true
		out.Messages = append(out.Messages, liveContent(m))
		ref := m.MessageReference
		if ref == nil || !snowflake(ref.MessageID) || ref.Type == discordgo.MessageReferenceTypeForward {
			break
		}
		channel := ref.ChannelID
		if channel == "" {
			channel = at.channel
		}
		if (ref.GuildID != "" && ref.GuildID != c.guild) || (channel != start.channel && channel != parent) {
			out.Warnings = append(out.Warnings, "reference outside configured conversation")
			break
		}
		at = messageLocation{channel, ref.MessageID}
		if seen[at] {
			break
		}
		if len(out.Messages) >= 8 {
			out.Warnings = append(out.Warnings, "reply chain limited to eight messages")
			break
		}
	}
	if start.channel != parent {
		// A thread created from a message shares its ID with the parent post.
		// Forum starters instead live inside the thread itself.
		m, err := d.ChannelMessage(parent, start.channel, opt)
		var rest *discordgo.RESTError
		if errors.As(err, &rest) && rest.Response.StatusCode == http.StatusNotFound {
			m, err = d.ChannelMessage(start.channel, start.channel, opt)
		}
		if err != nil {
			out.Warnings = append(out.Warnings, fmt.Sprintf("read thread starter: %v", err))
		} else {
			starter := liveContent(m)
			out.ThreadStarter = &starter
		}
	}
	return out, nil
}
