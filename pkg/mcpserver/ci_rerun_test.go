package mcpserver_test

import (
	"encoding/base64"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/google/go-cmp/cmp"
	"github.com/mark3labs/mcp-go/client"

	"github.com/giantswarm/devctl/v8/pkg/agentcli"
	"github.com/giantswarm/devctl/v8/pkg/mcpserver"
	"github.com/giantswarm/devctl/v8/pkg/prolane"
)

const rerunRepo = "org-a/repo-a"
const runsPath = "/repos/" + rerunRepo + "/actions/runs"

func personRerunServer(t *testing.T, api *fakeLane) *client.Client {
	t.Helper()
	github := httptest.NewServer(api)
	t.Cleanup(github.Close)
	c, _ := connect(t, mcpserver.Config{
		Credentials: person("test-token"), Endpoints: agentcli.Endpoints{GitHubAPIURL: github.URL}, Clock: virtual(),
	})
	return c
}

// rerunSHA is a full commit id, as GitHub's head_sha filter needs.
const rerunSHA = "abc1234000000000000000000000000000000000"

func actionRun(id, workflow, attempt int, name, status, conclusion string) map[string]any {
	return map[string]any{
		"id": id, "workflow_id": workflow, "run_attempt": attempt, "head_sha": rerunSHA,
		"name": name, "status": status, "conclusion": conclusion,
		"html_url": fmt.Sprintf("https://github.com/%s/actions/runs/%d", rerunRepo, id),
	}
}

// attempts are the sorted run ids and attempts of a document's runs or a
// decoded handle's.
func attempts(t *testing.T, runs any) [][2]int {
	t.Helper()
	list, _ := runs.([]any)
	out := [][2]int{}
	for _, r := range list {
		m := r.(map[string]any)
		out = append(out, [2]int{int(m["id"].(float64)), int(m["attempt"].(float64))})
	}
	slices.SortFunc(out, func(a, b [2]int) int { return a[0] - b[0] })
	return out
}

func TestCIRerun(t *testing.T) {
	failed := actionRun(2, 1, 1, "build", "completed", "failure")
	green := actionRun(3, 2, 1, "lint", "completed", "success")
	recent := actionRun(4, 2, 2, "lint", "completed", "failure")
	recent["run_started_at"] = time.Now().Add(-30 * time.Minute)
	recent["created_at"] = time.Now().Add(-24 * time.Hour)
	old := actionRun(2, 1, 2, "build", "completed", "timed_out")
	old["run_started_at"] = time.Now().Add(-2 * time.Hour)
	queued := actionRun(2, 1, 2, "build", "queued", "")
	queued["run_started_at"] = time.Now().Add(-2 * time.Hour)
	full := false
	tests := []struct {
		name       string
		runs       []map[string]any
		fromFailed *bool
		posts      []string
		refusal    route
		verdict    agentcli.Verdict
		exit       int
		reason     string
		warning    string
		started    [][2]int
		handle     [][2]int
		external   bool
	}{
		{name: "only latest failed jobs", runs: []map[string]any{failed, actionRun(1, 2, 1, "lint", "completed", "failure"), green, actionRun(5, 3, 1, "publish", "completed", "skipped")},
			posts: []string{"/2/rerun-failed-jobs"}, verdict: "started", started: [][2]int{{2, 2}}, handle: [][2]int{{2, 2}}},
		{name: "full workflow after the hour", runs: []map[string]any{old}, fromFailed: &full,
			posts: []string{"/2/rerun"}, verdict: "started", started: [][2]int{{2, 3}}, handle: [][2]int{{2, 3}}},
		{name: "external failure", runs: []map[string]any{green}, external: true, verdict: "not_applicable", exit: 3},
		{name: "a run still going", runs: []map[string]any{failed, actionRun(5, 3, 1, "e2e", "in_progress", "")}, verdict: "pending", exit: 2, reason: "e2e"},
		{name: "a replay answers the queued rerun", runs: []map[string]any{queued}, verdict: "started", warning: "already runs attempt 2",
			started: [][2]int{{2, 2}}, handle: [][2]int{{2, 2}}},
		{name: "a rerun within the hour is answered, not repeated", runs: []map[string]any{failed, recent},
			posts: []string{"/2/rerun-failed-jobs"}, verdict: "started", warning: "lint", started: [][2]int{{2, 2}, {4, 2}}, handle: [][2]int{{2, 2}, {4, 2}}},
		{name: "GitHub refuses", runs: []map[string]any{failed}, posts: []string{"/2/rerun-failed-jobs"}, refusal: route{status: http.StatusForbidden, body: map[string]string{"message": "permission denied"}}, verdict: "refused", exit: 5, reason: "permission"},
		{name: "rate limited write", runs: []map[string]any{failed}, posts: []string{"/2/rerun-failed-jobs"}, refusal: route{status: http.StatusTooManyRequests, headers: map[string]string{"X-RateLimit-Remaining": "0"}}, verdict: "timeout", exit: 2, reason: "after the reset"},
		{name: "partial acceptance keeps the refused run's failed attempt", runs: []map[string]any{failed, actionRun(3, 2, 1, "lint", "completed", "cancelled")},
			posts: []string{"/2/rerun-failed-jobs", "/3/rerun-failed-jobs"}, verdict: "started", warning: "permission denied",
			started: [][2]int{{2, 2}}, handle: [][2]int{{2, 2}, {3, 1}}},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			api := &fakeLane{routes: map[string]route{
				"GET " + runsPath: {body: map[string]any{"workflow_runs": tc.runs}},
				"POST " + runsPath + "/2/rerun-failed-jobs": {status: http.StatusCreated},
				"POST " + runsPath + "/2/rerun":             {status: http.StatusCreated},
				"POST " + runsPath + "/3/rerun-failed-jobs": {status: http.StatusForbidden, body: map[string]string{"message": "permission denied"}},
			}}
			if tc.refusal.status != 0 {
				api.routes["POST "+runsPath+"/2/rerun-failed-jobs"] = tc.refusal
			}
			if tc.external {
				base := "GET /repos/" + rerunRepo + "/commits/" + rerunSHA
				api.routes[base+"/check-runs"] = route{body: map[string]any{"check_runs": []any{
					map[string]any{"name": "external build", "conclusion": "failure", "app": map[string]string{"slug": "circleci"}},
					map[string]any{"name": "older job", "conclusion": "failure", "app": map[string]string{"slug": "github-actions"}},
				}}}
				api.routes[base+"/status"] = route{body: map[string]any{"statuses": []any{map[string]string{"context": "ci/circleci: test", "state": "failure"}}}}
			}
			c := personRerunServer(t, api)
			args := map[string]any{"repository": rerunRepo, "sha": rerunSHA}
			if tc.fromFailed != nil {
				args["fromFailed"] = *tc.fromFailed
			}
			_, doc := call(t, c, mcpserver.ToolCIRerun, args, nil)
			assertVerdict(t, doc, tc.verdict, tc.exit)
			if doc["sha"] != rerunSHA || doc["repository"] != rerunRepo || !strings.Contains(stringOf(doc["reason"]), tc.reason) ||
				!strings.Contains(fmt.Sprint(doc["warnings"]), tc.warning) {
				t.Fatalf("unexpected rerun document: %v", doc)
			}
			reqs := api.all()
			if len(reqs) == 0 || reqs[0].URL.Query().Get("head_sha") != rerunSHA || reqs[0].URL.Path != runsPath {
				t.Fatalf("expected a listing for %s: %v", rerunSHA, reqs)
			}
			var posts []string
			for _, r := range reqs {
				if r.Header.Get("Authorization") != "Bearer test-token" {
					t.Errorf("missing server token on %s", r.URL.Path)
				}
				if r.Method == http.MethodPost {
					posts = append(posts, strings.TrimPrefix(r.URL.Path, runsPath))
				}
			}
			if diff := cmp.Diff(tc.posts, posts); diff != "" {
				t.Fatalf("rerun requests (-want +got):\n%s", diff)
			}
			if tc.handle == nil {
				if doc["handle"] != "" {
					t.Errorf("handle %v without a start", doc["handle"])
				}
			} else {
				data, err := base64.RawURLEncoding.DecodeString(stringOf(doc["handle"]))
				if err != nil {
					t.Fatal(err)
				}
				var handle map[string]any
				if err := json.Unmarshal(data, &handle); err != nil {
					t.Fatal(err)
				}
				if handle["repository"] != rerunRepo || handle["sha"] != rerunSHA {
					t.Errorf("handle %v", handle)
				}
				if diff := cmp.Diff(tc.handle, attempts(t, handle["runs"])); diff != "" {
					t.Errorf("handle runs (-want +got):\n%s", diff)
				}
			}
			if tc.started != nil {
				if diff := cmp.Diff(tc.started, attempts(t, doc["runs"])); diff != "" {
					t.Errorf("runs (-want +got):\n%s", diff)
				}
			}
			if tc.name == "only latest failed jobs" {
				wantRuns := []any{map[string]any{"name": "build", "id": float64(2), "attempt": float64(2), "url": failed["html_url"]}}
				if diff := cmp.Diff(wantRuns, doc["runs"]); diff != "" {
					t.Errorf("runs (-want +got):\n%s", diff)
				}
			}
			if tc.external {
				want := []any{map[string]any{"name": "lint", "reason": "success"}, map[string]any{"name": "external build", "reason": "use devctl ci rerun"}, map[string]any{"name": "ci/circleci: test", "reason": "use devctl ci rerun"}}
				if diff := cmp.Diff(want, doc["skipped"]); diff != "" {
					t.Errorf("skipped (-want +got):\n%s", diff)
				}
			}
		})
	}
	t.Run("a short SHA is a usage error", func(t *testing.T) {
		api := &fakeLane{}
		c := personRerunServer(t, api)
		_, doc := call(t, c, mcpserver.ToolCIRerun, map[string]any{"repository": rerunRepo, "sha": "abc1234"}, nil)
		assertVerdict(t, doc, agentcli.VerdictUsage, agentcli.ExitUsage)
		if len(api.all()) != 0 {
			t.Errorf("a usage error made %d requests", len(api.all()))
		}
	})
}

func TestCIRerunStatus(t *testing.T) {
	handleOf := func(runs string) string {
		return base64.RawURLEncoding.EncodeToString([]byte(`{"repository":"org-a/repo-a","sha":"` + rerunSHA + `","runs":` + runs + `}`))
	}
	handle := handleOf(`[{"id":2,"attempt":2},{"id":3,"attempt":3}]`)
	for _, tc := range []struct {
		name, repository, handle string
		status, first, second    string
		verdict                  agentcli.Verdict
		exit                     int
	}{
		{"queued takes precedence", rerunRepo, handle, "queued", "", "failure", "pending", 2},
		{"completed successfully", rerunRepo, handle, "completed", "success", "success", "green", 0},
		{"neutral and skipped", rerunRepo, handle, "completed", "neutral", "skipped", "green", 0},
		{"one failure", rerunRepo, handle, "completed", "success", "failure", "red", 1},
		{"other repository", "org-a/repo-b", handle, "", "", "", "refused", 7},
		{"invalid encoding", rerunRepo, "%", "", "", "", "refused", 7},
		{"empty runs", rerunRepo, handleOf(`[]`), "", "", "", "refused", 7},
		{"short SHA", rerunRepo, base64.RawURLEncoding.EncodeToString([]byte(`{"repository":"org-a/repo-a","sha":"abc1234","runs":[{"id":2,"attempt":2}]}`)), "", "", "", "refused", 7},
	} {
		t.Run(tc.name, func(t *testing.T) {
			api := &fakeLane{routes: map[string]route{
				"GET " + runsPath + "/2/attempts/2": {body: actionRun(2, 1, 2, "build", tc.status, tc.first)},
				"GET " + runsPath + "/3/attempts/3": {body: actionRun(3, 2, 3, "lint", "completed", tc.second)},
			}}
			c := personRerunServer(t, api)
			_, doc := call(t, c, mcpserver.ToolCIRerunStatus, map[string]any{"repository": tc.repository, "handle": tc.handle}, nil)
			assertVerdict(t, doc, tc.verdict, tc.exit)
			if tc.exit == 7 {
				if len(api.all()) != 0 {
					t.Errorf("invalid handle made %d requests", len(api.all()))
				}
				return
			}
			if doc["sha"] != rerunSHA || doc["repository"] != rerunRepo || len(api.all()) != 2 {
				t.Errorf("document %v after %d requests", doc, len(api.all()))
			}
			want := []any{
				map[string]any{"id": float64(2), "attempt": float64(2), "name": "build", "status": tc.status, "conclusion": tc.first, "url": "https://github.com/org-a/repo-a/actions/runs/2"},
				map[string]any{"id": float64(3), "attempt": float64(3), "name": "lint", "status": "completed", "conclusion": tc.second, "url": "https://github.com/org-a/repo-a/actions/runs/3"},
			}
			if diff := cmp.Diff(want, doc["runs"]); diff != "" {
				t.Errorf("runs (-want +got):\n%s", diff)
			}
		})
	}
}

// A run GitHub refused to rerun stays in the handle at its failed attempt:
// the status is red although the accepted rerun went green.
func TestCIRerunStatusKeepsARefusedRun(t *testing.T) {
	api := &fakeLane{routes: map[string]route{
		"GET " + runsPath + "/2/attempts/2": {body: actionRun(2, 1, 2, "build", "completed", "success")},
		"GET " + runsPath + "/3/attempts/1": {body: actionRun(3, 2, 1, "lint", "completed", "cancelled")},
	}}
	c := personRerunServer(t, api)
	handle := base64.RawURLEncoding.EncodeToString([]byte(`{"repository":"org-a/repo-a","sha":"` + rerunSHA + `","runs":[{"id":2,"attempt":2},{"id":3,"attempt":1}]}`))
	_, doc := call(t, c, mcpserver.ToolCIRerunStatus, map[string]any{"repository": rerunRepo, "handle": handle}, nil)
	assertVerdict(t, doc, agentcli.VerdictRed, agentcli.ExitRed)
}

func TestCIRerunStatusAppLane(t *testing.T) {
	i := newIssuer(t)
	lane := &fakeLane{routes: map[string]route{
		"GET " + runsPath + "/2/attempts/2": {body: actionRun(2, 1, 2, "build", "in_progress", "")},
	}}
	c := connectApp(t, appServer(t, i, lane, false), sign(t, i.key, i.claims()))
	handle := base64.RawURLEncoding.EncodeToString([]byte(`{"repository":"org-a/repo-a","sha":"` + rerunSHA + `","runs":[{"id":2,"attempt":2}]}`))
	doc, meta := callMeta(t, c, mcpserver.ToolCIRerunStatus, map[string]any{"repository": rerunRepo, "handle": handle}, nil)
	assertVerdict(t, doc, agentcli.VerdictPending, agentcli.ExitTimeout)
	reqs, reports := lane.github(), lane.reports()
	if len(reqs) != 1 || reqs[0].Header.Get(prolane.HeaderPriority) != string(prolane.PriorityContinuing) || reqs[0].Header.Get("Authorization") != "" {
		t.Fatalf("unexpected lane requests: %v", reqs)
	}
	if len(reports) != 1 || reports[0].Get("owner") != "org-a" || reports[0].Get("observation") != "devctl.ci_rerun_status:"+rerunRepo+"@"+rerunSHA || meta["io.giantswarm.devctl/pollAfterMs"] != float64(37000) {
		t.Errorf("lane reports %v, meta %v", reports, meta)
	}
}
