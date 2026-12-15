package mcpserver_test

import (
	"context"
	"crypto"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"encoding/base64"
	"encoding/binary"
	"encoding/json"
	"fmt"
	"io"
	"math/big"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/go-cmp/cmp"
	"github.com/mark3labs/mcp-go/client"
	"github.com/mark3labs/mcp-go/client/transport"
	"github.com/mark3labs/mcp-go/mcp"

	"github.com/giantswarm/devctl/v8/pkg/agentcli"
	"github.com/giantswarm/devctl/v8/pkg/mcpserver"
	"github.com/giantswarm/devctl/v8/pkg/prolane"
)

const (
	principal    = "org-a-principal"
	organization = "org-a"
	headSHA      = "abc1234"
)

// oidcIssuer is a Dex: a discovery document and the JWKS of one key,
// generated for the test.
type oidcIssuer struct {
	url string
	key *rsa.PrivateKey
}

func newIssuer(t *testing.T) *oidcIssuer {
	t.Helper()
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	i := &oidcIssuer{key: key}
	mux := http.NewServeMux()
	mux.HandleFunc("/.well-known/openid-configuration", func(w http.ResponseWriter, _ *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]any{
			"issuer":                                i.url,
			"jwks_uri":                              i.url + "/keys",
			"token_endpoint":                        i.url + "/token",
			"id_token_signing_alg_values_supported": []string{"RS256"},
		})
	})
	mux.HandleFunc("/keys", func(w http.ResponseWriter, _ *http.Request) {
		e := big.NewInt(int64(key.E)).Bytes()
		_ = json.NewEncoder(w).Encode(map[string]any{"keys": []any{map[string]string{
			"kty": "RSA", "kid": "k1", "use": "sig", "alg": "RS256",
			"n": base64.RawURLEncoding.EncodeToString(key.N.Bytes()),
			"e": base64.RawURLEncoding.EncodeToString(e),
		}}})
	})
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	i.url = srv.URL
	return i
}

// claims are a good token's: the principal client acting as itself, for
// devctl's audience and its own.
func (i *oidcIssuer) claims() map[string]any {
	now := time.Now()
	return map[string]any{
		"iss": i.url,
		"aud": []string{mcpserver.DefaultCallerAudience, principal},
		"azp": principal,
		"sub": mcpserver.DexClientSubject(principal),
		"iat": now.Unix(),
		"exp": now.Add(time.Hour).Unix(),
	}
}

// sign is an RS256 token of claims, signed with key.
func sign(t *testing.T, key *rsa.PrivateKey, claims map[string]any) string {
	t.Helper()
	part := func(v any) string {
		b, err := json.Marshal(v)
		if err != nil {
			t.Fatal(err)
		}
		return base64.RawURLEncoding.EncodeToString(b)
	}
	input := part(map[string]string{"alg": "RS256", "kid": "k1", "typ": "JWT"}) + "." + part(claims)
	digest := sha256.Sum256([]byte(input))
	signature, err := rsa.SignPKCS1v15(rand.Reader, key, crypto.SHA256, digest[:])
	if err != nil {
		t.Fatal(err)
	}
	return input + "." + base64.RawURLEncoding.EncodeToString(signature)
}

// route is one answer of the fake lane.
type route struct {
	status  int
	headers map[string]string
	body    any
}

// fakeLane is pro's lane in front of a GitHub: it answers routes by
// "METHOD /path", GraphQL by graphql, the observation reports with
// nextPollMs, and records every request.
type fakeLane struct {
	routes  map[string]route
	graphql func(query string, variables map[string]any) route

	mu       sync.Mutex
	requests []*http.Request
}

// set answers key with answer from now on.
func (l *fakeLane) set(key string, answer route) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.routes[key] = answer
}

func (l *fakeLane) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	body, _ := io.ReadAll(r.Body)
	l.mu.Lock()
	l.requests = append(l.requests, r.Clone(context.Background()))
	answer, ok := l.routes[r.Method+" "+r.URL.Path]
	l.mu.Unlock()
	switch {
	case r.URL.Path == "/_lane" && !ok:
		answer, ok = route{body: map[string]any{"nextPollMs": 37000, "installation": 4201, "roundPoints": map[string]int{"rest": 12, "graphql": 1}}}, true
	case r.URL.Path == "/graphql" && l.graphql != nil && !ok:
		var document struct {
			Query     string         `json:"query"`
			Variables map[string]any `json:"variables"`
		}
		_ = json.Unmarshal(body, &document)
		answer, ok = l.graphql(document.Query, document.Variables), true
	}
	if !ok {
		answer = route{status: http.StatusNotFound, body: map[string]string{"message": "Not Found"}}
	}
	for k, v := range answer.headers {
		w.Header().Set(k, v)
	}
	w.Header().Set("Content-Type", "application/json")
	if answer.status != 0 {
		w.WriteHeader(answer.status)
	}
	_ = json.NewEncoder(w).Encode(answer.body)
}

func (l *fakeLane) all() []*http.Request {
	l.mu.Lock()
	defer l.mu.Unlock()
	return slices.Clone(l.requests)
}

// github are the lane's requests other than the observation reports.
func (l *fakeLane) github() []*http.Request {
	var github []*http.Request
	for _, r := range l.all() {
		if r.URL.Path != "/_lane" {
			github = append(github, r)
		}
	}
	return github
}

func (l *fakeLane) reports() []url.Values {
	var reports []url.Values
	for _, r := range l.all() {
		if r.URL.Path == "/_lane" {
			reports = append(reports, r.URL.Query())
		}
	}
	return reports
}

// pendingHead is a pull request whose one check still runs.
func pendingHead() map[string]route {
	updated := time.Now().Add(-time.Hour).UTC().Format(time.RFC3339)
	pr := map[string]any{
		"number": 7, "state": "open", "draft": false, "merged": false, "mergeable_state": "clean",
		"title": "feat: things", "html_url": "https://github.com/giantswarm/devctl/pull/7", "comments": 0,
		"user":       map[string]any{"login": "alice"},
		"updated_at": updated, "created_at": updated,
		"head": map[string]any{"sha": headSHA, "ref": "feature", "repo": map[string]any{"full_name": "giantswarm/devctl"}},
		"base": map[string]any{"ref": "main", "repo": map[string]any{"full_name": "giantswarm/devctl"}},
	}
	return map[string]route{
		"GET /repos/giantswarm/devctl/pulls/7": {body: pr},
		"GET /repos/giantswarm/devctl/commits/" + headSHA + "/check-runs": {body: map[string]any{"total_count": 1, "check_runs": []any{
			map[string]any{"id": 1, "name": "test", "status": "in_progress", "app": map[string]any{"slug": "github-actions"}},
		}}},
		"GET /repos/giantswarm/devctl/commits/" + headSHA + "/status": {body: map[string]any{"state": "pending", "total_count": 0, "statuses": []any{}}},
		"GET /repos/giantswarm/devctl/actions/runs":                   {body: map[string]any{"total_count": 0, "workflow_runs": []any{}}},
	}
}

// appServer serves App mode in front of lane, its callers verified at
// issuer.
func appServer(t *testing.T, i *oidcIssuer, lane *fakeLane, releasePromote bool, options ...func(*mcpserver.Config)) string {
	t.Helper()
	return appServerWithClock(t, i, lane, releasePromote, virtual(), options...)
}

func appServerWithClock(t *testing.T, i *oidcIssuer, lane *fakeLane, releasePromote bool, clock *agentcli.Clock, options ...func(*mcpserver.Config)) string {
	t.Helper()
	laneServer := httptest.NewServer(lane)
	t.Cleanup(laneServer.Close)
	laneURL, err := prolane.ParseAddress(laneServer.URL)
	if err != nil {
		t.Fatal(err)
	}
	app := &mcpserver.AppMode{
		Lane:         laneURL,
		Organization: organization,
		Owner:        organization,
		Callers:      &mcpserver.CallerTokens{Issuer: i.url, Clients: []string{principal}, Organization: organization},
	}
	if err := app.Check(); err != nil {
		t.Fatal(err)
	}
	config := mcpserver.Config{App: app, Clock: clock, ReleasePromote: releasePromote}
	for _, option := range options {
		option(&config)
	}
	srv := httptest.NewServer(mcpserver.New(config).Handler())
	t.Cleanup(srv.Close)
	return srv.URL
}

// connectApp is an initialized client of the App-mode server at url whose
// every request carries token.
func connectApp(t *testing.T, serverURL, token string) *client.Client {
	t.Helper()
	c, err := client.NewStreamableHttpClient(serverURL, transport.WithHTTPHeaders(map[string]string{"Authorization": "Bearer " + token}))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = c.Close() })
	ctx := context.Background()
	if err := c.Start(ctx); err != nil {
		t.Fatal(err)
	}
	if _, err := c.Initialize(ctx, mcp.InitializeRequest{Params: mcp.InitializeParams{
		ProtocolVersion: mcp.LATEST_PROTOCOL_VERSION,
		ClientInfo:      mcp.Implementation{Name: "muster", Version: "0"},
	}}); err != nil {
		t.Fatal(err)
	}
	return c
}

// TestDexClientSubject: the subject Dex gives a client acting as itself,
// its length a varint.
func TestDexClientSubject(t *testing.T) {
	if got := mcpserver.DexClientSubject("org-a-principal"); got != "Cg9vcmctYS1wcmluY2lwYWw" {
		t.Errorf("got %s", got)
	}
	long := strings.Repeat("c", 300)
	raw, err := base64.RawURLEncoding.DecodeString(mcpserver.DexClientSubject(long))
	if err != nil {
		t.Fatal(err)
	}
	n, size := binary.Uvarint(raw[1:])
	if raw[0] != 0x0a || n != 300 || size != 2 || string(raw[1+size:]) != long {
		t.Errorf("a 300-byte client: %x", raw[:4])
	}
}

// TestAppModeRefusesCallers: a token that is not the organization's
// principal acting as itself, for devctl's audience, is answered 401, and
// the lane gets no request.
func TestAppModeRefusesCallers(t *testing.T) {
	i := newIssuer(t)
	other, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	with := func(change func(map[string]any)) map[string]any {
		claims := i.claims()
		change(claims)
		return claims
	}
	tests := map[string]string{
		"no token":                 "",
		"another key":              sign(t, other, i.claims()),
		"a wrong issuer":           sign(t, i.key, with(func(c map[string]any) { c["iss"] = "https://dex.other.example" })),
		"an audience of pro alone": sign(t, i.key, with(func(c map[string]any) { c["aud"] = []string{"pro"} })),
		"an expired token":         sign(t, i.key, with(func(c map[string]any) { c["exp"] = time.Now().Add(-time.Minute).Unix() })),
		"no exp":                   sign(t, i.key, with(func(c map[string]any) { delete(c, "exp") })),
		"a token not valid yet":    sign(t, i.key, with(func(c map[string]any) { c["nbf"] = time.Now().Add(5 * time.Minute).Unix() })),
		"a wrong azp": sign(t, i.key, with(func(c map[string]any) {
			c["azp"], c["sub"] = "someone-else", mcpserver.DexClientSubject("someone-else")
		})),
		"another organization's principal": sign(t, i.key, with(func(c map[string]any) {
			c["azp"], c["sub"] = "org-b-principal", mcpserver.DexClientSubject("org-b-principal")
		})),
		"a person through the principal client": sign(t, i.key, with(func(c map[string]any) { c["sub"] = "CgVhbGljZRIGZ2l0aHVi" })),
		"not a token":                           "not-a-jwt",
		// A server that serves no person takes no person's grant.
		"a person's grant as the bearer": "ghu_person",
	}
	lane := &fakeLane{routes: pendingHead()}
	serverURL := appServer(t, i, lane, false)
	for name, token := range tests {
		t.Run(name, func(t *testing.T) {
			body := `{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"pr_wait","arguments":{"repository":"giantswarm/devctl","number":7,"timeout":"0s"}}}`
			req, err := http.NewRequest(http.MethodPost, serverURL, strings.NewReader(body))
			if err != nil {
				t.Fatal(err)
			}
			req.Header.Set("Content-Type", "application/json")
			req.Header.Set("Accept", "application/json, text/event-stream")
			if token != "" {
				req.Header.Set("Authorization", "Bearer "+token)
			}
			resp, err := http.DefaultClient.Do(req)
			if err != nil {
				t.Fatal(err)
			}
			answer, _ := io.ReadAll(resp.Body)
			_ = resp.Body.Close()
			if resp.StatusCode != http.StatusUnauthorized || !strings.Contains(resp.Header.Get("WWW-Authenticate"), "invalid_token") {
				t.Errorf("status %d, WWW-Authenticate %q, want 401 invalid_token: %s", resp.StatusCode, resp.Header.Get("WWW-Authenticate"), answer)
			}
			if n := len(lane.all()); n != 0 {
				t.Errorf("the lane got %d requests", n)
			}
		})
	}
}

// TestAppModeSkew: a token that expired within the skew still passes.
func TestAppModeSkew(t *testing.T) {
	i := newIssuer(t)
	claims := i.claims()
	claims["exp"] = time.Now().Add(-10 * time.Second).Unix()
	claims["nbf"] = time.Now().Add(10 * time.Second).Unix()
	c := connectApp(t, appServer(t, i, &fakeLane{}, false), sign(t, i.key, claims))
	if _, err := c.ListTools(context.Background(), mcp.ListToolsRequest{}); err != nil {
		t.Fatal(err)
	}
}

// TestAppModeToolAnnotations: App mode lists the reads with readOnlyHint
// true and the writes, refused while writes are off, with false.
func TestAppModeToolAnnotations(t *testing.T) {
	i := newIssuer(t)
	for name, tt := range map[string]struct {
		releasePromote bool
		want           map[string]bool
	}{
		"default": {want: map[string]bool{
			mcpserver.ToolPRGet: true, mcpserver.ToolPRWait: true, mcpserver.ToolCommitWait: true, mcpserver.ToolMainStatus: true, mcpserver.ToolMainHistory: true, mcpserver.ToolReleaseWait: true,
			mcpserver.ToolCIRerun: false, mcpserver.ToolCIRerunStatus: true,
			mcpserver.ToolPROpen: false, mcpserver.ToolPRReady: false, mcpserver.ToolPRClose: false, mcpserver.ToolPRRevert: false, mcpserver.ToolPRMerge: false, mcpserver.ToolReservationReserve: false, mcpserver.ToolReservationExtend: false, mcpserver.ToolReservationRelease: false,
		}},
		"with release_promote": {releasePromote: true, want: map[string]bool{
			mcpserver.ToolPRGet: true, mcpserver.ToolPRWait: true, mcpserver.ToolCommitWait: true, mcpserver.ToolMainStatus: true, mcpserver.ToolMainHistory: true, mcpserver.ToolReleaseWait: true,
			mcpserver.ToolCIRerun: false, mcpserver.ToolCIRerunStatus: true,
			mcpserver.ToolPROpen: false, mcpserver.ToolPRReady: false, mcpserver.ToolPRClose: false, mcpserver.ToolPRRevert: false, mcpserver.ToolPRMerge: false, mcpserver.ToolReservationReserve: false, mcpserver.ToolReservationExtend: false, mcpserver.ToolReservationRelease: false,
			mcpserver.ToolReleasePromote: false,
		}},
	} {
		t.Run(name, func(t *testing.T) {
			c := connectApp(t, appServer(t, i, &fakeLane{}, tt.releasePromote), sign(t, i.key, i.claims()))
			tools, err := c.ListTools(context.Background(), mcp.ListToolsRequest{})
			if err != nil {
				t.Fatal(err)
			}
			readOnly := map[string]bool{}
			for _, tool := range tools.Tools {
				hint := tool.Annotations.ReadOnlyHint
				if hint == nil {
					t.Errorf("%s: no readOnlyHint", tool.Name)
				}
				readOnly[tool.Name] = hint != nil && *hint
				if destructive := tool.Annotations.DestructiveHint; destructive == nil || *destructive {
					t.Errorf("%s: destructiveHint %v", tool.Name, destructive)
				}
			}
			if diff := cmp.Diff(tt.want, readOnly); diff != "" {
				t.Errorf("tools and their readOnlyHint (-want +got):\n%s", diff)
			}
		})
	}
}

// TestAppModeWritesOff: a write is refused before any lane request.
func TestAppModeWritesOff(t *testing.T) {
	i := newIssuer(t)
	lane := &fakeLane{routes: pendingHead()}
	c := connectApp(t, appServer(t, i, lane, false), sign(t, i.key, i.claims()))
	for tool, args := range map[string]map[string]any{
		mcpserver.ToolCIRerun:            {"repository": "org-a/repo-a", "sha": headSHA},
		mcpserver.ToolPROpen:             {"repository": "org-a/repo-a", "branch": "change"},
		mcpserver.ToolPRReady:            {"repository": "org-a/repo-a", "number": 7},
		mcpserver.ToolPRClose:            {"repository": "org-a/repo-a", "number": 7},
		mcpserver.ToolPRRevert:           {"repository": "org-a/repo-a", "commit": "abcdef1", "branch": "revert"},
		mcpserver.ToolPRMerge:            {"repository": "giantswarm/devctl", "number": 7},
		mcpserver.ToolReservationReserve: {"cluster": "graveler", "app": "devctl", "branch": "feature"},
	} {
		result, doc := call(t, c, tool, args, nil)
		assertVerdict(t, doc, agentcli.VerdictRefused, agentcli.ExitRefused)
		if !result.IsError || !strings.HasPrefix(stringOf(doc["reason"]), "Writes are off") {
			t.Errorf("%s: isError %v, reason %v", tool, result.IsError, doc["reason"])
		}
	}
	if n := len(lane.all()); n != 0 {
		t.Errorf("the lane got %d requests", n)
	}
}

// callMeta calls tool and returns the result's document and _meta.
func callMeta(t *testing.T, c *client.Client, tool string, args map[string]any, meta map[string]any) (map[string]any, map[string]any) {
	t.Helper()
	request := mcp.CallToolRequest{}
	request.Params.Name = tool
	request.Params.Arguments = args
	if meta != nil {
		request.Params.Meta = &mcp.Meta{AdditionalFields: meta}
	}
	result, err := c.CallTool(t.Context(), request)
	if err != nil {
		t.Fatalf("calling %s: %v", tool, err)
	}
	doc, ok := result.StructuredContent.(map[string]any)
	if !ok {
		t.Fatalf("%s answered no structured content: %#v", tool, result)
	}
	var got map[string]any
	if result.Meta != nil {
		got = result.Meta.AdditionalFields
	}
	for key := range got {
		if !strings.HasPrefix(key, "io.giantswarm.devctl/") && !strings.HasPrefix(key, "io.modelcontextprotocol/") {
			t.Errorf("%s returned metadata outside devctl's namespace: %q", tool, key)
		}
	}
	return doc, got
}

// TestAppModePRWaitSinglePoll: pr_wait with timeout 0s answers pending
// after one poll through the lane, reports the poll's points, and passes
// the lane's nextPollMs on; no request carries a credential.
func TestAppModePRWaitSinglePoll(t *testing.T) {
	i := newIssuer(t)
	lane := &fakeLane{routes: pendingHead()}
	observation, err := os.ReadFile("testdata/lane-observation.json")
	if err != nil {
		t.Fatal(err)
	}
	lane.set("GET /_lane", route{body: json.RawMessage(observation)})
	c := connectApp(t, appServer(t, i, lane, false), sign(t, i.key, i.claims()))

	doc, meta := callMeta(t, c, mcpserver.ToolPRWait, map[string]any{"repository": "giantswarm/devctl", "number": 7, "timeout": "0s"}, nil)
	assertVerdict(t, doc, agentcli.VerdictPending, agentcli.ExitTimeout)
	if meta["io.giantswarm.devctl/pollAfterMs"] != float64(10000) {
		t.Errorf("_meta %v, want io.giantswarm.devctl/pollAfterMs 10000", meta)
	}
	github := lane.github()
	if len(github) == 0 {
		t.Fatal("the lane got no GitHub request")
	}
	for _, r := range github {
		if r.Header.Get("Authorization") != "" {
			t.Errorf("%s %s carried a credential", r.Method, r.URL.Path)
		}
		if r.Header.Get(prolane.HeaderPriority) != "continuing" {
			t.Errorf("%s %s: priority %q", r.Method, r.URL.Path, r.Header.Get(prolane.HeaderPriority))
		}
	}
	if checkRuns := countPath(github, "/repos/giantswarm/devctl/commits/"+headSHA+"/check-runs"); checkRuns != 1 {
		t.Errorf("the check runs were read %d times, want one poll", checkRuns)
	}
	reports := lane.reports()
	want := url.Values{"owner": {"giantswarm"}, "observation": {"devctl.pr_wait:giantswarm/devctl#7"}, "restPoints": {fmt.Sprint(len(github))}, "graphqlPoints": {"0"}}
	if len(reports) != 1 || !cmp.Equal(reports[0], want) {
		t.Errorf("reports %v, want %v", reports, want)
	}
	cost, _ := meta["io.giantswarm.devctl/githubPoints"].(map[string]any)
	if cost["rest"] != float64(len(github)) {
		t.Errorf("_meta[io.giantswarm.devctl/githubPoints] %v, want rest %d", cost, len(github))
	}
}

func countPath(requests []*http.Request, path string) int {
	n := 0
	for _, r := range requests {
		if r.URL.Path == path {
			n++
		}
	}
	return n
}

// TestAppModeLaneRefusals covers every App-mode read, both observation pacing
// paths, and a blocking wait interrupted by a refusal.
func TestAppModeLaneRefusals(t *testing.T) {
	i := newIssuer(t)
	pr := map[string]any{"repository": "giantswarm/devctl", "number": 7}
	poll := map[string]any{"repository": "giantswarm/devctl", "number": 7, "timeout": "0s"}
	commit := map[string]any{"repository": "giantswarm/devctl", "timeout": "0s"}
	const pull = "GET /repos/giantswarm/devctl/pulls/7"
	const message = "the lane could not serve this read"
	tests := []struct {
		name         string
		tool         string
		args         map[string]any
		path         string
		status       int
		reason       string
		retryAfter   string
		refuseReport bool
		nextPollMs   int64
	}{
		{name: "PR poll", tool: mcpserver.ToolPRWait, args: poll, path: pull, status: 403, reason: "not-installed", nextPollMs: 37000},
		{name: "PR poll and report refused", tool: mcpserver.ToolPRWait, args: poll, path: pull, status: 403, reason: "not-installed", refuseReport: true, nextPollMs: 60000},
		{name: "PR details", tool: mcpserver.ToolPRGet, args: pr, path: pull, status: 403, reason: "forbidden-path", nextPollMs: 37000},
		{name: "commit poll", tool: mcpserver.ToolCommitWait, args: commit, path: "GET /repos/giantswarm/devctl", status: 400, reason: "no-owner", nextPollMs: 37000},
		{name: "main rollups", tool: mcpserver.ToolMainStatus, path: "POST /graphql", status: 503, reason: "misconfigured", nextPollMs: 37000},
		{name: "blocking wait", tool: mcpserver.ToolPRWait, args: pr, path: pull, status: 403, reason: "not-installed", nextPollMs: 37000},
		{name: "saturated", tool: mcpserver.ToolPRWait, args: poll, path: pull, status: 429, reason: "saturated", retryAfter: "25", nextPollMs: 25000},
		{name: "paused", tool: mcpserver.ToolPRWait, args: poll, path: pull, status: 429, reason: "paused", retryAfter: "2", nextPollMs: 10000},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			refusal := route{status: tt.status, headers: map[string]string{prolane.HeaderRefused: tt.reason}, body: map[string]string{"message": message}}
			if tt.retryAfter != "" {
				refusal.headers["Retry-After"] = tt.retryAfter
			}
			lane := &fakeLane{routes: map[string]route{tt.path: refusal}}
			if tt.refuseReport {
				lane.set("GET /_lane", refusal)
			}
			c := connectApp(t, appServer(t, i, lane, false), sign(t, i.key, i.claims()))
			doc, meta := callMeta(t, c, tt.tool, tt.args, nil)
			// A busy lane defers a single poll: pending, polled again later.
			verdict, exit := agentcli.VerdictUnavailable, agentcli.ExitUnavailable
			if tt.status == http.StatusTooManyRequests {
				verdict, exit = agentcli.VerdictPending, agentcli.ExitTimeout
			}
			assertVerdict(t, doc, verdict, exit)
			if reason := stringOf(doc["reason"]); !strings.Contains(reason, tt.reason) || !strings.Contains(reason, message) {
				t.Errorf("reason %q, want lane reason %q and message %q", reason, tt.reason, message)
			}
			if meta["io.giantswarm.devctl/pollAfterMs"] != float64(tt.nextPollMs) {
				t.Errorf("_meta %v, want io.giantswarm.devctl/pollAfterMs %d", meta, tt.nextPollMs)
			}
			if n := len(lane.github()); n != 1 {
				t.Errorf("the lane got %d GitHub requests, want the refused one", n)
			}
		})
	}
}

// A refusal on a secondary read must survive the waiter's ordinary handling
// of missing review details and exhausted REST retries.
func TestAppModeLaneRefusesGraphQLDuringPRWait(t *testing.T) {
	i := newIssuer(t)
	const runs = "GET /repos/giantswarm/devctl/commits/" + headSHA + "/check-runs"
	for _, tc := range []struct {
		name   string
		checks route
	}{
		{name: "review decision on a green head", checks: route{body: map[string]any{"total_count": 1, "check_runs": []any{
			map[string]any{"id": 1, "name": "test", "status": "completed", "conclusion": "success"},
		}}}},
		{name: "GraphQL rollup after unanswered REST reads", checks: route{status: http.StatusBadGateway}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			routes := pendingHead()
			routes["GET /repos/giantswarm/devctl/pulls/7"].body.(map[string]any)["mergeable_state"] = "blocked"
			routes[runs] = tc.checks
			routes["POST /graphql"] = route{status: http.StatusForbidden, headers: map[string]string{prolane.HeaderRefused: "not-installed"}, body: map[string]string{"message": "cannot read reviews or checks"}}
			lane := &fakeLane{routes: routes}
			c := connectApp(t, appServer(t, i, lane, false), sign(t, i.key, i.claims()))
			_, doc := call(t, c, mcpserver.ToolPRWait, map[string]any{"repository": "giantswarm/devctl", "number": 7, "timeout": "30m"}, "wait-1")
			assertVerdict(t, doc, agentcli.VerdictUnavailable, agentcli.ExitUnavailable)
			if !strings.Contains(stringOf(doc["reason"]), "not-installed") {
				t.Errorf("reason %v, want not-installed", doc["reason"])
			}
		})
	}
}

// TestAppModePriority: the call's _meta names the class of every request;
// an unknown class is usage, with no request.
func TestAppModePriority(t *testing.T) {
	i := newIssuer(t)
	lane := &fakeLane{routes: pendingHead()}
	c := connectApp(t, appServer(t, i, lane, false), sign(t, i.key, i.claims()))
	args := map[string]any{"repository": "giantswarm/devctl", "number": 7, "timeout": "0s"}

	doc, _ := callMeta(t, c, mcpserver.ToolPRWait, args, map[string]any{prolane.MetaPriority: "urgent"})
	assertVerdict(t, doc, agentcli.VerdictUsage, agentcli.ExitUsage)
	if n := len(lane.all()); n != 0 {
		t.Fatalf("the lane got %d requests for an unknown class", n)
	}
	_, _ = callMeta(t, c, mcpserver.ToolPRWait, args, map[string]any{prolane.MetaPriority: "starting"})
	for _, r := range lane.github() {
		if r.Header.Get(prolane.HeaderPriority) != "starting" {
			t.Errorf("%s %s: priority %q, want starting", r.Method, r.URL.Path, r.Header.Get(prolane.HeaderPriority))
		}
	}
}

// TestAppModePRGet: pr_get answers the pull request of a branch, its
// reviews and the winning claim marker an App wrote.
func TestAppModePRGet(t *testing.T) {
	i := newIssuer(t)
	routes := pendingHead()
	pr := routes["GET /repos/giantswarm/devctl/pulls/7"].body.(map[string]any)
	pr["comments"] = 3
	marker := func(org string) string {
		return fmt.Sprintf("Claimed.\n<!-- pro-claim {\"installation\":4201,\"organization\":%q,\"runner\":\"r9\",\"host\":\"h9\",\"key\":\"k\"} -->", org)
	}
	created := "2026-11-28T10:00:00Z"
	routes["GET /repos/giantswarm/devctl/pulls"] = route{body: []any{pr}}
	routes["GET /repos/giantswarm/devctl/pulls/7/reviews"] = route{body: []any{
		map[string]any{"id": 1, "state": "APPROVED", "user": map[string]any{"login": "carol"}},
		map[string]any{"id": 2, "state": "CHANGES_REQUESTED", "user": map[string]any{"login": "dave"}},
		map[string]any{"id": 3, "state": "COMMENTED", "user": map[string]any{"login": "carol"}},
	}}
	routes["GET /repos/giantswarm/devctl/issues/7/comments"] = route{body: []any{
		map[string]any{"id": 1001, "body": marker("org-b"), "created_at": created, "user": map[string]any{"login": "mallory", "type": "User"}},
		map[string]any{"id": 1003, "body": marker("org-b"), "created_at": created, "user": map[string]any{"login": "org-b-app[bot]", "type": "Bot"}},
		map[string]any{"id": 1002, "body": marker(organization), "created_at": created, "html_url": "https://github.com/giantswarm/devctl/pull/7#issuecomment-1002", "user": map[string]any{"login": "org-a-app[bot]", "type": "Bot"}},
	}}
	lane := &fakeLane{routes: routes, graphql: func(string, map[string]any) route {
		return route{body: map[string]any{"data": map[string]any{"repository": map[string]any{"pullRequest": map[string]any{"reviewDecision": "CHANGES_REQUESTED"}}}}}
	}}
	c := connectApp(t, appServer(t, i, lane, false), sign(t, i.key, i.claims()))

	doc, meta := callMeta(t, c, mcpserver.ToolPRGet, map[string]any{"repository": "giantswarm/devctl", "branch": "feature"}, nil)
	assertVerdict(t, doc, agentcli.VerdictListed, agentcli.ExitOK)
	for key, want := range map[string]any{
		"number": float64(7), "state": "open", "headSha": headSHA, "headRef": "feature", "baseRef": "main", "draft": false,
		"reviewDecision": "CHANGES_REQUESTED", "approvedBy": []any{"carol"}, "changesRequested": []any{"dave"},
	} {
		if !cmp.Equal(doc[key], want) {
			t.Errorf("%s = %v, want %v", key, doc[key], want)
		}
	}
	claim, _ := doc["claim"].(map[string]any)
	if claim["commentId"] != float64(1002) || claim["ours"] != true || claim["claims"] != float64(2) || claim["by"] != "org-a-app[bot]" || claim["runner"] != "r9" {
		t.Errorf("claim %v, want the org-a App's marker 1002 of 2, ours", claim)
	}
	if meta["io.giantswarm.devctl/pollAfterMs"] != float64(37000) {
		t.Errorf("_meta %v", meta)
	}
	for _, r := range lane.github() {
		if r.URL.Path == "/graphql" && r.Header.Get(prolane.HeaderOwner) != "giantswarm" {
			t.Errorf("the GraphQL request names owner %q", r.Header.Get(prolane.HeaderOwner))
		}
		if r.URL.Path == "/repos/giantswarm/devctl/pulls" && r.URL.Query().Get("head") != "giantswarm:feature" {
			t.Errorf("the branch's pull requests were listed with %s", r.URL.RawQuery)
		}
	}
	if got := lane.reports(); len(got) != 1 || got[0].Get("observation") != "devctl.pr_get:giantswarm/devctl:feature" || got[0].Get("graphqlPoints") != "1" {
		t.Errorf("reports %v", got)
	}

	lane.set("GET /repos/giantswarm/devctl/pulls", route{body: []any{}})
	doc, _ = callMeta(t, c, mcpserver.ToolPRGet, map[string]any{"repository": "giantswarm/devctl", "branch": "nothing"}, nil)
	assertVerdict(t, doc, agentcli.VerdictNotApplicable, agentcli.ExitNotApplicable)
}

// TestAppModeCommitWait: commit_wait with timeout 0s judges the head of the
// default branch in one poll.
func TestAppModeCommitWait(t *testing.T) {
	i := newIssuer(t)
	committed := time.Now().Add(-time.Hour).UTC().Format(time.RFC3339)
	for name, tt := range map[string]struct {
		status  string
		verdict agentcli.Verdict
		exit    int
	}{
		"green":   {status: "completed", verdict: agentcli.VerdictGreen, exit: agentcli.ExitOK},
		"pending": {status: "in_progress", verdict: agentcli.VerdictPending, exit: agentcli.ExitTimeout},
	} {
		t.Run(name, func(t *testing.T) {
			run := map[string]any{"id": 1, "name": "test", "status": tt.status, "app": map[string]any{"slug": "github-actions"}}
			if tt.status == "completed" {
				run["conclusion"] = "success"
			}
			lane := &fakeLane{routes: map[string]route{
				"GET /repos/giantswarm/devctl": {body: map[string]any{"full_name": "giantswarm/devctl", "default_branch": "main"}},
				"GET /repos/giantswarm/devctl/branches/main": {body: map[string]any{"name": "main", "commit": map[string]any{
					"sha": headSHA, "commit": map[string]any{"committer": map[string]any{"date": committed}},
				}}},
				"GET /repos/giantswarm/devctl/commits/" + headSHA + "/check-runs": {body: map[string]any{"total_count": 1, "check_runs": []any{run}}},
				"GET /repos/giantswarm/devctl/commits/" + headSHA + "/status":     {body: map[string]any{"state": "success", "total_count": 0, "statuses": []any{}}},
				"GET /repos/giantswarm/devctl/actions/runs":                       {body: map[string]any{"total_count": 0, "workflow_runs": []any{}}},
			}}
			c := connectApp(t, appServer(t, i, lane, false), sign(t, i.key, i.claims()))
			doc, meta := callMeta(t, c, mcpserver.ToolCommitWait, map[string]any{"repository": "giantswarm/devctl", "timeout": "0s"}, nil)
			assertVerdict(t, doc, tt.verdict, tt.exit)
			if doc["command"] != "commit wait" || doc["ref"] != "main" || doc["headSha"] != headSHA {
				t.Errorf("document %v", doc)
			}
			if _, ok := doc["number"]; ok {
				t.Errorf("a commit's document carries a number: %v", doc["number"])
			}
			if meta["io.giantswarm.devctl/pollAfterMs"] != float64(37000) {
				t.Errorf("_meta %v", meta)
			}
			if got := lane.reports(); len(got) != 1 || got[0].Get("observation") != "devctl.commit_wait:giantswarm/devctl" {
				t.Errorf("reports %v", got)
			}
		})
	}
}

// TestAppModeMainStatus: main_status answers each repository's verdict of
// its default branch's head.
func TestAppModeMainStatus(t *testing.T) {
	i := newIssuer(t)
	repo := func(name, state string) map[string]any {
		var rollup any
		if state != "" {
			rollup = map[string]any{"state": state}
		}
		return map[string]any{"nameWithOwner": "org-a/" + name, "defaultBranchRef": map[string]any{
			"name": "main", "target": map[string]any{"oid": name + "-sha", "committedDate": "2026-11-28T10:00:00Z", "statusCheckRollup": rollup},
		}}
	}
	archived := repo("old", "FAILURE")
	archived["isArchived"] = true
	lane := &fakeLane{graphql: func(query string, _ map[string]any) route {
		if !strings.Contains(query, "repositoryOwner") {
			return route{status: 400, body: map[string]any{"message": "unexpected query"}}
		}
		return route{body: map[string]any{"data": map[string]any{"repositoryOwner": map[string]any{"repositories": map[string]any{
			"pageInfo": map[string]any{"hasNextPage": false},
			"nodes": []any{
				repo("devctl", "SUCCESS"), repo("roadmap", "FAILURE"), repo("pro", "PENDING"), repo("quiet", ""), archived,
				map[string]any{"nameWithOwner": "org-a/empty", "defaultBranchRef": nil},
			},
		}}}}}
	}}
	c := connectApp(t, appServer(t, i, lane, false), sign(t, i.key, i.claims()))
	doc, meta := callMeta(t, c, mcpserver.ToolMainStatus, map[string]any{}, nil)
	assertVerdict(t, doc, agentcli.VerdictListed, agentcli.ExitOK)
	verdicts := map[string]any{}
	for _, r := range doc["repositories"].([]any) {
		entry := r.(map[string]any)
		verdicts[stringOf(entry["repository"])] = entry["verdict"]
	}
	want := map[string]any{"org-a/devctl": "green", "org-a/roadmap": "red", "org-a/pro": "pending", "org-a/quiet": "no_checks"}
	if diff := cmp.Diff(want, verdicts); diff != "" {
		t.Errorf("verdicts (-want +got):\n%s", diff)
	}
	if doc["owner"] != "org-a" || !cmp.Equal(doc["counts"], map[string]any{"green": float64(1), "red": float64(1), "pending": float64(1), "no_checks": float64(1)}) {
		t.Errorf("owner %v, counts %v", doc["owner"], doc["counts"])
	}
	github := lane.github()
	if len(github) != 1 || github[0].URL.Path != "/graphql" || github[0].Header.Get(prolane.HeaderOwner) != "org-a" {
		t.Errorf("GitHub requests %v", github)
	}
	if got := lane.reports(); len(got) != 1 || got[0].Get("graphqlPoints") != "1" || got[0].Get("observation") != "devctl.main_status:org-a" {
		t.Errorf("reports %v", got)
	}
	if meta["io.giantswarm.devctl/pollAfterMs"] != float64(37000) {
		t.Errorf("_meta %v", meta)
	}
}

// A 502 on a later page retries only that cursor. If the page stays
// unavailable, the caller gets the lane's poll interval and no partial list.
func TestAppModeMainStatusPageRetries(t *testing.T) {
	i := newIssuer(t)
	for _, tc := range []struct {
		name        string
		persistent  bool
		wantCursors []string
		verdict     agentcli.Verdict
		exit        int
	}{
		{"recovers", false, []string{"", "page2", "page2"}, agentcli.VerdictListed, agentcli.ExitOK},
		{"stays unavailable", true, []string{"", "page2", "page2", "page2"}, agentcli.VerdictUnavailable, agentcli.ExitUnavailable},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var mu sync.Mutex
			var cursors []string
			var attempts []time.Time
			lane := &fakeLane{graphql: func(query string, variables map[string]any) route {
				mu.Lock()
				defer mu.Unlock()
				if !strings.Contains(query, "first: $first") || variables["first"] != float64(25) {
					t.Errorf("unexpected page size: query %q, variables %v", query, variables)
				}
				cursor, _ := variables["after"].(string)
				cursors = append(cursors, cursor)
				attempts = append(attempts, time.Now())
				if cursor == "page2" && (tc.persistent || len(cursors) == 2) {
					return route{status: http.StatusBadGateway, body: map[string]string{"message": "upstream timed out"}}
				}
				name := "org-a/first"
				if cursor != "" {
					name = "org-a/second"
				}
				return route{body: map[string]any{"data": map[string]any{"repositoryOwner": map[string]any{"repositories": map[string]any{
					"pageInfo": map[string]any{"hasNextPage": cursor == "", "endCursor": "page2"},
					"nodes":    []any{map[string]any{"nameWithOwner": name, "defaultBranchRef": map[string]string{"name": "main"}}},
				}}}}}
			}}
			c := connectApp(t, appServer(t, i, lane, false), sign(t, i.key, i.claims()))
			doc, meta := callMeta(t, c, mcpserver.ToolMainStatus, map[string]any{"owner": "org-a"}, nil)
			assertVerdict(t, doc, tc.verdict, tc.exit)
			mu.Lock()
			defer mu.Unlock()
			if diff := cmp.Diff(tc.wantCursors, cursors); diff != "" {
				t.Fatalf("page requests (-want +got):\n%s", diff)
			}
			for retry := 2; retry < len(attempts); retry++ {
				want := time.Duration(retry-1) * time.Second
				if delay := attempts[retry].Sub(attempts[retry-1]); delay < want {
					t.Errorf("retry %d after %s, want at least %s", retry-1, delay, want)
				}
			}
			if got := lane.reports(); len(got) != 1 || got[0].Get("graphqlPoints") != fmt.Sprint(len(tc.wantCursors)) || meta["io.giantswarm.devctl/pollAfterMs"] != float64(37000) {
				t.Errorf("observation reports %v, _meta %v", got, meta)
			}
			var names []string
			for _, row := range doc["repositories"].([]any) {
				names = append(names, stringOf(row.(map[string]any)["repository"]))
			}
			if tc.exit == agentcli.ExitOK {
				if diff := cmp.Diff([]string{"org-a/first", "org-a/second"}, names); diff != "" {
					t.Errorf("repositories (-want +got):\n%s", diff)
				}
			} else if len(names) != 0 || !strings.Contains(stringOf(doc["reason"]), "502") {
				t.Errorf("persistent 502: repositories %v, reason %v", names, doc["reason"])
			}
		})
	}
}

// TestAppModeCheck: App mode refuses to start without the principal
// clients, the issuer or the organization.
func TestAppModeCheck(t *testing.T) {
	lane, err := prolane.ParseAddress("127.0.0.1:8081")
	if err != nil {
		t.Fatal(err)
	}
	for name, callers := range map[string]*mcpserver.CallerTokens{
		"no clients":      {Issuer: "https://dex.example", Organization: organization},
		"no issuer":       {Clients: []string{principal}, Organization: organization},
		"another org":     {Issuer: "https://dex.example", Clients: []string{principal}, Organization: "org-b"},
		"an empty client": {Issuer: "https://dex.example", Clients: []string{""}, Organization: organization},
	} {
		app := &mcpserver.AppMode{Lane: lane, Organization: organization, Callers: callers}
		if err := app.Check(); err == nil {
			t.Errorf("%s: App mode was accepted", name)
		}
	}
}
