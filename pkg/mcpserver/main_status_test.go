package mcpserver_test

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/go-cmp/cmp"
	"github.com/mark3labs/mcp-go/mcp"

	"github.com/giantswarm/devctl/v8/pkg/agentcli"
	"github.com/giantswarm/devctl/v8/pkg/mcpserver"
	"github.com/giantswarm/devctl/v8/pkg/prolane"
)

func mainStatusPage(names []string, after string) route {
	var nodes []map[string]any
	for _, name := range names {
		nodes = append(nodes, map[string]any{"nameWithOwner": name, "defaultBranchRef": map[string]any{
			"name": "main", "target": map[string]any{"statusCheckRollup": map[string]string{"state": "SUCCESS"}},
		}})
	}
	return route{body: map[string]any{"data": map[string]any{"repositoryOwner": map[string]any{"repositories": map[string]any{
		"nodes": nodes, "pageInfo": map[string]any{"hasNextPage": after != "", "endCursor": after},
	}}}}}
}

func repositoryNames(doc map[string]any) []string {
	var names []string
	for _, row := range doc["repositories"].([]any) {
		names = append(names, stringOf(row.(map[string]any)["repository"]))
	}
	return names
}

func checkPoll(t *testing.T, meta map[string]any, interval time.Duration, graphql int) {
	t.Helper()
	want := map[string]any{"graphql": float64(graphql), "rest": float64(0)}
	if diff := cmp.Diff(want, meta["github"]); diff != "" {
		t.Errorf("_meta.github (-want +got):\n%s", diff)
	}
	if meta["nextPollMs"] != float64(interval.Milliseconds()) {
		t.Errorf("_meta.nextPollMs %v, want %d", meta["nextPollMs"], interval.Milliseconds())
	}
}

func TestAppModeMainStatusBudget(t *testing.T) {
	issuer := newIssuer(t)
	for _, tc := range []struct {
		name string
		warm bool
	}{
		{"first sweep", false},
		{"stale listing", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			clock := virtual()
			var slow atomic.Bool
			started, release := make(chan struct{}, 2), make(chan struct{})
			unblock := sync.OnceFunc(func() { close(release) })
			lane := &fakeLane{graphql: func(_ string, variables map[string]any) route {
				if variables["owner"] == "org-b" {
					return mainStatusPage([]string{"org-b/other"}, "")
				}
				if slow.Load() {
					started <- struct{}{}
					<-release
					return mainStatusPage([]string{"org-a/new"}, "")
				}
				return mainStatusPage([]string{"org-a/old"}, "")
			}}
			c := connectApp(t, appServerWithClock(t, issuer, lane, false, clock), sign(t, issuer.key, issuer.claims()))
			defer unblock()
			var sweptAt any
			if tc.warm {
				doc, meta := callMeta(t, c, mcpserver.ToolMainStatus, nil, nil)
				assertVerdict(t, doc, agentcli.VerdictListed, agentcli.ExitOK)
				checkPoll(t, meta, 37*time.Second, 1)
				sweptAt = doc["sweptAt"]
				if sweptAt != clock.Now().UTC().Format(time.RFC3339Nano) || doc["sweeping"] != false {
					t.Fatalf("first listing %v", doc)
				}
				_ = clock.Sleep(t.Context(), 37*time.Second)
			}
			slow.Store(true)
			type response struct{ doc, meta map[string]any }
			results := make(chan response, 2)
			poll := func(owner, priority string) {
				doc, meta := callMeta(t, c, mcpserver.ToolMainStatus, map[string]any{"owner": owner}, map[string]any{prolane.MetaPriority: priority})
				results <- response{doc, meta}
			}
			go poll("org-a", "starting")
			select {
			case <-started:
			case <-time.After(5 * time.Second):
				t.Fatal("sweep did not reach the lane")
			}
			go poll("Org-A", "continuing")

			// Another owner can finish while both callers wait for org-a.
			other, _ := callMeta(t, c, mcpserver.ToolMainStatus, map[string]any{"owner": "org-b"}, nil)
			if names := repositoryNames(other); !slices.Equal(names, []string{"org-b/other"}) {
				t.Fatalf("other owner got %v", names)
			}
			_ = clock.Sleep(t.Context(), 19*time.Second)
			select {
			case <-results:
				t.Fatal("returned before the 20-second budget")
			default:
			}
			// The initiating call's deadline is exactly 20 virtual seconds.
			_ = clock.Sleep(t.Context(), time.Second)
			var replies []response
			select {
			case got := <-results:
				replies = append(replies, got)
			case <-time.After(5 * time.Second):
				t.Fatal("no answer at the 20-second deadline")
			}

			// The second caller may have registered its own deadline later.
			tick := time.NewTicker(10 * time.Millisecond)
			defer tick.Stop()
			deadline := time.After(5 * time.Second)
			for len(replies) < 2 {
				select {
				case got := <-results:
					replies = append(replies, got)
				case <-tick.C:
					_ = clock.Sleep(t.Context(), time.Second)
				case <-deadline:
					t.Fatal("second caller did not return")
				}
			}
			for _, got := range replies {
				checkPoll(t, got.meta, 10*time.Second, 0)
				if tc.warm {
					assertVerdict(t, got.doc, agentcli.VerdictListed, agentcli.ExitOK)
					if got.doc["sweeping"] != true || got.doc["sweptAt"] != sweptAt || !slices.Equal(repositoryNames(got.doc), []string{"org-a/old"}) {
						t.Errorf("refresh in progress: %v", got.doc)
					}
				} else {
					assertVerdict(t, got.doc, agentcli.VerdictPending, agentcli.ExitTimeout)
				}
			}
			unblock()
			doc, meta := callMeta(t, c, mcpserver.ToolMainStatus, nil, nil)
			assertVerdict(t, doc, agentcli.VerdictListed, agentcli.ExitOK)
			checkPoll(t, meta, 37*time.Second, 0)
			if doc["sweeping"] != false || !slices.Equal(repositoryNames(doc), []string{"org-a/new"}) {
				t.Errorf("completed sweep: %v", doc)
			}
			var priorities []string
			for _, req := range lane.github() {
				if req.Header.Get(prolane.HeaderOwner) == "org-a" {
					priorities = append(priorities, req.Header.Get(prolane.HeaderPriority))
				}
			}
			want := []string{"starting"}
			if tc.warm {
				want = []string{"continuing", "starting"}
			}
			if !slices.Equal(priorities, want) || len(lane.reports()) != len(want)+1 {
				t.Errorf("sweep priorities %v, want %v; reports %v", priorities, want, lane.reports())
			}
		})
	}
}

func TestAppModeMainStatusFailedSweep(t *testing.T) {
	issuer := newIssuer(t)
	for _, tc := range []struct {
		name string
		warm bool
	}{
		{"first sweep refused", false}, {"refresh refused", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			clock := virtual()
			ok := mainStatusPage([]string{"org-a/one"}, "")
			lane := &fakeLane{routes: map[string]route{"POST /graphql": ok}}
			c := connectApp(t, appServerWithClock(t, issuer, lane, false, clock), sign(t, issuer.key, issuer.claims()))
			var sweptAt any
			if tc.warm {
				doc, _ := callMeta(t, c, mcpserver.ToolMainStatus, nil, nil)
				sweptAt = doc["sweptAt"]
				_ = clock.Sleep(t.Context(), 37*time.Second)
			}
			lane.set("POST /graphql", route{status: http.StatusTooManyRequests, headers: map[string]string{
				prolane.HeaderRefused: "reserve", prolane.HeaderRetryAfterMs: "25000",
			}})
			doc, meta := callMeta(t, c, mcpserver.ToolMainStatus, nil, nil)
			checkPoll(t, meta, 25*time.Second, 0)
			if tc.warm {
				assertVerdict(t, doc, agentcli.VerdictListed, agentcli.ExitOK)
				if doc["sweptAt"] != sweptAt || doc["sweeping"] != false || !slices.Equal(repositoryNames(doc), []string{"org-a/one"}) || !strings.Contains(fmt.Sprint(doc["warnings"]), "reserve") {
					t.Errorf("failed refresh: %v", doc)
				}
			} else {
				assertVerdict(t, doc, agentcli.VerdictUnavailable, agentcli.ExitUnavailable)
				if !strings.Contains(stringOf(doc["reason"]), "reserve") || doc["sweptAt"] != nil {
					t.Errorf("failed sweep: %v", doc)
				}
			}
			requests := len(lane.github())
			lane.set("POST /graphql", ok)
			_ = clock.Sleep(t.Context(), 5*time.Second)
			_, meta = callMeta(t, c, mcpserver.ToolMainStatus, nil, nil)
			checkPoll(t, meta, 20*time.Second, 0)
			if len(lane.github()) != requests {
				t.Error("retried before the refusal's retry interval")
			}
			_ = clock.Sleep(t.Context(), 20*time.Second)
			doc, meta = callMeta(t, c, mcpserver.ToolMainStatus, nil, nil)
			assertVerdict(t, doc, agentcli.VerdictListed, agentcli.ExitOK)
			checkPoll(t, meta, 37*time.Second, 1)
			if warnings := doc["warnings"].([]any); len(warnings) != 0 {
				t.Errorf("recovered sweep has warnings: %v", warnings)
			}
		})
	}
}

func TestAppModeMainStatusPaging(t *testing.T) {
	issuer := newIssuer(t)
	clock := virtual()
	const total = 101
	var names []string
	for i := range total {
		names = append(names, fmt.Sprintf("org-a/repo-%03d", i))
	}
	lane := &fakeLane{graphql: func(_ string, vars map[string]any) route {
		start, _ := strconv.Atoi(stringOf(vars["after"]))
		end := min(start+25, total)
		var cursor string
		if end < total {
			cursor = strconv.Itoa(end)
		}
		page := slices.Clone(names[start:end])
		slices.Reverse(page)
		return mainStatusPage(page, cursor)
	}}
	c := connectApp(t, appServerWithClock(t, issuer, lane, false, clock), sign(t, issuer.key, issuer.claims()))
	_, meta := callMeta(t, c, mcpserver.ToolMainStatus, nil, nil)
	checkPoll(t, meta, 37*time.Second, 5)
	_ = clock.Sleep(t.Context(), 5*time.Second)
	_, meta = callMeta(t, c, mcpserver.ToolMainStatus, nil, nil)
	checkPoll(t, meta, 32*time.Second, 0)
	_ = clock.Sleep(t.Context(), 25*time.Second)

	for _, tc := range []struct {
		name string
		args map[string]any
		want []string
		next string
	}{
		{"default limit", nil, names[:100], names[99]},
		{"last page", map[string]any{"cursor": names[99]}, names[100:], ""},
		{"one row", map[string]any{"limit": 1}, names[:1], names[0]},
		{"cursor between rows", map[string]any{"cursor": names[1] + "x", "limit": 2}, names[2:4], names[3]},
		{"after last", map[string]any{"cursor": names[100]}, nil, ""},
		{"maximum limit", map[string]any{"limit": 1000}, names, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			doc, meta := callMeta(t, c, mcpserver.ToolMainStatus, tc.args, nil)
			assertVerdict(t, doc, agentcli.VerdictListed, agentcli.ExitOK)
			if !slices.Equal(repositoryNames(doc), tc.want) || stringOf(doc["nextCursor"]) != tc.next {
				t.Errorf("repositories %v, nextCursor %v", repositoryNames(doc), doc["nextCursor"])
			}
			if _, present := doc["nextCursor"]; present != (tc.next != "") {
				t.Error("nextCursor must be absent on the last page")
			}
			if doc["total"] != float64(total) || !cmp.Equal(doc["counts"], map[string]any{"green": float64(total)}) {
				t.Errorf("whole sweep: total %v, counts %v", doc["total"], doc["counts"])
			}
			checkPoll(t, meta, 10*time.Second, 0)
		})
	}
	for _, limit := range []any{0, -1, 1001, 1.5, "bad"} {
		t.Run(fmt.Sprintf("invalid limit %v", limit), func(t *testing.T) {
			doc, _ := callMeta(t, c, mcpserver.ToolMainStatus, map[string]any{"limit": limit}, nil)
			assertVerdict(t, doc, agentcli.VerdictUsage, agentcli.ExitUsage)
		})
	}
	if len(lane.reports()) != 1 || len(lane.github()) != 5 {
		t.Errorf("paging cost %d reads, %d reports", len(lane.github()), len(lane.reports()))
	}
}

func TestPersonModeMainStatusPaging(t *testing.T) {
	clock := virtual()
	github := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// A synchronous read that exceeds the App-mode call budget.
		_ = clock.Sleep(t.Context(), time.Minute)
		person := strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer ")
		names := []string{"org-a/" + person + "-a", "org-a/" + person + "-b"}
		(&fakeLane{routes: map[string]route{"POST /graphql": mainStatusPage(names, "")}}).ServeHTTP(w, r)
	}))
	t.Cleanup(github.Close)
	c, _ := connect(t, mcpserver.Config{
		Credentials: mcpserver.MusterGrant{App: app},
		Endpoints:   agentcli.Endpoints{GitHubAPIURL: github.URL}, Clock: clock,
	})
	for _, tc := range []struct{ person, cursor, want, next string }{
		{"alice", "", "org-a/alice-a", "org-a/alice-a"},
		{"bob", "", "org-a/bob-a", "org-a/bob-a"},
		{"alice", "org-a/alice-a", "org-a/alice-b", ""},
	} {
		t.Run(tc.want, func(t *testing.T) {
			req := mcp.CallToolRequest{Header: http.Header{}}
			req.Header.Set(mcpserver.GrantHeaderPrefix+app, tc.person)
			req.Params.Name = mcpserver.ToolMainStatus
			req.Params.Arguments = map[string]any{"owner": "org-a", "limit": 1, "cursor": tc.cursor}
			before := clock.Now()
			result, err := c.CallTool(t.Context(), req)
			if err != nil {
				t.Fatal(err)
			}
			doc := result.StructuredContent.(map[string]any)
			assertVerdict(t, doc, agentcli.VerdictListed, agentcli.ExitOK)
			if !slices.Equal(repositoryNames(doc), []string{tc.want}) || stringOf(doc["nextCursor"]) != tc.next || doc["total"] != float64(2) {
				t.Errorf("person's page: %v", doc)
			}
			if result.Meta != nil && (result.Meta.AdditionalFields["github"] != nil || result.Meta.AdditionalFields["nextPollMs"] != nil) {
				t.Error("person mode returned lane metadata")
			}
			if doc["sweptAt"] != nil || doc["sweeping"] != nil || clock.Now().Sub(before) != time.Minute {
				t.Errorf("expected a synchronous read: %v", doc)
			}
		})
	}
}
