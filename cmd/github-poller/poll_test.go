package main

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func TestPollBaselineCatchupAndRetry(t *testing.T) {
	date := time.Unix(120, 0).UTC()
	rows := []issue{{Number: 1, Title: "existing", Created: date}}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		q := r.URL.Query()
		if r.URL.Path != "/repos/owner/repo/issues" || q.Get("state") != "all" || q.Get("sort") != "created" || q.Get("direction") != "desc" {
			t.Errorf("unexpected URL: %s", r.URL)
		}
		page := rows
		if len(rows) > 1 {
			if q.Get("page") == "1" {
				w.Header().Set("Link", `<next>; rel="next"`)
				page = rows[:1]
			} else {
				page = rows[1:]
			}
		}
		json.NewEncoder(w).Encode(page)
	}))
	defer server.Close()
	dir := t.TempDir()
	var attempts []report
	fail := false
	run := func() error {
		return poll(context.Background(), dir, []string{"owner/repo"}, githubAPI{base: server.URL}, func(r report) error {
			attempts = append(attempts, r)
			if fail {
				return errors.New("enqueue interrupted")
			}
			return nil
		})
	}
	if err := run(); err != nil || len(attempts) != 0 {
		t.Fatal(err, attempts)
	}
	rows = append([]issue{{Number: 3, Title: "merged", Created: date.Add(time.Hour), PR: &struct{}{}}, {Number: 2, Title: "closed", Created: date}}, rows...)
	fail = true
	if err := run(); err == nil {
		t.Fatal("expected interruption")
	}
	fail = false
	if err := run(); err != nil {
		t.Fatal(err)
	}
	if err := run(); err != nil {
		t.Fatal(err)
	}
	if len(attempts) != 2 || attempts[0] != attempts[1] || attempts[0].Source != "github-poller" || !strings.Contains(attempts[0].Body, "pull/3") || !strings.Contains(attempts[0].Body, "issues/2") || strings.Contains(attempts[0].Body, "existing") {
		t.Fatal(attempts)
	}
}

func TestBatchMentionsOnlyOnce(t *testing.T) {
	rows := reports([]string{strings.Repeat("長", 1050), strings.Repeat("長", 1050)})
	if len(rows) != 2 || rows[0].Source != "github-poller" || rows[1].Source != "github-poller-continuation" || rows[0].Key == rows[1].Key {
		t.Fatal("unexpected batch split")
	}
}
