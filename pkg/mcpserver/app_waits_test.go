package mcpserver_test

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"encoding/pem"
	"net/http"
	"net/http/httptest"
	"path"
	"sync/atomic"
	"testing"
	"time"

	"github.com/mark3labs/mcp-go/mcp"
	"github.com/stretchr/testify/require"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/client-go/dynamic"
	dynamicfake "k8s.io/client-go/dynamic/fake"
	"k8s.io/client-go/rest"
	k8stesting "k8s.io/client-go/testing"

	registrymock "github.com/giantswarm/devctl/v8/e2e/mock/registry"
	"github.com/giantswarm/devctl/v8/e2e/mock/sequence"
	"github.com/giantswarm/devctl/v8/pkg/agentcli"
	"github.com/giantswarm/devctl/v8/pkg/mcpserver"
	"github.com/giantswarm/devctl/v8/pkg/prolane"
	"github.com/giantswarm/devctl/v8/pkg/releasewait"
	"github.com/giantswarm/devctl/v8/pkg/releasewait/releasewaittest"
	"github.com/giantswarm/devctl/v8/pkg/rolloutwait"
)

const releaseRepo = "org-a/repo-a"
const releaseURL = "GET /repos/" + releaseRepo
const manifest = "/v2/charts/org-a/repo-a/manifests/1.2.3"

// chartRelease is a tag whose CircleCI job publishes one chart.
func chartRelease() map[string]route {
	config := `version: 2.1
workflows:
  build:
    jobs:
      - architect/push-to-app-catalog:
          name: publish
          chart: repo-a
          app_catalog: catalog-a
          filters:
            tags:
              only: /.*/
`
	file := func(path, content string) route {
		return route{body: map[string]string{"type": "file", "path": path, "encoding": "base64", "content": base64.StdEncoding.EncodeToString([]byte(content))}}
	}
	return map[string]route{
		releaseURL:                                       {body: map[string]any{"private": false}},
		releaseURL + "/pulls/42":                         {body: map[string]any{"merged": true, "merged_at": "2026-01-01T00:00:00Z", "merge_commit_sha": headSHA, "base": map[string]string{"ref": "main"}}},
		releaseURL + "/tags":                             {body: []any{map[string]any{"name": "v1.2.3", "commit": map[string]string{"sha": headSHA}}}},
		releaseURL + "/git/ref/tags/v1.2.3":              {body: map[string]any{"object": map[string]string{"type": "commit", "sha": headSHA}}},
		releaseURL + "/contents/.github/workflows":       {body: []map[string]string{{"name": "auto-release.yaml"}}},
		releaseURL + "/contents/.circleci":               {body: []map[string]string{{"name": "config.yml"}}},
		releaseURL + "/contents/.circleci/config.yml":    file(".circleci/config.yml", config),
		releaseURL + "/contents/helm/repo-a/Chart.yaml":  file("helm/repo-a/Chart.yaml", "name: repo-a\n"),
		releaseURL + "/commits/" + headSHA + "/statuses": {body: []map[string]string{{"context": "ci/circleci: publish", "state": "success", "target_url": "https://example.org/1"}}},
	}
}

func chartRegistry(t *testing.T, status int) *registrymock.Server {
	t.Helper()
	reg, err := registrymock.Start(sequence.Routes{
		"HEAD " + manifest: {{Status: status}}, "GET " + manifest: {{Status: status}},
	}, true)
	require.NoError(t, err)
	t.Cleanup(reg.Close)
	return reg
}

func registryEndpoints(public, private *registrymock.Server) func(*mcpserver.Config) {
	return func(cfg *mcpserver.Config) {
		cfg.Endpoints = agentcli.Endpoints{RegistryPublic: public.Host(), RegistryPrivate: private.Host(), RegistryInsecure: true}
	}
}

func TestAppModeReleaseWait(t *testing.T) {
	i := newIssuer(t)
	for _, tc := range []struct {
		name    string
		arg     map[string]any
		private bool
		verdict agentcli.Verdict
		exit    int
		subject string
	}{
		{"released PR", map[string]any{"pr": 42}, false, agentcli.VerdictAvailable, 0, releaseRepo + "#42"},
		{"missing tag", map[string]any{"version": "v2.0.0"}, false, agentcli.VerdictPending, 2, releaseRepo + "@v2.0.0"},
		{"private chart", map[string]any{"version": "v1.2.3"}, true, agentcli.VerdictUsage, 7, releaseRepo + "@v1.2.3"},
		{"catalog", map[string]any{"version": "v1.2.3", "catalog": true}, false, agentcli.VerdictUsage, 7, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			public, private := chartRegistry(t, http.StatusOK), chartRegistry(t, http.StatusForbidden)
			lane := &fakeLane{routes: chartRelease()}
			lane.set(releaseURL, route{body: map[string]any{"private": tc.private}})
			c := connectApp(t, appServer(t, i, lane, false, registryEndpoints(public, private)), sign(t, i.key, i.claims()))
			tc.arg["repository"], tc.arg["timeout"] = releaseRepo, "0s"
			doc, meta := callMeta(t, c, mcpserver.ToolReleaseWait, tc.arg, nil)
			assertVerdict(t, doc, tc.verdict, tc.exit)
			if tc.subject == "" {
				require.Contains(t, doc["reason"], "catalog")
				require.Empty(t, lane.all())
				return
			}
			require.Equal(t, "app", doc["identity"])
			require.Equal(t, float64(37000), meta["io.giantswarm.devctl/pollAfterMs"])
			require.NotEmpty(t, lane.github())
			require.Equal(t, float64(len(lane.github())), meta["io.giantswarm.devctl/githubPoints"].(map[string]any)["rest"])
			require.Equal(t, "devctl.release_wait:"+tc.subject, lane.reports()[0].Get("observation"))
			for _, r := range lane.github() {
				require.Empty(t, r.Header.Get("Authorization"))
				require.Equal(t, "continuing", r.Header.Get(prolane.HeaderPriority))
			}
			if tc.verdict == agentcli.VerdictPending {
				require.Equal(t, 1, countPath(lane.github(), "/repos/"+releaseRepo+"/git/ref/tags/v2.0.0"))
				return
			}
			require.Equal(t, "v1.2.3", doc["tag"])
			artifacts := doc["artifacts"].([]any)
			require.Len(t, artifacts, 1)
			artifact := artifacts[0].(map[string]any)
			require.Equal(t, "chart", artifact["kind"])
			reg := public
			if tc.private {
				reg = private
				require.Equal(t, "inaccessible", artifact["state"])
				require.Contains(t, artifact["lastProbeError"], "anonymous")
				require.Contains(t, doc["reason"], "anonymous")
			} else {
				require.Equal(t, "available", artifact["state"])
				require.NotEmpty(t, artifact["digest"])
			}
			require.NotEmpty(t, reg.Requests())
			for _, r := range reg.Requests() {
				require.Empty(t, r.Header.Get("Authorization"))
			}
		})
	}
}

// rolloutAPI serves exactly the role's resource lists. Every other read or
// verb fails the test, including reads of the chart source and valuesFrom.
// Besides release-a it serves an unrelated HelmRelease whose source was
// never fetched, and with fresh one named after the chart that has not
// reported its chart yet.
func rolloutAPI(t *testing.T, ready, fresh *atomic.Bool) *httptest.Server {
	t.Helper()
	api := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet || r.Header.Get("Authorization") != "Bearer service-account" {
			t.Errorf("unexpected credentials or verb for %s", r.URL.Path)
			w.WriteHeader(http.StatusForbidden)
			return
		}
		kinds := map[string]string{"helmreleases": "HelmRelease", "apps": "App", "deployments": "Deployment", "statefulsets": "StatefulSet", "daemonsets": "DaemonSet"}
		kind := kinds[path.Base(r.URL.Path)]
		if kind == "" {
			t.Errorf("unexpected resource %s", r.URL.Path)
			w.WriteHeader(http.StatusForbidden)
			return
		}
		items := []any{}
		if kind == "HelmRelease" {
			state := "False"
			if ready.Load() {
				state = "True"
			}
			items = append(items, map[string]any{
				"metadata": map[string]any{"namespace": "ns-a", "name": "release-a", "generation": 1},
				"spec":     map[string]any{"chartRef": map[string]string{"kind": "OCIRepository", "name": "source-a"}, "valuesFrom": []any{map[string]string{"kind": "Secret", "name": "values-a"}}},
				"status": map[string]any{"observedGeneration": 1, "lastAttemptedConfigDigest": "digest-a", "conditions": []any{map[string]string{"type": "Ready", "status": state}},
					"history": []any{map[string]string{"chartName": "repo-a", "chartVersion": "1.2.3", "status": "deployed", "namespace": "ns-a", "name": "release-a"}}},
			}, map[string]any{
				"metadata": map[string]any{"namespace": "ns-b", "name": "other-a", "generation": 1},
				"spec":     map[string]any{"chartRef": map[string]string{"kind": "OCIRepository", "name": "source-b"}},
				"status":   map[string]any{},
			})
			if fresh.Load() {
				items = append(items, map[string]any{
					"metadata": map[string]any{"namespace": "ns-c", "name": "release-c", "generation": 1},
					"spec":     map[string]any{"chartRef": map[string]string{"kind": "OCIRepository", "name": "repo-a"}},
					"status":   map[string]any{},
				})
			}
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{"apiVersion": "v1", "kind": kind + "List", "items": items})
	}))
	t.Cleanup(api.Close)
	return api
}

func TestAppModeRolloutWait(t *testing.T) {
	i := newIssuer(t)
	lane := &fakeLane{routes: chartRelease()}
	var ready, fresh atomic.Bool
	api := rolloutAPI(t, &ready, &fresh)
	reg := chartRegistry(t, http.StatusOK)
	var opens atomic.Int32
	local := func(cfg *mcpserver.Config) {
		cfg.App.Installation = "inst-a"
		cfg.App.InClusterConfig = func() (*rest.Config, error) {
			opens.Add(1)
			return &rest.Config{Host: api.URL, BearerToken: "service-account", TLSClientConfig: rest.TLSClientConfig{CAData: pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: api.Certificate().Raw})}}, nil
		}
	}
	c := connectApp(t, appServer(t, i, lane, false, registryEndpoints(reg, reg), local), sign(t, i.key, i.claims()))
	list, err := c.ListTools(t.Context(), mcp.ListToolsRequest{})
	require.NoError(t, err)
	var found bool
	for _, tool := range list.Tools {
		if tool.Name == mcpserver.ToolRolloutWait {
			found = true
			require.True(t, *tool.Annotations.ReadOnlyHint)
			require.Equal(t, "The installation, one of: inst-a.", tool.InputSchema.Properties["installation"].(map[string]any)["description"])
		}
	}
	require.True(t, found)
	args := map[string]any{"repository": releaseRepo, "version": "v1.2.3", "installation": "inst-b", "timeout": "0s"}
	doc, _ := callMeta(t, c, mcpserver.ToolRolloutWait, args, nil)
	assertVerdict(t, doc, agentcli.VerdictNotApplicable, 3)
	require.Contains(t, doc["reason"], "inst-a")
	require.Empty(t, lane.github())
	require.Zero(t, opens.Load())
	args["installation"] = "inst-a"
	for _, tc := range []struct {
		ready, fresh bool
		verdict      agentcli.Verdict
		exit         int
	}{
		{false, false, agentcli.VerdictPending, 2},
		// The unrelated HelmRelease without a chart does not hold the rollout.
		{true, false, rolloutwait.VerdictRolledOut, 0},
		// One whose source is named after the chart may deploy it: pending.
		{true, true, agentcli.VerdictPending, 2},
	} {
		ready.Store(tc.ready)
		fresh.Store(tc.fresh)
		doc, meta := callMeta(t, c, mcpserver.ToolRolloutWait, args, nil)
		assertVerdict(t, doc, tc.verdict, tc.exit)
		require.Equal(t, "app", doc["identity"])
		require.Equal(t, float64(37000), meta["io.giantswarm.devctl/pollAfterMs"])
		require.Greater(t, meta["io.giantswarm.devctl/githubPoints"].(map[string]any)["rest"].(float64), 0.0)
		reports := lane.reports()
		require.Equal(t, "devctl.rollout_wait:inst-a/"+releaseRepo+"@v1.2.3", reports[len(reports)-1].Get("observation"))
	}
	// A busy lane in the release phase defers the poll: pending, with the
	// lane's reason and retry interval.
	lane.set(releaseURL+"/git/ref/tags/v1.2.3", route{status: 429, headers: map[string]string{prolane.HeaderRefused: "busy", "Retry-After": "27"}})
	doc, meta := callMeta(t, c, mcpserver.ToolRolloutWait, args, nil)
	assertVerdict(t, doc, agentcli.VerdictPending, 2)
	require.Contains(t, doc["reason"], "busy")
	require.Equal(t, float64(27000), meta["io.giantswarm.devctl/pollAfterMs"])
}

// staticCluster opens the person-mode test's management cluster.
type staticCluster struct{ client dynamic.Interface }

func (staticCluster) Installations() []string { return []string{"inst-a"} }

func (c staticCluster) Open(context.Context, string, func(http.RoundTripper) http.RoundTripper) (dynamic.Interface, error) {
	return c.client, nil
}

func TestPersonWaitSinglePollAndDefault(t *testing.T) {
	for _, tool := range []string{mcpserver.ToolReleaseWait, mcpserver.ToolRolloutWait} {
		for _, tc := range []struct {
			name, timeout, status string
			verdict               agentcli.Verdict
			exit                  int
		}{
			{"pending", "0s", "running", agentcli.VerdictPending, 2},
			{"decided", "0s", "failed", agentcli.VerdictCIFailed, 1},
			{"default", "", "running", agentcli.VerdictTimeout, 2},
		} {
			t.Run(tool+"/"+tc.name, func(t *testing.T) {
				s, err := releasewaittest.GeneratedRelease("org-a", "repo-a", &releasewaittest.Registry{}, tc.status)
				require.NoError(t, err)
				clock := virtual()
				cluster := staticCluster{dynamicfake.NewSimpleDynamicClientWithCustomListKinds(runtime.NewScheme(), rolloutwait.ListKinds())}
				c, _ := connect(t, mcpserver.Config{Credentials: person("user-a"), Sources: &sources{release: s}, Clusters: cluster, Clock: clock})
				args := map[string]any{"repository": releaseRepo, "version": "v1.2.3"}
				if tool == mcpserver.ToolRolloutWait {
					args["installation"] = "inst-a"
				}
				if tc.timeout != "" {
					args["timeout"] = tc.timeout
				}
				start := clock.Now()
				result, doc := call(t, c, tool, args, "wait-a")
				assertVerdict(t, doc, tc.verdict, tc.exit)
				if result.Meta != nil {
					require.NotContains(t, result.Meta.AdditionalFields, "github")
					require.NotContains(t, result.Meta.AdditionalFields, "nextPollMs")
				}
				elapsed := clock.Now().Sub(start)
				if tc.timeout == "" {
					require.Equal(t, mcpserver.DefaultTimeout, elapsed)
				} else {
					require.Zero(t, elapsed, "a single poll slept before answering")
				}
			})
		}
	}
}

// A slow read in either phase shares the single observation's deadline,
// including a caller's progress token.
type slowReleaseRead struct {
	releasewait.GitHub
	clock   *agentcli.Clock
	elapsed time.Duration
}

func (g slowReleaseRead) GetTagSHA(ctx context.Context, owner, repo, tag string) (string, error) {
	if err := g.clock.Sleep(ctx, g.elapsed); err != nil {
		return "", err
	}
	return g.GitHub.GetTagSHA(ctx, owner, repo, tag)
}

func TestPersonWaitSinglePollDeadline(t *testing.T) {
	for _, tool := range []string{mcpserver.ToolReleaseWait, mcpserver.ToolRolloutWait} {
		t.Run(tool, func(t *testing.T) {
			const bound = 10 * time.Second
			s, err := releasewaittest.GeneratedRelease("org-a", "repo-a", &releasewaittest.Registry{}, "success")
			require.NoError(t, err)
			clock := virtual()
			client := dynamicfake.NewSimpleDynamicClientWithCustomListKinds(runtime.NewScheme(), rolloutwait.ListKinds())
			taken := bound
			if tool == mcpserver.ToolRolloutWait {
				taken = bound / 2
				client.PrependReactor("list", "*", func(k8stesting.Action) (bool, runtime.Object, error) {
					// This read would fit a fresh rollout budget, but the release
					// consumed the first half. Advance the shared virtual clock.
					_ = clock.Sleep(t.Context(), bound/2)
					return true, nil, context.DeadlineExceeded
				})
			}
			s.GitHub = slowReleaseRead{GitHub: s.GitHub, clock: clock, elapsed: taken}
			c, _ := connect(t, mcpserver.Config{Credentials: person("user-a"), Sources: &sources{release: s}, Clusters: staticCluster{client}, Clock: clock, NoProgressTimeout: bound})
			args := map[string]any{"repository": releaseRepo, "version": "v1.2.3", "timeout": "0s"}
			if tool == mcpserver.ToolRolloutWait {
				args["installation"] = "inst-a"
			}
			start := clock.Now()
			_, doc := call(t, c, tool, args, "wait-a")
			assertVerdict(t, doc, agentcli.VerdictPending, 2)
			require.Equal(t, bound, clock.Now().Sub(start))
		})
	}
}
