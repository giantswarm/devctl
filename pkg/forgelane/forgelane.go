// Package forgelane is devctl serve's side of pro's forge lane: the loopback
// HTTP stand-in for https://api.github.com through which every GitHub
// request of one organization's App installation goes, one serial queue with
// pacing, a conditional cache and the installation's token per installation.
//
// devctl holds no GitHub credential in App mode. [Transport] sends its
// requests to the lane without one, names the lane's priority class and,
// where the path names no account, the installation's account, counts the
// points they cost, and turns the lane's refusals into a [*RefusedError].
// [Lane.Observe] reports what one observation's poll cost and answers when
// to poll it next.
package forgelane

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/giantswarm/devctl/v8/pkg/agentcli"
)

// EnvAddress is the environment variable pro reads the lane's address from;
// devctl serve reads the same one.
const EnvAddress = "PRO_FORGE_LANE_ADDRESS"

// The headers of the lane.
const (
	// HeaderOwner names the account whose installation's lane a request
	// takes when its path names none: GraphQL, and REST paths outside
	// /repos/{owner}, /orgs/{org} and /users/{user}.
	HeaderOwner = "X-Forge-Owner"
	// HeaderPriority is the request's priority class.
	HeaderPriority = "X-Forge-Priority"
	// HeaderMaxWait bounds how long the request may wait in its lane, in
	// milliseconds; the lane's default is 20,000.
	HeaderMaxWait = "X-Forge-Max-Wait-Ms"
	// HeaderCache says whether the lane answered from its cache: hit or miss.
	HeaderCache = "X-Forge-Cache"
	// HeaderRefused names why the lane refused a request.
	HeaderRefused = "X-Forge-Lane-Refused"
	// HeaderRetryAfterMs is a 429's Retry-After in milliseconds.
	HeaderRetryAfterMs = "X-Forge-Retry-After-Ms"
)

// DefaultMaxWait is the lane's own bound on a request's wait in its lane;
// a request whose deadline is nearer names that instead.
const DefaultMaxWait = 20 * time.Second

// CacheHit is HeaderCache of an answer the lane gave from its cache: GitHub
// answered 304 and the lane its cached 200.
const CacheHit = "hit"

// ParseAddress is the lane's address as a URL: http on a loopback host, as
// "127.0.0.1:8081" or "http://127.0.0.1:8081/". The lane takes no
// credential of its own, so devctl sends its requests to no other host.
func ParseAddress(address string) (*url.URL, error) {
	if !strings.Contains(address, "://") {
		address = "http://" + address
	}
	u, err := url.Parse(address)
	if err != nil {
		return nil, fmt.Errorf("the forge lane address %q: %w", address, err)
	}
	if u.Scheme != "http" || u.Host == "" || u.User != nil || u.RawQuery != "" || u.Fragment != "" {
		return nil, fmt.Errorf("the forge lane address %q is not http://<loopback host>:<port>/", address)
	}
	if !loopback(u.Hostname()) {
		return nil, fmt.Errorf("the forge lane address %q is not on loopback: the lane listens on the pod's loopback only", address)
	}
	u.Path = strings.TrimRight(u.Path, "/") + "/"
	return u, nil
}

func loopback(host string) bool {
	if host == "localhost" {
		return true
	}
	ip := net.ParseIP(host)
	return ip != nil && ip.IsLoopback()
}

// Priority is a request's class in its lane. The lane sends the oldest
// request of the highest waiting class its budget allows; under saturation
// the lower classes wait, and are refused, first.
type Priority string

// The classes, highest first.
const (
	// PriorityMerge is for merges and repairs.
	PriorityMerge Priority = "merge"
	// PriorityWrite is for every other write.
	PriorityWrite Priority = "write"
	// PriorityContinuing is for the observations of runs that hold a
	// lease, and the default of every read.
	PriorityContinuing Priority = "continuing"
	// PriorityStarting is for the observations of runs that wait to start,
	// and trigger sources.
	PriorityStarting Priority = "starting"
	// PriorityMetrics is for metrics and reports.
	PriorityMetrics Priority = "metrics"
)

// MetaPriority is the key of a tool call's _meta that names its priority
// class.
const MetaPriority = "giantswarm.io/priority"

// ParsePriority is the class named value; empty is [PriorityContinuing].
func ParsePriority(value string) (Priority, error) {
	switch p := Priority(value); p {
	case "":
		return PriorityContinuing, nil
	case PriorityMerge, PriorityWrite, PriorityContinuing, PriorityStarting, PriorityMetrics:
		return p, nil
	}
	return "", agentcli.NewExitError(agentcli.ExitUsage, agentcli.VerdictUsage,
		"_meta[%q] is %q: one of merge, write, continuing, starting or metrics", MetaPriority, value)
}

// The lane's reasons for a refusal, in HeaderRefused.
const (
	// RefusedSaturated (429): the request would wait in its lane past its
	// limit.
	RefusedSaturated = "saturated"
	// RefusedPaused (429): GitHub's rate limit paused the lane.
	RefusedPaused = "paused"
	// RefusedReserve (429): a starting or metrics request while the
	// primary budget is below its reserve.
	RefusedReserve = "reserve"
	// RefusedWritesOff (403): a write while the lane's writes are off.
	RefusedWritesOff = "writes-off"
	// RefusedForbiddenPath (403): a path that mints, lists or revokes
	// credentials.
	RefusedForbiddenPath = "forbidden-path"
	// RefusedNotInstalled (403): a write to an account the App is not
	// installed on.
	RefusedNotInstalled = "not-installed"
	// RefusedNoOwner (400): a request whose path names no account, without
	// HeaderOwner.
	RefusedNoOwner = "no-owner"
)

// RefusedError is a request the lane refused before any GitHub request. It
// takes its place in devctl's exit-code table, and [agentcli.Retrying]
// passes it on without another try: another would be refused the same way,
// and a single poll's 429 says when its caller polls again.
type RefusedError struct {
	// Reason is the lane's, HeaderRefused.
	Reason string
	// Status is the HTTP status the lane answered.
	Status int
	// Message is the lane's message.
	Message string
	// RetryAfter is when the lane takes the request again, for a 429.
	RetryAfter time.Duration
	// Method and Path are the request's.
	Method, Path string
}

func (e *RefusedError) Error() string {
	what := map[string]string{
		RefusedSaturated:     "the request would wait in the App installation's lane past its limit",
		RefusedPaused:        "GitHub's rate limit paused the App installation's lane",
		RefusedReserve:       "the App installation's primary budget is down to its reserve, kept for merges, writes and running work",
		RefusedWritesOff:     "writes are off",
		RefusedForbiddenPath: "the path is one the lane never serves",
		RefusedNotInstalled:  "the App is not installed on the account",
		RefusedNoOwner:       "the request names no account",
	}[e.Reason]
	if what == "" {
		what = "refused (" + e.Reason + ")"
	}
	s := fmt.Sprintf("the forge lane refused %s %s: %s", e.Method, e.Path, what)
	if e.Message != "" {
		s += ": " + e.Message
	}
	if e.Status == http.StatusTooManyRequests {
		s += fmt.Sprintf("; call again in %s", e.RetryAfter.Round(time.Second))
	}
	return s
}

// Answered implements [agentcli.Answered].
func (e *RefusedError) Answered() bool { return true }

// ExitCode implements [agentcli.ExitCoder]: a 429 is no verdict yet, as a
// timeout is; writes-off and forbidden-path are refused; not-installed is
// not_applicable; no-owner and any other is a tooling failure.
func (e *RefusedError) ExitCode() int {
	code, _ := e.outcome()
	return code
}

// ExitVerdict implements [agentcli.ExitCoder].
func (e *RefusedError) ExitVerdict() agentcli.Verdict {
	_, verdict := e.outcome()
	return verdict
}

func (e *RefusedError) outcome() (int, agentcli.Verdict) {
	switch {
	case e.Status == http.StatusTooManyRequests:
		return agentcli.ExitTimeout, agentcli.VerdictPending
	case e.Reason == RefusedWritesOff, e.Reason == RefusedForbiddenPath:
		return agentcli.ExitRefused, agentcli.VerdictRefused
	case e.Reason == RefusedNotInstalled:
		return agentcli.ExitNotApplicable, agentcli.VerdictNotApplicable
	}
	return agentcli.ExitUsage, agentcli.VerdictUsage
}

// Points are what requests cost in their lane: a REST GET or HEAD 1 and any
// other method 5, a GraphQL query 1 and a mutation 5. Every request the
// lane sends upstream is charged, a 304 included.
type Points struct {
	REST    int `json:"rest"`
	GraphQL int `json:"graphql"`
}

// Transport sends requests to the lane: Base sends them to the lane's
// address, which the client's base URL already names.
//
// It removes any Authorization and Cookie header (the lane drops them too),
// sets HeaderPriority, HeaderOwner where the path names no account and
// HeaderMaxWait from the request's deadline (at most DefaultMaxWait), counts
// the Points of every request the lane did not refuse, and returns a refusal
// as a [*RefusedError]. A 429 of a call that is no SinglePoll is returned as
// it came instead, for [agentcli.Retrying] to wait out its Retry-After as it
// waits out GitHub's own rate limits. Every other answer, the lane's 502
// upstream included, is returned as it came.
type Transport struct {
	// Base sends the requests; nil is http.DefaultTransport.
	Base http.RoundTripper
	// Owner is the account a request whose path names none is for.
	Owner string
	// Priority is every request's class; empty is PriorityContinuing.
	Priority Priority
	// Prefix is the lane's path prefix, "/" for a lane at its root.
	Prefix string
	// SinglePoll: the requests are one poll of an observation, whose caller
	// polls again itself, so a 429 is a RefusedError at once.
	SinglePoll bool

	mu     sync.Mutex
	points Points
	hits   int
}

// RoundTrip implements http.RoundTripper.
func (t *Transport) RoundTrip(req *http.Request) (*http.Response, error) {
	base := t.Base
	if base == nil {
		base = http.DefaultTransport
	}
	graphQL := t.isGraphQL(req.URL.Path)
	cost, err := t.cost(req, graphQL)
	if err != nil {
		return nil, err
	}
	out := req.Clone(req.Context())
	out.Header.Del("Authorization")
	out.Header.Del("Cookie")
	priority := t.Priority
	if priority == "" {
		priority = PriorityContinuing
	}
	out.Header.Set(HeaderPriority, string(priority))
	if t.Owner != "" && (graphQL || t.account(req.URL.Path) == "") {
		out.Header.Set(HeaderOwner, t.Owner)
	}
	if deadline, ok := req.Context().Deadline(); ok {
		wait := min(time.Until(deadline), DefaultMaxWait)
		out.Header.Set(HeaderMaxWait, strconv.FormatInt(max(wait.Milliseconds(), 1), 10))
	}
	resp, err := base.RoundTrip(out)
	if err != nil {
		return nil, err
	}
	if reason := resp.Header.Get(HeaderRefused); reason != "" && resp.StatusCode != http.StatusBadGateway {
		if resp.StatusCode == http.StatusTooManyRequests && !t.SinglePoll {
			return resp, nil
		}
		return nil, refusal(req, resp, reason)
	}
	t.mu.Lock()
	if graphQL {
		t.points.GraphQL += cost
	} else {
		t.points.REST += cost
	}
	if resp.Header.Get(HeaderCache) == CacheHit {
		t.hits++
	}
	t.mu.Unlock()
	return resp, nil
}

// Points are what the requests sent so far cost.
func (t *Transport) Points() Points {
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.points
}

// CacheHits is how many answers the lane gave from its cache.
func (t *Transport) CacheHits() int {
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.hits
}

func (t *Transport) prefix() string {
	if t.Prefix == "" {
		return "/"
	}
	return t.Prefix
}

func (t *Transport) isGraphQL(path string) bool {
	return strings.TrimPrefix(path, t.prefix()) == "graphql"
}

// account is the account a REST path names: /repos/{owner}/…,
// /orgs/{org}/… or /users/{user}/…; empty for any other path.
func (t *Transport) account(path string) string {
	parts := strings.SplitN(strings.TrimPrefix(path, t.prefix()), "/", 3)
	if len(parts) < 2 || parts[1] == "" {
		return ""
	}
	switch parts[0] {
	case "repos", "orgs", "users":
		return parts[1]
	}
	return ""
}

// cost is what req costs in its lane; a GraphQL body is read for whether it
// holds a mutation, and put back.
func (t *Transport) cost(req *http.Request, graphQL bool) (int, error) {
	if !graphQL {
		if req.Method == http.MethodGet || req.Method == http.MethodHead {
			return 1, nil
		}
		return 5, nil
	}
	if req.Body == nil {
		return 1, nil
	}
	body, err := io.ReadAll(req.Body)
	_ = req.Body.Close()
	if err != nil {
		return 0, err
	}
	req.Body = io.NopCloser(bytes.NewReader(body))
	req.GetBody = func() (io.ReadCloser, error) { return io.NopCloser(bytes.NewReader(body)), nil }
	var document struct {
		Query string `json:"query"`
	}
	if json.Unmarshal(body, &document) == nil && strings.HasPrefix(strings.TrimSpace(document.Query), "mutation") {
		return 5, nil
	}
	return 1, nil
}

// refusal is the lane's refusal of req: its JSON message and, for a 429,
// when to call again.
func refusal(req *http.Request, resp *http.Response, reason string) *RefusedError {
	defer func() { _ = resp.Body.Close() }()
	var body struct {
		Message      string `json:"message"`
		RetryAfterMs int64  `json:"retryAfterMs"`
	}
	raw, _ := io.ReadAll(io.LimitReader(resp.Body, 64<<10))
	_ = json.Unmarshal(raw, &body)
	e := &RefusedError{Reason: reason, Status: resp.StatusCode, Message: body.Message, Method: req.Method, Path: req.URL.Path}
	if resp.StatusCode == http.StatusTooManyRequests {
		e.RetryAfter = retryAfter(resp.Header, body.RetryAfterMs)
	}
	return e
}

// retryAfter is a 429's wait: HeaderRetryAfterMs, the body's retryAfterMs
// or Retry-After's seconds, the first one set; zero without any.
func retryAfter(h http.Header, bodyMs int64) time.Duration {
	if ms, err := strconv.ParseInt(h.Get(HeaderRetryAfterMs), 10, 64); err == nil && ms > 0 {
		return time.Duration(ms) * time.Millisecond
	}
	if bodyMs > 0 {
		return time.Duration(bodyMs) * time.Millisecond
	}
	if seconds, err := strconv.ParseInt(h.Get("Retry-After"), 10, 64); err == nil && seconds > 0 {
		return time.Duration(seconds) * time.Second
	}
	return 0
}

// MinNextPoll is the shortest wait before an observation's next poll that
// the lane answers.
const MinNextPoll = 10 * time.Second

// State is the lane's answer to an observation's report.
type State struct {
	// NextPollMs is when to poll the observation again, in milliseconds:
	// max(10,000, 60,000 × roundPoints / (0.8 × pointsPerMinute), pause
	// left), roundPoints being what one poll of every observation active on
	// the lane costs.
	NextPollMs int64 `json:"nextPollMs"`
	// Installation is the App installation the lane serves.
	Installation int64 `json:"installation"`
	// RoundPoints and Observations are the lane's active observations and
	// what one poll of each costs.
	RoundPoints  int `json:"roundPoints"`
	Observations int `json:"observations"`
	// PausedForMs is how long the lane stays paused.
	PausedForMs int64 `json:"pausedForMs"`
	// Queued is how many requests wait in the lane.
	Queued int `json:"queued"`
}

// Lane is the lane endpoint at URL, an address [ParseAddress] accepted.
type Lane struct {
	URL *url.URL
	// Client sends the reports; nil is a client of http.DefaultTransport
	// with a 10 s timeout.
	Client *http.Client
}

// Observe reports one poll of the observation key on owner's lane, which
// cost points, and returns the lane's state with its NextPollMs.
func (l Lane) Observe(ctx context.Context, owner, key string, points Points) (State, error) {
	query := url.Values{
		"owner":         {owner},
		"observation":   {key},
		"restPoints":    {strconv.Itoa(points.REST)},
		"graphqlPoints": {strconv.Itoa(points.GraphQL)},
	}
	endpoint := l.URL.JoinPath("_forge", "lane")
	endpoint.RawQuery = query.Encode()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint.String(), nil)
	if err != nil {
		return State{}, err
	}
	req.Header.Set("Accept", "application/json")
	client := l.Client
	if client == nil {
		client = &http.Client{Timeout: 10 * time.Second}
	}
	resp, err := client.Do(req)
	if err != nil {
		return State{}, fmt.Errorf("reporting the observation %s to the forge lane: %w", key, err)
	}
	defer func() { _ = resp.Body.Close() }()
	raw, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if err != nil {
		return State{}, fmt.Errorf("reporting the observation %s to the forge lane: %w", key, err)
	}
	if resp.StatusCode != http.StatusOK {
		return State{}, fmt.Errorf("reporting the observation %s to the forge lane: %s: %s", key, resp.Status, strings.TrimSpace(string(raw)))
	}
	var state State
	if err := json.Unmarshal(raw, &state); err != nil {
		return State{}, fmt.Errorf("reporting the observation %s to the forge lane: %w", key, err)
	}
	state.NextPollMs = max(state.NextPollMs, MinNextPoll.Milliseconds())
	return state, nil
}
