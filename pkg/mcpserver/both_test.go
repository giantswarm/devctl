package mcpserver_test

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/mark3labs/mcp-go/client"
	"github.com/mark3labs/mcp-go/client/transport"
	"github.com/mark3labs/mcp-go/mcp"

	"github.com/giantswarm/devctl/v8/pkg/agentcli"
	"github.com/giantswarm/devctl/v8/pkg/mcpserver"
	"github.com/giantswarm/devctl/v8/pkg/prmerge/prmergetest"
	"github.com/giantswarm/devctl/v8/pkg/releasewait/releasewaittest"
)

// TestGrantAsBearer: a person's grant, their user access token of the App,
// may come as the Authorization bearer itself instead of in
// X-Muster-Grant-<app>: it acts as the person exactly as the header does.
func TestGrantAsBearer(t *testing.T) {
	s := &sources{pr: greenHead()}
	i := &installed{owners: []string{"giantswarm"}, apps: []string{app}}
	u := &users{caller: alice}
	c, err := connectAs(t, mcpserver.Config{
		Credentials: mcpserver.MusterGrant{App: app, Users: u, Installations: i},
		Sources:     s,
		Clock:       virtual(),
	}, map[string]string{"Authorization": "Bearer ghu_person"})
	if err != nil {
		t.Fatal(err)
	}
	_, doc := call(t, c, mcpserver.ToolPRWait, prWaitArgs("giantswarm/devctl"), "w")
	assertVerdict(t, doc, agentcli.VerdictGreen, agentcli.ExitOK)
	if !slices.Equal(s.tokens, []string{"ghu_person"}) || !slices.Equal(u.tokens, []string{"ghu_person"}) || !slices.Equal(i.tokens, []string{"ghu_person"}) {
		t.Errorf("clients built with %v, caller read with %v, installations read with %v, want the person's token", s.tokens, u.tokens, i.tokens)
	}

	// Another of GitHub's tokens is no grant.
	c, err = connectAs(t, mcpserver.Config{Credentials: mcpserver.MusterGrant{App: app, Users: u}, Sources: s, Clock: virtual()},
		map[string]string{"Authorization": "Bearer ghp_personal"})
	if err != nil {
		t.Fatal(err)
	}
	_, doc = call(t, c, mcpserver.ToolPRWait, prWaitArgs("giantswarm/devctl"), "w")
	assertVerdict(t, doc, agentcli.VerdictAuthRequired, agentcli.ExitAuthRequired)
	if doc["status"] != mcpserver.StatusGrantRequired {
		t.Errorf("status %v, want %s", doc["status"], mcpserver.StatusGrantRequired)
	}
}

// TestGrantAsBearerOfTheAppOnly: a grant sent as the bearer is confirmed as
// a user access token of the App (--github-app, its slug) on every call:
// GET /user/installations must list some installations, each of the App,
// case aside. A token of another App is auth_required naming the App, not
// grant_required, before any client is built or the caller read. The grant
// in X-Muster-Grant-<app> is muster's of that App and is not confirmed.
func TestGrantAsBearerOfTheAppOnly(t *testing.T) {
	const slug = "octo-agents"
	for name, tt := range map[string]struct {
		apps    []string
		headers map[string]string
		ok      bool
	}{
		"the App":              {apps: []string{slug}, ok: true},
		"the App, in capitals": {apps: []string{"Octo-Agents", "OCTO-AGENTS"}, ok: true},
		"another App":          {apps: []string{"other-app"}},
		"the App and another":  {apps: []string{slug, "other-app"}},
		"no installation":      {apps: nil},
		"another App's token in the header": {
			apps: []string{"other-app"}, ok: true,
			headers: map[string]string{mcpserver.GrantHeaderPrefix + app: "ghu_person"},
		},
	} {
		t.Run(name, func(t *testing.T) {
			s, u := &sources{pr: greenHead()}, &users{caller: alice}
			headers := tt.headers
			if headers == nil {
				headers = map[string]string{"Authorization": "Bearer ghu_person"}
			}
			c, err := connectAs(t, mcpserver.Config{
				Credentials: mcpserver.MusterGrant{App: app, GitHubApp: slug, Users: u, Installations: &installed{owners: []string{"giantswarm"}, apps: tt.apps}},
				Sources:     s,
				Clock:       virtual(),
			}, headers)
			if err != nil {
				t.Fatal(err)
			}
			_, doc := call(t, c, mcpserver.ToolPRWait, prWaitArgs("giantswarm/devctl"), "w")
			if tt.ok {
				assertVerdict(t, doc, agentcli.VerdictGreen, agentcli.ExitOK)
				return
			}
			// A call that names no repository is confirmed too.
			_, status := call(t, c, mcpserver.ToolPRMergeStatus, map[string]any{}, nil)
			for _, doc := range []map[string]any{doc, status} {
				assertVerdict(t, doc, agentcli.VerdictAuthRequired, agentcli.ExitAuthRequired)
				if doc["status"] == mcpserver.StatusGrantRequired {
					t.Error("a token of another App asks for a grant the person has")
				}
				if reason := stringOf(doc["reason"]); !strings.Contains(reason, slug) {
					t.Errorf("reason %q does not name the App %s", reason, slug)
				}
			}
			if len(s.tokens) != 0 || len(u.tokens) != 0 {
				t.Errorf("clients built with %v, caller read with %v, want neither", s.tokens, u.tokens)
			}
		})
	}
}

// TestGitHubTokenReachesNoDex: a person's rollout_wait exchanges their
// forwarded Dex token only: a grant that came as the bearer leaves the call
// without one (auth_required, naming why), and no GitHub token is ever sent
// to an installation's Dex.
func TestGitHubTokenReachesNoDex(t *testing.T) {
	release, err := releasewaittest.GeneratedRelease("giantswarm", "devctl", &releasewaittest.Registry{}, "success")
	if err != nil {
		t.Fatal(err)
	}
	for name, tt := range map[string]struct {
		headers map[string]string
		reason  string
	}{
		"the grant as the bearer": {headers: map[string]string{"Authorization": "Bearer ghu_person"}, reason: "carried your grant as its bearer and no Dex token"},
		"another GitHub token next to the grant": {
			headers: map[string]string{"Authorization": "Bearer ghp_personal", mcpserver.GrantHeaderPrefix + app: "ghu_person"},
			reason:  "none came with this call",
		},
	} {
		t.Run(name, func(t *testing.T) {
			d, a := &dex{}, &apiServer{}
			c, err := connectAs(t, mcpserver.Config{
				Credentials: mcpserver.MusterGrant{App: app, Users: &users{caller: alice}, Installations: &installed{owners: []string{"giantswarm"}, apps: []string{app}}},
				Sources:     &sources{release: release},
				Clusters:    graveler(t, d, a),
				Clock:       virtual(),
			}, tt.headers)
			if err != nil {
				t.Fatal(err)
			}
			_, doc := call(t, c, mcpserver.ToolRolloutWait, map[string]any{"installation": "graveler", "repository": "giantswarm/devctl", "version": "v1.2.3"}, "rollout-1")
			assertVerdict(t, doc, agentcli.VerdictAuthRequired, agentcli.ExitAuthRequired)
			if reason := stringOf(doc["reason"]); !strings.Contains(reason, tt.reason) {
				t.Errorf("reason %q does not say %q", reason, tt.reason)
			}
			if doc["status"] == mcpserver.StatusGrantRequired {
				t.Error("a missing Dex token asks for the App's grant")
			}
			if d.exchanges != 0 || len(a.callers) != 0 {
				t.Errorf("%d exchanges, the cluster saw %v; want none", d.exchanges, a.callers)
			}
		})
	}
}

// both serves the organization's principal, verified at i, through lane,
// and persons with their grant of app, their clients s; options change the
// configuration further.
func both(t *testing.T, i *oidcIssuer, lane *fakeLane, s *sources, options ...func(*mcpserver.Config)) string {
	t.Helper()
	persons := func(c *mcpserver.Config) {
		c.Credentials = mcpserver.MusterGrant{App: app, Users: &users{caller: alice}, Installations: &installed{owners: []string{"giantswarm", organization}, apps: []string{app}}}
		c.Sources = s
	}
	return appServer(t, i, lane, false, append([]func(*mcpserver.Config){persons}, options...)...)
}

// connectWith is an initialized client of the server at serverURL whose
// every request carries headers.
func connectWith(t *testing.T, serverURL string, headers map[string]string) *client.Client {
	t.Helper()
	c, err := client.NewStreamableHttpClient(serverURL, transport.WithHTTPHeaders(headers))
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

// toolsOf are the tools c lists, by name, with their descriptions.
func toolsOf(t *testing.T, c *client.Client) map[string]mcp.Tool {
	t.Helper()
	list, err := c.ListTools(context.Background(), mcp.ListToolsRequest{})
	if err != nil {
		t.Fatal(err)
	}
	tools := map[string]mcp.Tool{}
	for _, tool := range list.Tools {
		tools[tool.Name] = tool
	}
	return tools
}

// personsDexToken is a person's token of the hub's Dex as muster forwards
// it: issued to muster's client, its subject the person's.
func personsDexToken(t *testing.T, i *oidcIssuer, azp string) string {
	t.Helper()
	claims := i.claims()
	claims["aud"], claims["azp"], claims["sub"] = []string{"muster"}, azp, "CgVhbGljZRIGZ2l0aHVi"
	return sign(t, i.key, claims)
}

// TestBothCallers: a server of both callers serves each request by the
// credential it proves. The principal's token reaches the lane and nothing
// else; a person's grant, as the bearer or in X-Muster-Grant-<app> next to
// their forwarded Dex token, reaches GitHub as the person and never the
// lane; a person's Dex token, even one that names the principal client,
// never makes them the principal.
func TestBothCallers(t *testing.T) {
	i := newIssuer(t)
	lane := &fakeLane{routes: pendingHead()}
	s := &sources{pr: greenHead()}
	var logs syncBuffer
	serverURL := both(t, i, lane, s, func(c *mcpserver.Config) { c.Logger = slog.New(slog.NewJSONHandler(&logs, nil)) })
	principalToken := sign(t, i.key, i.claims())
	pendingArgs := map[string]any{"repository": "giantswarm/devctl", "number": 7, "timeout": "0s"}

	t.Run("the principal", func(t *testing.T) {
		c := connectApp(t, serverURL, principalToken)
		tools := toolsOf(t, c)
		if _, ok := tools[mcpserver.ToolMainStatus]; !ok {
			t.Error("the principal is not served main_status")
		}
		if _, ok := tools[mcpserver.ToolPRMergeStatus]; ok {
			t.Error("the principal is served a person's pr_merge_status")
		}
		before := len(s.tokens)
		doc, meta := callMeta(t, c, mcpserver.ToolPRWait, pendingArgs, nil)
		assertVerdict(t, doc, agentcli.VerdictPending, agentcli.ExitTimeout)
		if meta["io.giantswarm.devctl/pollAfterMs"] == nil {
			t.Errorf("_meta %v names no poll interval", meta)
		}
		if len(lane.github()) == 0 {
			t.Error("the principal's pr_wait made no lane request")
		}
		for _, r := range lane.all() {
			if r.Header.Get("Authorization") != "" {
				t.Errorf("%s %s carried a credential to the lane", r.Method, r.URL.Path)
			}
		}
		if len(s.tokens) != before {
			t.Errorf("a person's clients were built for the principal: %v", s.tokens[before:])
		}
		_, doc = call(t, c, mcpserver.ToolPRMerge, map[string]any{"repository": "giantswarm/devctl", "number": 7}, nil)
		assertVerdict(t, doc, agentcli.VerdictRefused, agentcli.ExitRefused)
		if !strings.HasPrefix(stringOf(doc["reason"]), "Writes are off") {
			t.Errorf("reason %v", doc["reason"])
		}
	})

	for name, headers := range map[string]map[string]string{
		"a person's grant as the bearer":                      {"Authorization": "Bearer ghu_person"},
		"a person's grant next to their Dex token":            {"Authorization": "Bearer " + personsDexToken(t, i, "muster"), mcpserver.GrantHeaderPrefix + app: "ghu_person"},
		"a person's grant next to a principal client's token": {"Authorization": "Bearer " + principalToken, mcpserver.GrantHeaderPrefix + app: "ghu_person"},
	} {
		t.Run(name, func(t *testing.T) {
			c := connectWith(t, serverURL, headers)
			tools := toolsOf(t, c)
			if _, ok := tools[mcpserver.ToolPRMergeStatus]; !ok {
				t.Error("a person is not served pr_merge_status")
			}
			if _, ok := tools[mcpserver.ToolMainStatus]; ok {
				t.Error("a person is served the principal's main_status")
			}
			before, laneBefore := len(s.tokens), len(lane.all())
			_, doc := call(t, c, mcpserver.ToolPRWait, prWaitArgs("giantswarm/devctl"), "w")
			assertVerdict(t, doc, agentcli.VerdictGreen, agentcli.ExitOK)
			if got := s.tokens[before:]; !slices.Equal(got, []string{"ghu_person"}) {
				t.Errorf("clients built with %v, want the person's grant", got)
			}
			if n := len(lane.all()) - laneBefore; n != 0 {
				t.Errorf("a person's call made %d lane requests", n)
			}
		})
	}

	for name, headers := range map[string]map[string]string{
		"no credential":                  nil,
		"a person's Dex token, no grant": {"Authorization": "Bearer " + personsDexToken(t, i, "muster")},
		"a token of no principal or Dex": {"Authorization": "Bearer not-a-jwt"},
	} {
		t.Run(name, func(t *testing.T) {
			c := connectWith(t, serverURL, headers)
			if len(toolsOf(t, c)) == 0 {
				t.Error("no tools listed before the grant")
			}
			laneBefore := len(lane.all())
			_, doc := call(t, c, mcpserver.ToolPRWait, prWaitArgs("giantswarm/devctl"), "w")
			assertVerdict(t, doc, agentcli.VerdictAuthRequired, agentcli.ExitAuthRequired)
			if doc["status"] != mcpserver.StatusGrantRequired {
				t.Errorf("status %v, want %s", doc["status"], mcpserver.StatusGrantRequired)
			}
			if n := len(lane.all()) - laneBefore; n != 0 {
				t.Errorf("%d lane requests", n)
			}
		})
	}

	t.Run("the log names each caller", func(t *testing.T) {
		logins := map[string]bool{}
		for _, line := range strings.Split(strings.TrimSpace(logs.String()), "\n") {
			var entry map[string]any
			if json.Unmarshal([]byte(line), &entry) == nil && entry["msg"] == "tool call" {
				logins[stringOf(entry["login"])] = true
			}
		}
		for _, want := range []string{"client:" + principal, alice.Login, mcpserver.Anonymous} {
			if !logins[want] {
				t.Errorf("no tool call logged as %s: %v", want, logins)
			}
		}
	})
}

// TestBothRefusePrincipalTokens: on a server of both callers, a token that
// names a principal client and does not verify is answered 401 before any
// lane request, as on the principal's server alone.
func TestBothRefusePrincipalTokens(t *testing.T) {
	i := newIssuer(t)
	lane := &fakeLane{routes: pendingHead()}
	s := &sources{pr: greenHead()}
	serverURL := both(t, i, lane, s)
	expired := i.claims()
	expired["exp"] = time.Now().Add(-time.Minute).Unix()
	person := i.claims()
	person["sub"] = "CgVhbGljZRIGZ2l0aHVi"
	for name, token := range map[string]string{
		"an expired token":                      sign(t, i.key, expired),
		"a person through the principal client": sign(t, i.key, person),
	} {
		t.Run(name, func(t *testing.T) {
			body := `{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"pr_wait","arguments":{"repository":"giantswarm/devctl","number":7,"timeout":"0s"}}}`
			req, err := http.NewRequest(http.MethodPost, serverURL, strings.NewReader(body))
			if err != nil {
				t.Fatal(err)
			}
			req.Header.Set("Content-Type", "application/json")
			req.Header.Set("Accept", "application/json, text/event-stream")
			req.Header.Set("Authorization", "Bearer "+token)
			resp, err := http.DefaultClient.Do(req)
			if err != nil {
				t.Fatal(err)
			}
			answer, _ := io.ReadAll(resp.Body)
			_ = resp.Body.Close()
			if resp.StatusCode != http.StatusUnauthorized || !strings.Contains(resp.Header.Get("WWW-Authenticate"), "invalid_token") {
				t.Errorf("status %d, WWW-Authenticate %q, want 401 invalid_token: %s", resp.StatusCode, resp.Header.Get("WWW-Authenticate"), answer)
			}
		})
	}
	if n := len(lane.all()); n != 0 {
		t.Errorf("the lane got %d requests", n)
	}
	if len(s.tokens) != 0 {
		t.Errorf("a person's clients were built: %v", s.tokens)
	}
}

// TestBothWrites: the principal's writes are off, a person's go with their
// grant.
func TestBothWrites(t *testing.T) {
	i := newIssuer(t)
	lane := &fakeLane{routes: pendingHead()}
	release, err := releasewaittest.GeneratedRelease("giantswarm", "devctl", &releasewaittest.Registry{}, "success")
	if err != nil {
		t.Fatal(err)
	}
	gh := greenPR()
	s := &sources{merge: gh, policy: prmergetest.Policy(false), release: release}
	serverURL := both(t, i, lane, s)
	args := map[string]any{"repository": "giantswarm/devctl", "number": 42}

	_, doc := call(t, connectApp(t, serverURL, sign(t, i.key, i.claims())), mcpserver.ToolPRMerge, args, "merge-1")
	assertVerdict(t, doc, agentcli.VerdictRefused, agentcli.ExitRefused)
	if n := len(gh.Merges()); n != 0 {
		t.Fatalf("the principal merged %d times", n)
	}

	_, doc = call(t, connectWith(t, serverURL, map[string]string{"Authorization": "Bearer ghu_person"}), mcpserver.ToolPRMerge, args, "merge-1")
	assertVerdict(t, doc, agentcli.VerdictGreen, agentcli.ExitOK)
	if n := len(gh.Merges()); n != 1 {
		t.Errorf("%d merges, want the person's one", n)
	}
	if slices.ContainsFunc(s.tokens, func(token string) bool { return token != "ghu_person" }) {
		t.Errorf("clients built with %v, want the person's grant alone", s.tokens)
	}
	if n := len(lane.all()); n != 0 {
		t.Errorf("the lane got %d requests", n)
	}
}

// TestBothRolloutWait: the principal's rollout_wait reads the local
// installation; a person's reads the installations file as the person.
func TestBothRolloutWait(t *testing.T) {
	i := newIssuer(t)
	lane := &fakeLane{routes: pendingHead()}
	release, err := releasewaittest.GeneratedRelease("giantswarm", "devctl", &releasewaittest.Registry{}, "success")
	if err != nil {
		t.Fatal(err)
	}
	d, a := &dex{}, &apiServer{}
	serverURL := both(t, i, lane, &sources{release: release}, func(c *mcpserver.Config) {
		c.App.Installation = "inst-a"
		c.Clusters = graveler(t, d, a)
	})
	installationOf := func(c *client.Client) string {
		tool, ok := toolsOf(t, c)[mcpserver.ToolRolloutWait]
		if !ok {
			t.Fatal("no rollout_wait")
		}
		return stringOf(tool.InputSchema.Properties["installation"].(map[string]any)["description"])
	}

	principalClient := connectApp(t, serverURL, sign(t, i.key, i.claims()))
	if got := installationOf(principalClient); got != "The installation, one of: inst-a." {
		t.Errorf("the principal's installations: %q", got)
	}
	doc, _ := callMeta(t, principalClient, mcpserver.ToolRolloutWait, map[string]any{"installation": "graveler", "repository": "giantswarm/devctl", "version": "v1.2.3", "timeout": "0s"}, nil)
	assertVerdict(t, doc, agentcli.VerdictNotApplicable, agentcli.ExitNotApplicable)

	personClient := connectWith(t, serverURL, map[string]string{"Authorization": "Bearer " + aliceHub, mcpserver.GrantHeaderPrefix + app: "ghu_person"})
	if got := installationOf(personClient); got != "The installation, one of: graveler." {
		t.Errorf("a person's installations: %q", got)
	}
	_, doc = call(t, personClient, mcpserver.ToolRolloutWait, map[string]any{"installation": "graveler", "repository": "giantswarm/devctl", "version": "v1.2.3", "timeout": "10m"}, "rollout-1")
	assertVerdict(t, doc, agentcli.VerdictNotApplicable, agentcli.ExitNotApplicable)
	if len(a.callers) == 0 || a.callers[0] != "alice@example.com" || d.exchanges != 1 {
		t.Errorf("the cluster saw %v after %d exchanges, want alice after one", a.callers, d.exchanges)
	}
}

// syncBuffer is a buffer the server's calls write their log lines to
// concurrently.
type syncBuffer struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (b *syncBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.Write(p)
}

func (b *syncBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.String()
}
