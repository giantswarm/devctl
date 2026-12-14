package mcpserver_test

import (
	"encoding/json"
	"io"
	"maps"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"github.com/mark3labs/mcp-go/client"
	"github.com/mark3labs/mcp-go/mcp"

	"github.com/google/go-cmp/cmp"

	"github.com/giantswarm/devctl/v8/pkg/agentcli"
	"github.com/giantswarm/devctl/v8/pkg/mcpserver"
	"github.com/giantswarm/devctl/v8/pkg/prlifecycle"
)

const (
	lifecycleRepo   = "org-a/repo-a"
	lifecycleBranch = "change/issue-12"
	lifecycleIssue  = "https://github.com/org-a/repo-a/issues/12"
	lifecycleURL    = "https://github.com/org-a/repo-a/pull/9"
	defaultBranch   = `{"default_branch":"trunk"}`
	branchHead      = `{"commit":{"sha":"abc1234","commit":{"message":"Add support\n\nMore details."}}}`
	readyPR         = `{"number":9,"node_id":"PR_9","html_url":"` + lifecycleURL + `","state":"open","draft":false,"head":{"sha":"abc1234","ref":"change/issue-12","repo":{"full_name":"org-a/repo-a"}}}`
)

type exchange struct {
	request, body string
	status        int
	response      string
}

func read(path, response string) exchange {
	return exchange{"GET " + path, "", http.StatusOK, response}
}

// lifecycleCall checks the ordered requests, their payloads and the identity on
// every API call. An unexpected write fails even if the tool swallows its error.
func lifecycleCall(t *testing.T, tool string, args map[string]any, steps ...exchange) map[string]any {
	t.Helper()
	pending := make(chan exchange, len(steps))
	for _, step := range steps {
		pending <- step
	}
	close(pending)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		path := strings.TrimPrefix(r.URL.Path, "/repos/"+lifecycleRepo)
		got := r.Method + " " + path
		step, ok := <-pending
		if !ok {
			t.Errorf("unexpected request %s", got)
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		if got != step.request || r.Header.Get("Authorization") != "Bearer token-a" {
			t.Errorf("got %s, want %s with caller token", got, step.request)
		}
		if got == "GET /pulls" {
			if q := r.URL.Query(); q.Get("state") != "open" || q.Get("head") != "org-a:"+args["branch"].(string) {
				t.Errorf("head filter: %v", q)
			}
		}
		if step.body != "" {
			var gotBody, wantBody any
			if err := json.NewDecoder(r.Body).Decode(&gotBody); err != nil {
				t.Error(err)
			}
			if err := json.Unmarshal([]byte(step.body), &wantBody); err != nil {
				t.Error(err)
			}
			if diff := cmp.Diff(wantBody, gotBody); diff != "" {
				t.Errorf("%s body (-want +got):\n%s", got, diff)
			}
		}
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(step.status)
		_, _ = io.WriteString(w, step.response)
	}))
	defer server.Close()
	c, _ := connect(t, mcpserver.Config{Credentials: person("token-a"), Endpoints: agentcli.Endpoints{GitHubAPIURL: server.URL}})
	args["repository"] = lifecycleRepo
	result, doc := call(t, c, tool, args, nil)
	if result.IsError || doc["identity"] != "app" {
		t.Errorf("%s: isError %v, document %v", tool, result.IsError, doc)
	}
	if len(pending) != 0 {
		t.Errorf("%s: %d requests missing, reason %v", tool, len(pending), doc["reason"])
	}
	return doc
}

func lifecyclePR(t *testing.T, doc map[string]any, state string, draft bool) {
	t.Helper()
	want := map[string]any{"number": float64(9), "url": lifecycleURL, "headSha": "abc1234"}
	if state != "" {
		want["state"], want["draft"] = state, draft
	}
	if diff := cmp.Diff(want, doc["pullRequest"]); diff != "" {
		t.Errorf("pullRequest (-want +got):\n%s", diff)
	}
}

func TestPROpenLifecycle(t *testing.T) {
	draftPR := strings.Replace(readyPR, `"draft":false`, `"draft":true`, 1)
	for _, tt := range []struct {
		name       string
		args       map[string]any
		pr         string
		createBody string
	}{
		{"issue, default draft and assignee", map[string]any{"issue": lifecycleIssue, "assignee": "user-a"}, draftPR,
			`{"base":"trunk","head":"change/issue-12","title":"Issue title","body":"Towards ` + lifecycleIssue + `\n\nOpened by devctl.","draft":true}`},
		{"commit subject", map[string]any{"draft": false}, readyPR,
			`{"base":"trunk","head":"change/issue-12","title":"Add support","body":"Opened by devctl.","draft":false}`},
	} {
		t.Run(tt.name, func(t *testing.T) {
			tt.args["branch"] = lifecycleBranch
			steps := []exchange{read("/pulls", "[]"), read("/branches/"+lifecycleBranch, branchHead), read("", defaultBranch), read("/compare/trunk...abc1234", `{"ahead_by":1}`)}
			if tt.args["issue"] != nil {
				steps = append(steps, read("/issues/12", `{"title":"Issue title"}`))
			}
			steps = append(steps, exchange{"POST /pulls", tt.createBody, 201, tt.pr})
			if tt.args["assignee"] != nil {
				steps = append(steps, exchange{"POST /issues/9/assignees", `{"assignees":["user-a"]}`, 201, `{"assignees":[{"login":"user-a"}]}`})
			}
			doc := lifecycleCall(t, mcpserver.ToolPROpen, tt.args, steps...)
			assertVerdict(t, doc, prlifecycle.VerdictOpened, 0)
			lifecyclePR(t, doc, "open", tt.pr == draftPR)
		})
	}
	assign := exchange{"POST /issues/9/assignees", `{"assignees":["user-a"]}`, 201, `{"assignees":[{"login":"user-a"}]}`}
	assigned := strings.Replace(readyPR, `"state"`, `"assignees":[{"login":"User-A"}],"state"`, 1)
	newPR := []exchange{read("/pulls", "[]"), read("/branches/"+lifecycleBranch, branchHead), read("", defaultBranch), read("/compare/trunk...abc1234", `{"ahead_by":1}`),
		{"POST /pulls", `{"base":"trunk","head":"change/issue-12","title":"Add support","body":"Opened by devctl.","draft":true}`, 201, readyPR}}
	for _, tt := range []struct {
		name     string
		assignee string
		steps    []exchange
		verdict  agentcli.Verdict
		exit     int
	}{
		{"existing", "", []exchange{read("/pulls", "["+readyPR+"]")}, agentcli.VerdictListed, 0},
		{"existing gets the assignee", "user-a", []exchange{read("/pulls", "["+readyPR+"]"), assign}, agentcli.VerdictListed, 0},
		{"existing already assigned", "user-a", []exchange{read("/pulls", "["+assigned+"]")}, agentcli.VerdictListed, 0},
		{"assignee dropped", "user-a", append(slices.Clone(newPR), exchange{assign.request, assign.body, 201, `{"assignees":[]}`}), agentcli.VerdictRefused, 5},
		{"missing branch", "", []exchange{read("/pulls", "[]"), {"GET /branches/" + lifecycleBranch, "", 404, `{}`}}, agentcli.VerdictNotApplicable, 3},
		{"no commits ahead", "", []exchange{read("/pulls", "[]"), read("/branches/"+lifecycleBranch, branchHead), read("", defaultBranch), read("/compare/trunk...abc1234", `{"ahead_by":0}`)}, agentcli.VerdictRefused, 5},
	} {
		t.Run(tt.name, func(t *testing.T) {
			args := map[string]any{"branch": lifecycleBranch}
			if tt.assignee != "" {
				args["assignee"] = tt.assignee
			}
			doc := lifecycleCall(t, mcpserver.ToolPROpen, args, tt.steps...)
			assertVerdict(t, doc, tt.verdict, tt.exit)
			if tt.verdict == agentcli.VerdictListed {
				lifecyclePR(t, doc, "open", false)
			}
		})
	}
}

func TestPRReadyLifecycle(t *testing.T) {
	closed := strings.Replace(readyPR, `"open"`, `"closed"`, 1)
	for _, tt := range []struct {
		name, pr       string
		draft, refused bool
	}{
		{"draft", strings.Replace(readyPR, `"draft":false`, `"draft":true`, 1), true, false},
		{"already ready", readyPR, false, false},
		{"closed", closed, false, true},
		{"merged", strings.Replace(closed, `"state"`, `"merged":true,"state"`, 1), false, true},
	} {
		t.Run(tt.name, func(t *testing.T) {
			steps := []exchange{read("/pulls/9", tt.pr)}
			if tt.draft {
				steps = append(steps, exchange{"POST /graphql", `{"query":"mutation($id: ID!) { markPullRequestReadyForReview(input: {pullRequestId: $id}) { pullRequest { id } } }","variables":{"id":"PR_9"}}`, 200, `{"data":{"markPullRequestReadyForReview":{"pullRequest":{"id":"PR_9"}}}}`})
			}
			doc := lifecycleCall(t, mcpserver.ToolPRReady, map[string]any{"number": 9}, steps...)
			if tt.refused {
				assertVerdict(t, doc, agentcli.VerdictRefused, 5)
			} else {
				assertVerdict(t, doc, prlifecycle.VerdictReady, 0)
				lifecyclePR(t, doc, "open", false)
			}
		})
	}
}

func TestPRCloseLifecycle(t *testing.T) {
	closed := strings.Replace(readyPR, `"open"`, `"closed"`, 1)
	closePR := exchange{"PATCH /pulls/9", `{"state":"closed"}`, 200, closed}
	del := []exchange{read("/git/ref/heads/"+lifecycleBranch, `{"object":{"sha":"abc1234"}}`), {"DELETE /git/refs/heads/" + lifecycleBranch, "", 204, ""}}
	for _, tt := range []struct {
		name    string
		args    map[string]any
		steps   []exchange
		refused bool
	}{
		{"keep by default and comment", map[string]any{"comment": "Canceled"}, []exchange{read("/pulls/9", readyPR), {"POST /issues/9/comments", `{"body":"Canceled"}`, 201, `{}`}, closePR}, false},
		{"delete", map[string]any{"keepBranch": false}, append([]exchange{read("/pulls/9", readyPR), closePR}, del...), false},
		{"fork", map[string]any{"keepBranch": false}, []exchange{read("/pulls/9", strings.ReplaceAll(readyPR, lifecycleRepo, "user-a/repo-a")), {"PATCH /pulls/9", closePR.body, 200, strings.ReplaceAll(closed, lifecycleRepo, "user-a/repo-a")}}, false},
		{"already closed", map[string]any{"comment": "Canceled"}, []exchange{read("/pulls/9", closed)}, false},
		{"finish deletion after closing", map[string]any{"keepBranch": false}, append([]exchange{read("/pulls/9", closed)}, del...), false},
		{"preserve reused branch", map[string]any{"keepBranch": false}, []exchange{read("/pulls/9", closed), read("/git/ref/heads/"+lifecycleBranch, `{"object":{"sha":"abc4321"}}`)}, true},
		{"merged", map[string]any{"keepBranch": false}, []exchange{read("/pulls/9", strings.Replace(closed, `"state"`, `"merged":true,"state"`, 1))}, true},
	} {
		t.Run(tt.name, func(t *testing.T) {
			tt.args["number"] = 9
			doc := lifecycleCall(t, mcpserver.ToolPRClose, tt.args, tt.steps...)
			if tt.refused {
				assertVerdict(t, doc, agentcli.VerdictRefused, 5)
			} else {
				assertVerdict(t, doc, prlifecycle.VerdictClosed, 0)
				if tt.name != "fork" {
					lifecyclePR(t, doc, "closed", false)
				}
			}
		})
	}
}

func TestPRRevertLifecycle(t *testing.T) {
	args := map[string]any{"branch": "change/revert", "commit": "abc5678"}
	revertPR := strings.ReplaceAll(readyPR, lifecycleBranch, "change/revert")
	reads := []exchange{read("/pulls", "[]"), read("", defaultBranch), read("/branches/trunk", strings.ReplaceAll(branchHead, "abc1234", "def1234")),
		read("/commits/abc5678", `{"sha":"abc5678","commit":{"message":"Original subject\n\nDetails."},"parents":[{"sha":"abc0001"},{"sha":"abc0002"}]}`)}
	prepare := []exchange{read("/compare/abc5678...def1234", `{"status":"ahead"}`),
		read("/git/commits/abc0001", `{"tree":{"sha":"tree-a"}}`),
		read("/commits/abc5678/pulls", `[{"state":"open"},{"merged_at":"2026-01-01T00:00:00Z","html_url":"https://github.com/org-a/repo-a/pull/2"}]`),
		{"POST /git/commits", `{"message":"Revert \"Original subject\"","parents":["abc5678"],"tree":"tree-a"}`, 201, `{"sha":"undo"}`},
		{"POST /git/refs", `{"ref":"refs/heads/change/revert","sha":"def1234"}`, 201, `{}`}}
	const mergeBody = `{"base":"change/revert","head":"undo","commit_message":"Revert \"Original subject\""}`
	prepared := slices.Concat(reads, prepare)
	merge := exchange{"POST /merges", mergeBody, 201, `{"sha":"abc1234"}`}
	conflict := exchange{"POST /merges", mergeBody, 409, `{"message":"Merge conflict"}`}
	checkHead := read("/git/ref/heads/change/revert", `{"object":{"sha":"def1234"}}`)
	deleteRef := exchange{"DELETE /git/refs/heads/change/revert", "", 204, ""}
	create := exchange{
		"POST /pulls",
		`{"base":"trunk","head":"change/revert","title":"Revert \"Original subject\"","body":"Reverts commit abc5678.\n\nMerged in https://github.com/org-a/repo-a/pull/2","draft":false}`,
		201, revertPR,
	}
	// A branch a previous call left without a pull request: at the head it
	// takes the merge. A previous call's revert is rebuilt at the head and
	// merged again, never adopted: its merge may carry content (tree-extra)
	// this call did not make.
	leftover := slices.Concat(reads, prepare[:len(prepare)-1], []exchange{
		{"POST /git/refs", `{"ref":"refs/heads/change/revert","sha":"def1234"}`, 422, `{"message":"Reference already exists"}`},
		read("/pulls", "[]"),
	})
	tipAt := func(sha string) exchange { return read("/git/ref/heads/change/revert", `{"object":{"sha":"`+sha+`"}}`) }
	previousMerge := read("/git/commits/abc1234", `{"sha":"abc1234","tree":{"sha":"tree-extra"},"parents":[{"sha":"def0000"},{"sha":"undo-a"}]}`)
	undoOf := func(message string) exchange {
		return read("/git/commits/undo-a", `{"sha":"undo-a","tree":{"sha":"tree-a"},"message":"`+message+`","parents":[{"sha":"abc5678"}]}`)
	}
	rebuild := exchange{"PATCH /git/refs/heads/change/revert", `{"sha":"def1234","force":true}`, 200, `{}`}
	for _, tt := range []struct {
		name  string
		steps []exchange
	}{
		{"clean", slices.Concat(prepared, []exchange{merge, create})},
		{"leftover branch at the head", slices.Concat(leftover, []exchange{tipAt("def1234"), merge, create})},
		{"leftover revert rebuilt, not adopted", slices.Concat(leftover, []exchange{tipAt("abc1234"), previousMerge,
			undoOf(`Revert \"Original subject\"\n`), rebuild, merge, create})},
	} {
		t.Run(tt.name, func(t *testing.T) {
			doc := lifecycleCall(t, mcpserver.ToolPRRevert, args, tt.steps...)
			assertVerdict(t, doc, prlifecycle.VerdictOpened, 0)
			lifecyclePR(t, doc, "", false)
			if doc["conflict"] != false {
				t.Errorf("conflict: %v", doc)
			}
		})
	}
	for _, tt := range []struct {
		name    string
		steps   []exchange
		verdict agentcli.Verdict
		exit    int
	}{
		{"conflict removes branch", slices.Concat(prepared, []exchange{conflict, checkHead, deleteRef}), prlifecycle.VerdictConflict, 3},
		{"cleanup failure", slices.Concat(prepared, []exchange{conflict, checkHead, {"DELETE /git/refs/heads/change/revert", "", 422, `{"message":"Protected ref"}`}}), agentcli.VerdictRemoteError, 13},
		{"stale branch", slices.Concat(leftover, []exchange{tipAt("abc9999"), read("/git/commits/abc9999", `{"sha":"abc9999","parents":[{"sha":"def1234"}]}`)}), agentcli.VerdictRefused, 5},
		{"merge of another undo", slices.Concat(leftover, []exchange{tipAt("abc1234"), previousMerge, undoOf("Other change")}), agentcli.VerdictRefused, 5},
		{"missing commit", slices.Concat(reads[:3], []exchange{{"GET /commits/abc5678", "", 422, `{"message":"No commit found for SHA: abc5678"}`}}), agentcli.VerdictRefused, 5},
		{"unrelated commit", slices.Concat(reads, []exchange{read("/compare/abc5678...def1234", `{"status":"diverged"}`)}), agentcli.VerdictRefused, 5},
	} {
		t.Run(tt.name, func(t *testing.T) {
			doc := lifecycleCall(t, mcpserver.ToolPRRevert, args, tt.steps...)
			assertVerdict(t, doc, tt.verdict, tt.exit)
			// Only a conflict answers conflict; a refusal or a failed
			// request or cleanup tells nothing about it.
			var want any
			if tt.verdict == prlifecycle.VerdictConflict {
				want = true
			}
			if doc["conflict"] != want || doc["pullRequest"] != nil {
				t.Errorf("unexpected revert result: %v", doc)
			}
		})
	}
	t.Run("existing", func(t *testing.T) {
		doc := lifecycleCall(t, mcpserver.ToolPRRevert, args, read("/pulls", "["+revertPR+"]"))
		assertVerdict(t, doc, agentcli.VerdictListed, 0)
		lifecyclePR(t, doc, "", false)
		if doc["conflict"] != false {
			t.Errorf("conflict: %v", doc)
		}
	})
}

func TestLifecycleToolSchemas(t *testing.T) {
	personClient, _ := connect(t, mcpserver.Config{})
	issuer := newIssuer(t)
	appClient := connectApp(t, appServer(t, issuer, &fakeLane{}, false), sign(t, issuer.key, issuer.claims()))
	want := map[string][]string{
		mcpserver.ToolPROpen:   {"assignee", "branch", "draft", "issue", "repository"},
		mcpserver.ToolPRReady:  {"number", "repository"},
		mcpserver.ToolPRClose:  {"comment", "keepBranch", "number", "repository"},
		mcpserver.ToolPRRevert: {"branch", "commit", "repository"},
	}
	for name, c := range map[string]*client.Client{"person": personClient, "App": appClient} {
		t.Run(name, func(t *testing.T) {
			list, err := c.ListTools(t.Context(), mcp.ListToolsRequest{})
			if err != nil {
				t.Fatal(err)
			}
			for _, tool := range list.Tools {
				fields, ok := want[tool.Name]
				if !ok {
					continue
				}
				if diff := cmp.Diff(fields, slices.Sorted(maps.Keys(tool.InputSchema.Properties))); diff != "" {
					t.Errorf("%s properties (-want +got):\n%s", tool.Name, diff)
				}
				a := tool.Annotations
				if a.ReadOnlyHint == nil || *a.ReadOnlyHint || a.IdempotentHint == nil || !*a.IdempotentHint {
					t.Errorf("%s annotations: %+v", tool.Name, a)
				}
			}
		})
	}
}
