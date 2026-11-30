package main

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"time"
	"unicode/utf16"
)

type issue struct {
	Number  int
	Title   string
	Created time.Time `json:"created_at"`
	PR      *struct{} `json:"pull_request"`
}
type cursor struct {
	Created time.Time
	Numbers map[int]bool
}
type githubAPI struct{ base, token string }

var client = &http.Client{Timeout: 30 * time.Second}

// Sort by creation time so later edits, closures and merges do not become
// new notifications. Remember all numbers at the boundary (timestamps tie).
func (api githubAPI) changes(ctx context.Context, repo string, previous cursor, initialized bool) (cursor, []issue, error) {
	next := cursor{Created: previous.Created, Numbers: map[int]bool{}}
	for n := range previous.Numbers {
		next.Numbers[n] = true
	}
	var fresh []issue
	seen := map[int]bool{}
	for page := 1; ; page++ {
		endpoint := fmt.Sprintf("%s/repos/%s/issues?state=all&sort=created&direction=desc&per_page=100&page=%d", api.base, repo, page)
		req, err := http.NewRequestWithContext(ctx, "GET", endpoint, nil)
		if err != nil {
			return previous, nil, err
		}
		req.Header.Set("Accept", "application/vnd.github+json")
		if api.token != "" {
			req.Header.Set("Authorization", "Bearer "+api.token)
		}
		res, err := client.Do(req)
		if err != nil {
			return previous, nil, err
		}
		if res.StatusCode != http.StatusOK {
			res.Body.Close()
			return previous, nil, fmt.Errorf("GitHub HTTP %d", res.StatusCode)
		}
		var rows []issue
		err = json.NewDecoder(res.Body).Decode(&rows)
		res.Body.Close()
		if err != nil {
			return previous, nil, err
		}
		for _, item := range rows {
			if item.Created.IsZero() || item.Number <= 0 {
				return previous, nil, errors.New("invalid GitHub issue")
			}
			if item.Created.Before(previous.Created) || (!initialized && item.Created.Before(next.Created)) {
				return next, fresh, nil
			}
			if item.Created.After(next.Created) {
				next = cursor{item.Created, map[int]bool{}}
			}
			if item.Created.Equal(next.Created) {
				next.Numbers[item.Number] = true
			}
			if initialized && !seen[item.Number] && !(item.Created.Equal(previous.Created) && previous.Numbers[item.Number]) {
				fresh = append(fresh, item)
			}
			seen[item.Number] = true
		}
		if !strings.Contains(res.Header.Get("Link"), `rel="next"`) {
			return next, fresh, nil
		}
	}
}

type report struct{ Source, Key, Body string }
type state struct {
	Repos   map[string]cursor
	Pending []report
}

func save(path string, s state) error {
	tmp, err := os.CreateTemp(filepath.Dir(path), "snapshot-*")
	if err != nil {
		return err
	}
	defer os.Remove(tmp.Name())
	err = json.NewEncoder(tmp).Encode(s)
	if err == nil {
		err = tmp.Sync()
	}
	if err = errors.Join(err, tmp.Close()); err != nil {
		return err
	}
	return os.Rename(tmp.Name(), path)
}

func reports(lines []string) []report {
	if len(lines) == 0 {
		return nil
	}
	batch := rand.Text()
	header := fmt.Sprintf("GitHub に新しい PR・Issue が計%d件届いたよ。", len(lines))
	var result []report
	body := header
	for _, line := range lines {
		// Leave room for the Discord owner mention added by niao-disco.
		if len(utf16.Encode([]rune(body+"\n"+line))) > 1950 {
			result = append(result, report{Key: fmt.Sprintf("%s-%d", batch, len(result)), Body: body})
			body = "GitHub の新着（続き）"
		}
		body += "\n" + line
	}
	result = append(result, report{Key: fmt.Sprintf("%s-%d", batch, len(result)), Body: body})
	for i := range result {
		result[i].Source = "github-poller-continuation"
	}
	result[0].Source = "github-poller"
	return result
}

func poll(ctx context.Context, dir string, repos []string, api githubAPI, enqueue func(report) error) error {
	if err := os.MkdirAll(dir, 0700); err != nil {
		return err
	}
	lock, err := os.OpenFile(filepath.Join(dir, "poll.lock"), os.O_CREATE|os.O_RDWR, 0600)
	if err != nil {
		return err
	}
	defer lock.Close()
	if err := syscall.Flock(int(lock.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		if errors.Is(err, syscall.EWOULDBLOCK) {
			return nil
		}
		return err
	}
	path := filepath.Join(dir, "state.json")
	s := state{Repos: map[string]cursor{}}
	data, err := os.ReadFile(path)
	if err == nil {
		if err := json.Unmarshal(data, &s); err != nil {
			return err
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		return err
	}
	if s.Repos == nil {
		return errors.New("invalid repository checkpoint")
	}
	drain := func() error {
		for _, r := range s.Pending {
			if err := enqueue(r); err != nil {
				return err
			}
		}
		if len(s.Pending) > 0 {
			s.Pending = nil
			return save(path, s)
		}
		return nil
	}
	if err := drain(); err != nil {
		return err
	}
	var lines []string
	var problems []error
	for _, repo := range repos {
		prior, ok := s.Repos[repo]
		next, items, err := api.changes(ctx, repo, prior, ok)
		if err != nil {
			problems = append(problems, fmt.Errorf("%s: %w", repo, err))
			continue
		}
		s.Repos[repo] = next
		for i := len(items) - 1; i >= 0; i-- {
			item := items[i]
			kind, route := "Issue", "issues"
			if item.PR != nil {
				kind, route = "PR", "pull"
			}
			title := []rune(strings.Join(strings.Fields(item.Title), " "))
			if len(title) > 220 {
				title = append(title[:219], '…')
			}
			lines = append(lines, fmt.Sprintf("%s %s#%d %s\n<https://github.com/%s/%s/%d>", kind, repo, item.Number, string(title), repo, route, item.Number))
		}
	}
	// Persist the exact batch and its keys before enqueue. A crash after
	// enqueue replays the same keys against the outbox's uniqueness constraint.
	s.Pending = reports(lines)
	if err := save(path, s); err != nil {
		return err
	}
	return errors.Join(append(problems, drain())...)
}
