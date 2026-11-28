package forgelane_test

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/giantswarm/devctl/v8/pkg/agentcli"
	"github.com/giantswarm/devctl/v8/pkg/forgelane"
)

func TestParseAddress(t *testing.T) {
	for address, want := range map[string]string{
		"127.0.0.1:8081":         "http://127.0.0.1:8081/",
		"http://127.0.0.1:8081/": "http://127.0.0.1:8081/",
		"http://localhost:8081":  "http://localhost:8081/",
		"http://[::1]:8081":      "http://[::1]:8081/",
	} {
		got, err := forgelane.ParseAddress(address)
		if err != nil || got.String() != want {
			t.Errorf("%s: got %v, %v, want %s", address, got, err, want)
		}
	}
	for _, address := range []string{"https://127.0.0.1:8081/", "http://10.0.0.1:8081/", "http://lane.example:8081/", "http://user@127.0.0.1:8081/", ""} {
		if got, err := forgelane.ParseAddress(address); err == nil {
			t.Errorf("%q was accepted as %s", address, got)
		}
	}
}

// lane records what reaches it and answers answer.
type lane struct {
	mu       sync.Mutex
	requests []*http.Request
	answer   func(w http.ResponseWriter, r *http.Request)
}

func (l *lane) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	l.mu.Lock()
	l.requests = append(l.requests, r.Clone(context.Background()))
	l.mu.Unlock()
	if l.answer != nil {
		l.answer(w, r)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	_, _ = io.WriteString(w, `{}`)
}

func (l *lane) all() []*http.Request {
	l.mu.Lock()
	defer l.mu.Unlock()
	return append([]*http.Request(nil), l.requests...)
}

func serve(t *testing.T, l *lane) string {
	t.Helper()
	srv := httptest.NewServer(l)
	t.Cleanup(srv.Close)
	return srv.URL
}

// TestTransportHeaders: no credential reaches the lane; every request names
// its priority, and one whose path names no account names the owner.
func TestTransportHeaders(t *testing.T) {
	l := &lane{}
	base := serve(t, l)
	transport := &forgelane.Transport{Owner: "giantswarm", Priority: forgelane.PriorityStarting}
	client := &http.Client{Transport: transport}
	send := func(method, path, body string) {
		t.Helper()
		req, err := http.NewRequest(method, base+path, strings.NewReader(body))
		if err != nil {
			t.Fatal(err)
		}
		req.Header.Set("Authorization", "Bearer ghs_secret")
		req.Header.Set("Cookie", "session=1")
		resp, err := client.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		_ = resp.Body.Close()
	}
	send(http.MethodGet, "/repos/giantswarm/devctl/pulls/7", "")
	send(http.MethodGet, "/search/issues", "")
	send(http.MethodPost, "/graphql", `{"query":"query { viewer { login } }"}`)
	send(http.MethodPost, "/graphql", `{"query":" mutation { x }"}`)
	send(http.MethodPatch, "/repos/giantswarm/devctl/pulls/7", "{}")

	wantOwner := []string{"", "giantswarm", "giantswarm", "giantswarm", ""}
	for i, r := range l.all() {
		if r.Header.Get("Authorization") != "" || r.Header.Get("Cookie") != "" {
			t.Errorf("%s %s carried a credential to the lane", r.Method, r.URL.Path)
		}
		if got := r.Header.Get(forgelane.HeaderPriority); got != "starting" {
			t.Errorf("%s %s: priority %q, want starting", r.Method, r.URL.Path, got)
		}
		if got := r.Header.Get(forgelane.HeaderOwner); got != wantOwner[i] {
			t.Errorf("%s %s: owner %q, want %q", r.Method, r.URL.Path, got, wantOwner[i])
		}
	}
	if got, want := transport.Points(), (forgelane.Points{REST: 1 + 1 + 5, GraphQL: 1 + 5}); got != want {
		t.Errorf("points %+v, want %+v", got, want)
	}
}

// TestTransportRefusals: each refusal of the lane is a RefusedError in
// devctl's exit-code table, never retried.
func TestTransportRefusals(t *testing.T) {
	tests := []struct {
		reason     string
		status     int
		headers    map[string]string
		code       int
		verdict    agentcli.Verdict
		retryAfter time.Duration
	}{
		{reason: "saturated", status: 429, headers: map[string]string{"Retry-After": "13", forgelane.HeaderRetryAfterMs: "12500"}, code: agentcli.ExitTimeout, verdict: agentcli.VerdictPending, retryAfter: 12500 * time.Millisecond},
		{reason: "paused", status: 429, headers: map[string]string{"Retry-After": "60"}, code: agentcli.ExitTimeout, verdict: agentcli.VerdictPending, retryAfter: time.Minute},
		{reason: "reserve", status: 429, headers: map[string]string{"Retry-After": "30"}, code: agentcli.ExitTimeout, verdict: agentcli.VerdictPending, retryAfter: 30 * time.Second},
		{reason: "writes-off", status: 403, code: agentcli.ExitRefused, verdict: agentcli.VerdictRefused},
		{reason: "forbidden-path", status: 403, code: agentcli.ExitRefused, verdict: agentcli.VerdictRefused},
		{reason: "not-installed", status: 403, code: agentcli.ExitNotApplicable, verdict: agentcli.VerdictNotApplicable},
		{reason: "no-owner", status: 400, code: agentcli.ExitUsage, verdict: agentcli.VerdictUsage},
	}
	for _, tt := range tests {
		t.Run(tt.reason, func(t *testing.T) {
			l := &lane{answer: func(w http.ResponseWriter, _ *http.Request) {
				for k, v := range tt.headers {
					w.Header().Set(k, v)
				}
				w.Header().Set(forgelane.HeaderRefused, tt.reason)
				w.Header().Set("Content-Type", "application/json")
				w.WriteHeader(tt.status)
				_, _ = io.WriteString(w, `{"message":"refused by the lane"}`)
			}}
			base := serve(t, l)
			clock := agentcli.NewVirtualClock(time.Now())
			client := &http.Client{Transport: &agentcli.Retrying{Base: &forgelane.Transport{Owner: "o", SinglePoll: true}, Clock: clock}}
			resp, err := client.Get(base + "/repos/o/r/pulls/1")
			if err == nil {
				_ = resp.Body.Close()
				t.Fatal("the refusal reached the caller as an answer")
			}
			var refused *forgelane.RefusedError
			if !errors.As(err, &refused) {
				t.Fatalf("got %v, want a RefusedError", err)
			}
			code, verdict := agentcli.Outcome(err)
			if code != tt.code || verdict != tt.verdict || refused.RetryAfter != tt.retryAfter || refused.Message != "refused by the lane" {
				t.Errorf("got exit %d %s, retry after %s, message %q; want %d %s, %s", code, verdict, refused.RetryAfter, refused.Message, tt.code, tt.verdict, tt.retryAfter)
			}
			if n := len(l.all()); n != 1 {
				t.Errorf("the lane got %d requests, want the refused one only", n)
			}
		})
	}
}

// TestTransportUpstreamRetried: the lane's 502 upstream is GitHub not
// answering, which a read retries.
func TestTransportUpstreamRetried(t *testing.T) {
	calls := 0
	l := &lane{answer: func(w http.ResponseWriter, _ *http.Request) {
		calls++
		if calls == 1 {
			w.Header().Set(forgelane.HeaderRefused, "upstream")
			w.WriteHeader(http.StatusBadGateway)
			return
		}
		_, _ = io.WriteString(w, `{}`)
	}}
	base := serve(t, l)
	clock := agentcli.NewVirtualClock(time.Now())
	client := &http.Client{Transport: &agentcli.Retrying{Base: &forgelane.Transport{}, Clock: clock}}
	resp, err := client.Get(base + "/repos/o/r")
	if err != nil {
		t.Fatal(err)
	}
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusOK || calls != 2 {
		t.Errorf("status %d after %d calls, want 200 after a retry", resp.StatusCode, calls)
	}
}

// TestObserve: a poll is reported with its points, and the lane's pace is
// at least MinNextPoll.
func TestObserve(t *testing.T) {
	for answer, want := range map[string]int64{
		`{"nextPollMs": 42000, "roundPoints": 12}`: 42000,
		`{"nextPollMs": 500}`:                      forgelane.MinNextPoll.Milliseconds(),
	} {
		l := &lane{answer: func(w http.ResponseWriter, _ *http.Request) { _, _ = io.WriteString(w, answer) }}
		u, err := url.Parse(serve(t, l) + "/")
		if err != nil {
			t.Fatal(err)
		}
		state, err := forgelane.Lane{URL: u}.Observe(context.Background(), "giantswarm", "devctl.pr_wait:giantswarm/devctl#7", forgelane.Points{REST: 9, GraphQL: 1})
		if err != nil {
			t.Fatal(err)
		}
		if state.NextPollMs != want {
			t.Errorf("%s: nextPollMs %d, want %d", answer, state.NextPollMs, want)
		}
		r := l.all()[0]
		q := r.URL.Query()
		if r.URL.Path != "/_forge/lane" || q.Get("owner") != "giantswarm" || q.Get("observation") != "devctl.pr_wait:giantswarm/devctl#7" || q.Get("restPoints") != "9" || q.Get("graphqlPoints") != "1" {
			t.Errorf("report %s", r.URL)
		}
	}
}

func TestParsePriority(t *testing.T) {
	if p, err := forgelane.ParsePriority(""); err != nil || p != forgelane.PriorityContinuing {
		t.Errorf("empty: %s, %v", p, err)
	}
	if _, err := forgelane.ParsePriority("urgent"); agentcli.Exit(err) != agentcli.ExitUsage {
		t.Errorf("urgent: %v", err)
	}
}

// TestTransportWaitsOutA429: a call that polls on waits out the lane's 429
// as it waits out GitHub's rate limits, and the refused request costs
// nothing.
func TestTransportWaitsOutA429(t *testing.T) {
	calls := 0
	l := &lane{answer: func(w http.ResponseWriter, _ *http.Request) {
		calls++
		if calls == 1 {
			w.Header().Set(forgelane.HeaderRefused, forgelane.RefusedSaturated)
			w.Header().Set("Retry-After", "5")
			w.WriteHeader(http.StatusTooManyRequests)
			return
		}
		_, _ = io.WriteString(w, `{}`)
	}}
	base := serve(t, l)
	clock := agentcli.NewVirtualClock(time.Now())
	transport := &forgelane.Transport{}
	client := &http.Client{Transport: &agentcli.Retrying{Base: transport, Clock: clock}}
	resp, err := client.Get(base + "/repos/o/r")
	if err != nil {
		t.Fatal(err)
	}
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusOK || calls != 2 || transport.Points().REST != 1 {
		t.Errorf("status %d after %d calls, %d points; want 200 after waiting, 1 point", resp.StatusCode, calls, transport.Points().REST)
	}
}
