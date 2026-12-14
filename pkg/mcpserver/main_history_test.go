package mcpserver_test

import (
	"fmt"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"github.com/google/go-cmp/cmp"

	"github.com/giantswarm/devctl/v8/pkg/agentcli"
	"github.com/giantswarm/devctl/v8/pkg/mcpserver"
	"github.com/giantswarm/devctl/v8/pkg/prolane"
)

const historyRepo = "org-a/repo-a"

func historySHA(i int) string { return fmt.Sprintf("%040x", i) }

func historyTime(minute int) string { return fmt.Sprintf("2020-01-01T10:%02d:00Z", minute) }

type historyNode map[string]any

func historyCommit(i int, state string, check map[string]any, parent historyNode) historyNode {
	var rollup any
	if state != "" {
		var nodes []any
		if check != nil {
			nodes = append(nodes, check)
		}
		rollup = map[string]any{"state": state, "contexts": map[string]any{"nodes": nodes}}
	}
	var parents []historyNode
	if parent != nil {
		parents = []historyNode{{"oid": parent["oid"], "statusCheckRollup": parent["statusCheckRollup"]}}
	}
	return historyNode{"oid": historySHA(i), "committedDate": historyTime(i), "statusCheckRollup": rollup,
		"parents": map[string]any{"nodes": parents}}
}

func historyPull(commit historyNode, n, minute int) historyNode {
	commit["associatedPullRequests"] = map[string]any{"nodes": []any{map[string]any{
		"number": n, "url": fmt.Sprintf("https://github.com/%s/pull/%d", historyRepo, n), "mergedAt": historyTime(minute),
		"closingIssuesReferences": map[string]any{"nodes": []any{map[string]any{"url": "https://github.com/" + historyRepo + "/issues/1"}}},
	}}}
	return commit
}

func historyPage(nodes []historyNode) map[string]any {
	return map[string]any{"history": map[string]any{"nodes": nodes}}
}

func TestMainHistory(t *testing.T) {
	// The PRs landed later than their commits were authored. Completion at
	// the exact landing time is not an overlap.
	green := historyCommit(1, "SUCCESS", map[string]any{"status": "COMPLETED", "completedAt": historyTime(5)}, nil)
	older := historyPull(historyCommit(2, "FAILURE", map[string]any{"status": "COMPLETED", "completedAt": historyTime(6)}, green), 7, 5)
	newer := historyPull(historyCommit(3, "FAILURE", nil, older), 8, 6)
	late := historyCommit(1, "SUCCESS", map[string]any{"status": "COMPLETED", "completedAt": historyTime(8)}, nil)
	lateStatus := historyCommit(1, "FAILURE", map[string]any{"state": "FAILURE", "createdAt": historyTime(8)}, nil)
	pending := historyCommit(1, "EXPECTED", nil, nil)
	side := historyCommit(9, "SUCCESS", nil, green)
	head := []historyNode{newer, side, older, green}

	type row struct {
		id      int
		verdict string
		overlap bool
		pr      int
		minute  int
	}
	oldRow := row{2, "red", false, 7, 5}
	newRow := row{3, "red", false, 8, 6}
	var long []historyNode
	var longRows []row
	previous := historyCommit(1, "PENDING", nil, nil)
	for i := 2; i <= 31; i++ {
		commit := historyCommit(i, "", nil, previous)
		long = append(long, commit)
		// Every predecessor ran no checks or is pending: each overlaps.
		longRows = append(longRows, row{i, "no_checks", true, 0, i})
		previous = commit
	}
	slices.Reverse(long)

	// A predecessor without checks was first tested by its successor's
	// pipeline; one still running or beyond 100 contexts is not finished.
	early := historyCommit(1, "SUCCESS", map[string]any{"status": "COMPLETED", "completedAt": historyTime(1)}, nil)
	unchecked := historyCommit(2, "", nil, early)
	running := historyCommit(1, "FAILURE", map[string]any{"status": "IN_PROGRESS"}, nil)
	crowded := historyCommit(1, "FAILURE", map[string]any{"status": "COMPLETED", "completedAt": historyTime(1)}, nil)
	crowded["statusCheckRollup"].(map[string]any)["contexts"].(map[string]any)["pageInfo"] = map[string]any{"hasNextPage": true}
	unmerged := historyCommit(2, "FAILURE", nil, early)
	unmerged["associatedPullRequests"] = map[string]any{"nodes": []any{map[string]any{
		"number": 9, "url": "https://github.com/" + historyRepo + "/pull/9", "mergedAt": nil,
		"closingIssuesReferences": map[string]any{"nodes": []any{}},
	}}}

	tests := []struct {
		name      string
		branch    []historyNode
		start     []historyNode
		through   string
		since     string
		lastGreen int
		truncated bool
		outside   bool
		warning   string
		rows      []row
	}{
		{name: "two merges after green", branch: head, lastGreen: 1, rows: []row{oldRow, newRow}},
		{name: "explicit head and since SHA", branch: head, start: head, through: historySHA(3), since: historySHA(2), rows: []row{newRow}},
		{name: "older through", branch: head, start: []historyNode{older, green}, through: historySHA(2), lastGreen: 1, rows: []row{oldRow}},
		{name: "green through", branch: head, start: []historyNode{green}, through: historySHA(1), lastGreen: 1},
		{name: "side branch refused", branch: head, start: []historyNode{side, green}, through: historySHA(9), outside: true},
		{name: "outside the window", branch: long, start: []historyNode{pending}, through: historySHA(1), outside: true},
		{name: "no green within 30 commits", branch: long, truncated: true, rows: longRows},
		{name: "excluded green check completed later", branch: []historyNode{historyCommit(2, "", nil, late), late},
			lastGreen: 1, rows: []row{{2, "no_checks", true, 0, 2}}},
		{name: "predecessor still pending", branch: []historyNode{historyCommit(2, "FAILURE", nil, pending), pending}, since: historySHA(1),
			rows: []row{{2, "red", true, 0, 2}}},
		{name: "preceding status posted later", branch: []historyNode{historyCommit(2, "PENDING", nil, lateStatus), lateStatus}, since: historySHA(1),
			rows: []row{{2, "pending", true, 0, 2}}},
		{name: "since outside the window", branch: []historyNode{green}, since: historySHA(7), lastGreen: 1, truncated: true,
			rows: []row{{1, "green", false, 0, 1}}},
		{name: "older through keeps its full window", branch: []historyNode{newer, older}, start: []historyNode{older, green}, through: historySHA(2),
			lastGreen: 1, rows: []row{oldRow}},
		{name: "predecessor without checks", branch: []historyNode{historyCommit(3, "FAILURE", nil, unchecked), unchecked, early},
			lastGreen: 1, rows: []row{{2, "no_checks", false, 0, 2}, {3, "red", true, 0, 3}}},
		{name: "predecessor check still running", branch: []historyNode{historyCommit(2, "FAILURE", nil, running), running}, since: historySHA(1),
			rows: []row{{2, "red", true, 0, 2}}},
		{name: "predecessor beyond 100 contexts", branch: []historyNode{historyCommit(2, "FAILURE", nil, crowded), crowded}, since: historySHA(1),
			warning: "more than 1 check contexts", rows: []row{{2, "red", true, 0, 2}}},
		{name: "unmerged pull request is no landing", branch: []historyNode{unmerged, early}, lastGreen: 1, rows: []row{{2, "red", false, 0, 2}}},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			endpoint := &fakeLane{graphql: func(query string, vars map[string]any) route {
				if !strings.Contains(query, "history(first: 30)") || vars["owner"] != "org-a" || vars["repo"] != "repo-a" ||
					vars["through"] != tc.through || vars["named"] != (tc.through != "") {
					t.Errorf("unexpected history query %v: %s", vars, query)
				}
				return route{body: map[string]any{"data": map[string]any{"repository": map[string]any{
					"defaultBranchRef": map[string]any{"target": historyPage(tc.branch)}, "start": historyPage(tc.start),
				}}}}
			}}
			srv := httptest.NewServer(endpoint)
			t.Cleanup(srv.Close)
			c, _ := connect(t, mcpserver.Config{Credentials: person("person-token"), Endpoints: agentcli.Endpoints{GitHubAPIURL: srv.URL}})
			args := map[string]any{"repository": historyRepo}
			wantSince := "last-green"
			if tc.since != "" {
				args["since"], wantSince = tc.since, tc.since
			}
			if tc.through != "" {
				args["through"] = tc.through
			}
			_, doc := call(t, c, mcpserver.ToolMainHistory, args, nil)
			if requests := endpoint.all(); len(requests) != 1 || requests[0].URL.Path != "/graphql" || requests[0].Header.Get("Authorization") != "Bearer person-token" {
				t.Fatalf("person mode requests: %v", requests)
			}
			if tc.outside {
				assertVerdict(t, doc, agentcli.VerdictNotApplicable, agentcli.ExitNotApplicable)
				if !strings.Contains(stringOf(doc["reason"]), tc.through) {
					t.Errorf("reason %v must name %s", doc["reason"], tc.through)
				}
				return
			}
			assertVerdict(t, doc, agentcli.VerdictListed, agentcli.ExitOK)
			wantThrough := tc.through
			if wantThrough == "" {
				wantThrough = stringOf(tc.branch[0]["oid"])
			}
			var wantGreen any
			if tc.lastGreen != 0 {
				wantGreen = historySHA(tc.lastGreen)
			}
			if doc["repository"] != historyRepo || doc["since"] != wantSince || doc["through"] != wantThrough ||
				doc["lastGreen"] != wantGreen || doc["truncated"] != tc.truncated {
				t.Fatalf("unexpected history bounds: %v", doc)
			}
			want := []any{}
			for _, row := range tc.rows {
				item := map[string]any{"sha": historySHA(row.id), "verdict": row.verdict, "landedDuringPrevious": row.overlap,
					"landedAt": historyTime(row.minute), "pr": nil, "issue": nil}
				if row.pr != 0 {
					item["pr"] = map[string]any{"number": float64(row.pr), "url": fmt.Sprintf("https://github.com/%s/pull/%d", historyRepo, row.pr)}
					item["issue"] = "https://github.com/" + historyRepo + "/issues/1"
				}
				want = append(want, item)
			}
			if diff := cmp.Diff(want, doc["items"]); diff != "" {
				t.Errorf("items (-want +got):\n%s", diff)
			}
			if warnings := fmt.Sprint(doc["warnings"]); !strings.Contains(warnings, tc.warning) || (tc.warning == "" && doc["warnings"] != nil && len(doc["warnings"].([]any)) > 0) {
				t.Errorf("warnings %s, want %q", warnings, tc.warning)
			}
		})
	}
}

func TestMainHistoryAppLane(t *testing.T) {
	i := newIssuer(t)
	lane := &fakeLane{graphql: func(_ string, _ map[string]any) route {
		return route{body: map[string]any{"data": map[string]any{"repository": map[string]any{"defaultBranchRef": map[string]any{
			"target": historyPage([]historyNode{historyCommit(1, "SUCCESS", nil, nil)}),
		}}}}}
	}}
	c := connectApp(t, appServer(t, i, lane, false), sign(t, i.key, i.claims()))
	doc, meta := callMeta(t, c, mcpserver.ToolMainHistory, map[string]any{"repository": historyRepo}, nil)
	assertVerdict(t, doc, agentcli.VerdictListed, agentcli.ExitOK)
	requests := lane.github()
	if len(requests) != 1 || requests[0].URL.Path != "/graphql" || requests[0].Header.Get(prolane.HeaderOwner) != "org-a" || requests[0].Header.Get("Authorization") != "" {
		t.Fatalf("lane requests: %v", requests)
	}
	reports := lane.reports()
	if len(reports) != 1 || reports[0].Get("graphqlPoints") != "1" || reports[0].Get("observation") != "devctl.main_history:"+historyRepo || meta["io.giantswarm.devctl/pollAfterMs"] != float64(37000) {
		t.Errorf("lane reports %v, meta %v", reports, meta)
	}
}
