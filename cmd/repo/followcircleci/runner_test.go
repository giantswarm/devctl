package followcircleci

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"testing"
	"time"

	"github.com/google/go-github/v93/github"
	"github.com/stretchr/testify/require"

	"github.com/giantswarm/devctl/v8/pkg/authstore"
	"github.com/giantswarm/devctl/v8/pkg/circleciapp"
	"github.com/giantswarm/devctl/v8/pkg/circleciclient"
)

// fakeCircleCI is a project with the implicit OAuth definition, or with a
// GitHub App pipeline set up already; its pipelines end in workflowStatus.
type fakeCircleCI struct {
	setUp          bool
	refuse         int    // the HTTP status of the first write's refusal; 0 accepts
	refuseReads    int    // the HTTP status the definitions read is refused with; 0 answers
	failTriggers   string // the definition whose trigger read fails with a 502
	workflowStatus string
	writes         []string
	autoCancelOff  bool // the project's auto-cancel setting is off
	refuseSettings bool // the settings' write answers 403
}

func (f *fakeCircleCI) GetProject(context.Context, string, string) (*circleciclient.Project, error) {
	return &circleciclient.Project{ID: "p1"}, nil
}

func (f *fakeCircleCI) Follow(context.Context, string, string) error {
	f.writes = append(f.writes, "follow")
	return nil
}

func (f *fakeCircleCI) ListPipelineDefinitions(context.Context, string) ([]circleciclient.PipelineDefinition, error) {
	if f.refuseReads != 0 {
		return nil, apiError(f.refuseReads)
	}
	defs := []circleciclient.PipelineDefinition{{ID: "oauth", ConfigSource: circleciclient.DefinitionSource{Provider: circleciclient.ProviderGitHubOAuth}}}
	if f.setUp {
		app := circleciclient.AppDefinition("mcp-template-app", "", "42")
		app.ID = "app"
		defs = append(defs, app)
	}
	return defs, nil
}

func (f *fakeCircleCI) CreatePipelineDefinition(_ context.Context, _ string, def circleciclient.PipelineDefinition) (*circleciclient.PipelineDefinition, error) {
	if f.refuse != 0 {
		return nil, apiError(f.refuse)
	}
	f.writes = append(f.writes, "definition "+def.Name)
	def.ID = "app"
	return &def, nil
}

func (f *fakeCircleCI) ListTriggers(_ context.Context, _, definitionID string) ([]circleciclient.Trigger, error) {
	if definitionID == f.failTriggers {
		return nil, apiError(http.StatusBadGateway)
	}
	switch {
	case f.setUp && definitionID == "app":
		return []circleciclient.Trigger{{ID: "on"}}, nil
	case f.setUp && definitionID == "oauth":
		return []circleciclient.Trigger{{ID: "implicit"}}, nil
	}
	return nil, nil
}

func (f *fakeCircleCI) CreateTrigger(_ context.Context, _, _ string, t circleciclient.Trigger) (*circleciclient.Trigger, error) {
	f.writes = append(f.writes, "trigger "+t.EventPreset)
	return &t, nil
}

func (f *fakeCircleCI) DeleteTrigger(_ context.Context, _, triggerID string) error {
	if f.refuse != 0 {
		return apiError(f.refuse)
	}
	if triggerID == "implicit" {
		// The implicit OAuth definition's trigger is synthetic: CircleCI
		// answers its delete with 404 "Trigger not found", as live.
		return apiError(http.StatusNotFound)
	}
	f.writes = append(f.writes, "delete "+triggerID)
	return nil
}

func (f *fakeCircleCI) RunPipeline(_ context.Context, _, _, _ string, ref circleciclient.Ref) (*circleciclient.Pipeline, error) {
	f.writes = append(f.writes, "run "+ref.String())
	return &circleciclient.Pipeline{ID: "pl", Number: 1}, nil
}

func (f *fakeCircleCI) GetPipeline(context.Context, string) (*circleciclient.PipelineDetail, error) {
	return &circleciclient.PipelineDetail{Pipeline: circleciclient.Pipeline{State: "created"}}, nil
}

func (f *fakeCircleCI) GetWorkflow(context.Context, string) (*circleciclient.WorkflowDetail, error) {
	return nil, fmt.Errorf("unexpected workflow attribution read")
}

func (f *fakeCircleCI) GetProjectJob(context.Context, string, string, int64) (*circleciclient.ProjectJob, error) {
	return nil, fmt.Errorf("unexpected OAuth job read")
}

func (f *fakeCircleCI) ListPipelineWorkflows(context.Context, string) ([]circleciclient.Workflow, error) {
	return []circleciclient.Workflow{{Name: "build", Status: f.workflowStatus}}, nil
}

// apiError is CircleCI's error for an answer of code.
func apiError(code int) error {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(code) }))
	defer srv.Close()
	c, _ := circleciclient.New(circleciclient.Config{Token: "t", BaseURL: srv.URL})
	_, err := c.GetProject(context.Background(), "giantswarm", "mcp-template")
	return err
}

type fakeGitHub struct {
	// noConfig: the default branch carries no .circleci/config.yml.
	noConfig bool
	// repo is the repository's webhooks and deploy keys; nil carries none.
	repo *fakeRepoState
}

// fakeRepoState is what a CircleCI follow leaves on a repository: its
// webhook and deploy key, and the deletes made.
type fakeRepoState struct {
	hooks        []*github.Hook
	keys         []*github.Key
	hooksRefused bool
	// keysRefused answers the deploy keys list with 403, as for a login
	// without the administration permission.
	keysRefused bool
	// deleteKeyRefused answers the deploy key delete with 403.
	deleteKeyRefused bool
	// failHookDelete answers the webhook delete with a 502.
	failHookDelete bool
	deleted        []string
}

// followed is the state of giantswarm/github as it was found.
func followed() *fakeRepoState {
	return &fakeRepoState{
		hooks: []*github.Hook{{ID: new(int64(720499358)), Active: new(true), Config: &github.HookConfig{URL: new("https://circleci.com/hooks/github")}}},
		keys:  []*github.Key{{ID: new(int64(172066078)), Title: new("CircleCI")}},
	}
}

func githubError(code int) error {
	return &github.ErrorResponse{Response: &http.Response{StatusCode: code, Request: &http.Request{Method: http.MethodGet, URL: &url.URL{Path: "/repos/giantswarm/github/hooks"}}}, Message: http.StatusText(code)}
}

func (g fakeGitHub) CircleCIHooks(context.Context, string, string) ([]*github.Hook, error) {
	if g.repo == nil {
		return nil, nil
	}
	if g.repo.hooksRefused {
		return nil, githubError(http.StatusNotFound)
	}
	return g.repo.hooks, nil
}

func (g fakeGitHub) DeleteHook(_ context.Context, _, _ string, id int64) error {
	if g.repo.failHookDelete {
		return githubError(http.StatusBadGateway)
	}
	g.repo.hooks = nil
	g.repo.deleted = append(g.repo.deleted, fmt.Sprintf("hook %d", id))
	return nil
}

func (g fakeGitHub) CircleCIDeployKeys(context.Context, string, string) ([]*github.Key, error) {
	if g.repo == nil {
		return nil, nil
	}
	if g.repo.keysRefused {
		return nil, githubError(http.StatusForbidden)
	}
	return g.repo.keys, nil
}

func (g fakeGitHub) DeleteKey(_ context.Context, _, _ string, id int64) error {
	if g.repo.deleteKeyRefused {
		return githubError(http.StatusForbidden)
	}
	g.repo.keys = nil
	g.repo.deleted = append(g.repo.deleted, fmt.Sprintf("key %d", id))
	return nil
}

func (fakeGitHub) Repository(context.Context, string, string) (int64, string, error) {
	return 42, "main", nil
}

func (g fakeGitHub) HasConfig(context.Context, string, string, string) (bool, error) {
	return !g.noConfig, nil
}

func (fakeGitHub) HasFile(context.Context, string, string, string, string) (bool, error) {
	return false, nil
}

func (fakeGitHub) TemplateContent(context.Context, string, string) (bool, error) {
	return false, nil
}

func (fakeGitHub) CommitSHA(_ context.Context, _, _, ref string) (string, error) {
	return "sha-" + ref, nil
}

func (fakeGitHub) Releases(context.Context, string, string) ([]*github.RepositoryRelease, error) {
	return nil, nil
}

func (fakeGitHub) LatestRelease(context.Context, string, string) (*github.RepositoryRelease, error) {
	return nil, nil
}

func (fakeGitHub) CircleCIStatuses(context.Context, string, string, string) ([]*github.RepoStatus, error) {
	// The default branch carries the App pipeline's status: a set-up in
	// place has nothing to run.
	return []*github.RepoStatus{{Context: new("ci/circleci: go-build"), State: new("success"), Creator: &github.User{Login: new("circleci-app[bot]")}}}, nil
}

func newRunner(ci *fakeCircleCI, out *bytes.Buffer) *runner {
	return newRunnerOn(fakeGitHub{}, ci, out)
}

func newRunnerOn(gh fakeGitHub, ci *fakeCircleCI, out *bytes.Buffer) *runner {
	return &runner{
		flag:   &flag{Wait: true, Timeout: time.Minute},
		stdout: out,
		stderr: out,
		open: func(context.Context, string, func(string)) (circleciapp.GitHub, circleciapp.CircleCI, error) {
			return gh, ci, nil
		},
		sleep: func(context.Context, time.Duration) error { return nil },
	}
}

func TestRun(t *testing.T) {
	t.Run("sets up, runs the default branch and waits green", func(t *testing.T) {
		var out bytes.Buffer
		ci := &fakeCircleCI{workflowStatus: "success"}
		require.NoError(t, newRunner(ci, &out).run(context.Background(), "mcp-template"))
		require.Equal(t, []string{"definition mcp-template-app", "trigger all-pushes", "run branch main"}, ci.writes)
		require.Contains(t, out.String(), "giantswarm/mcp-template: pipeline 1 (branch main) green")
	})
	t.Run("set up already: nothing to do", func(t *testing.T) {
		var out bytes.Buffer
		ci := &fakeCircleCI{setUp: true}
		require.NoError(t, newRunnerOn(fakeGitHub{repo: followed()}, ci, &out).run(context.Background(), "giantswarm/mcp-template"))
		require.Empty(t, ci.writes)
		require.Contains(t, out.String(), "set up already, nothing to do")
		require.Contains(t, out.String(), "the OAuth pipeline still builds through CircleCI's webhook")
	})
	t.Run("switching the auto-cancel on alone is a change that runs nothing", func(t *testing.T) {
		var out bytes.Buffer
		ci := &fakeCircleCI{setUp: true, autoCancelOff: true}
		require.NoError(t, newRunner(ci, &out).run(context.Background(), "mcp-template"))
		require.Empty(t, ci.writes)
		require.Contains(t, out.String(), "switched the project's auto-cancel of redundant workflows on")
		require.NotContains(t, out.String(), "nothing to do")
	})
	t.Run("a refused auto-cancel is a warning, not nothing to do", func(t *testing.T) {
		var out bytes.Buffer
		ci := &fakeCircleCI{setUp: true, autoCancelOff: true, refuseSettings: true}
		require.NoError(t, newRunner(ci, &out).run(context.Background(), "mcp-template"))
		require.Contains(t, out.String(), "could not switch the project's auto-cancel of redundant workflows on")
		require.NotContains(t, out.String(), "nothing to do")
	})
	t.Run("--migrate removes CircleCI's webhook, not the synthetic OAuth trigger", func(t *testing.T) {
		var out bytes.Buffer
		ci := &fakeCircleCI{setUp: true, workflowStatus: "success"}
		gh := fakeGitHub{repo: followed()}
		r := newRunnerOn(gh, ci, &out)
		r.flag.Migrate = true
		require.NoError(t, r.run(context.Background(), "giantswarm/mcp-template"))
		require.Equal(t, []string{"hook 720499358"}, gh.repo.deleted, "the deploy key stays")
		require.NotContains(t, ci.writes, "delete implicit")
		require.Contains(t, out.String(), "removed CircleCI's webhook 720499358")

		out.Reset()
		ci.writes = nil
		require.NoError(t, r.run(context.Background(), "giantswarm/mcp-template"))
		require.Equal(t, []string{"hook 720499358"}, gh.repo.deleted, "a second run removes nothing")
		require.NotContains(t, out.String(), "still builds")
	})
	t.Run("a red run fails the command, the pipeline stays", func(t *testing.T) {
		var out bytes.Buffer
		ci := &fakeCircleCI{workflowStatus: "failed"}
		err := newRunner(ci, &out).run(context.Background(), "mcp-template")
		require.Error(t, err)
		require.Contains(t, err.Error(), "pipeline 1 (branch main) red")
	})
	t.Run("a Read-only login asks for a login granting Write", func(t *testing.T) {
		var out bytes.Buffer
		err := newRunner(&fakeCircleCI{refuse: http.StatusForbidden}, &out).run(context.Background(), "mcp-template")
		var authErr *authstore.AuthRequiredError
		require.ErrorAs(t, err, &authErr)
		require.Contains(t, err.Error(), "grant Write access")
	})
	t.Run("a malformed argument", func(t *testing.T) {
		var out bytes.Buffer
		err := newRunner(&fakeCircleCI{}, &out).run(context.Background(), "giantswarm/a/b")
		require.Error(t, err)
	})
}

func (f *fakeCircleCI) GetProjectSettings(context.Context, string, string) (*circleciclient.ProjectSettings, error) {
	on, autoCancel := true, !f.autoCancelOff
	return &circleciclient.ProjectSettings{Advanced: circleciclient.AdvancedSettings{SetupWorkflows: &on, AutocancelBuilds: &autoCancel}}, nil
}

func (f *fakeCircleCI) UpdateProjectSettings(_ context.Context, _, _ string, s circleciclient.ProjectSettings) (*circleciclient.ProjectSettings, error) {
	if f.refuseSettings {
		return nil, apiError(http.StatusForbidden)
	}
	return &s, nil
}

func TestRunStop(t *testing.T) {
	stopping := func(gh fakeGitHub, ci *fakeCircleCI, out *bytes.Buffer) *runner {
		r := newRunnerOn(gh, ci, out)
		r.flag.Stop = true
		return r
	}
	t.Run("stops an OAuth follow on GitHub, and a second run finds nothing", func(t *testing.T) {
		var out bytes.Buffer
		ci := &fakeCircleCI{}
		gh := fakeGitHub{noConfig: true, repo: followed()}
		require.NoError(t, stopping(gh, ci, &out).run(context.Background(), "giantswarm/github"))
		require.Empty(t, ci.writes, "the synthetic OAuth trigger is never deleted")
		require.Equal(t, []string{"hook 720499358", "key 172066078"}, gh.repo.deleted)
		require.Contains(t, out.String(), "giantswarm/github: removed CircleCI's webhook 720499358 (https://circleci.com/hooks/github)")
		require.Contains(t, out.String(), "giantswarm/github: removed CircleCI's deploy key 172066078 (CircleCI)")
		require.Contains(t, out.String(), "giantswarm/github: stopped: CircleCI no longer builds it")

		out.Reset()
		require.NoError(t, stopping(gh, ci, &out).run(context.Background(), "giantswarm/github"))
		require.Contains(t, out.String(), "nothing to stop")
		require.Len(t, gh.repo.deleted, 2)
	})
	t.Run("unreadable deploy keys: the no-op claims only what was checked", func(t *testing.T) {
		var out bytes.Buffer
		ci := &fakeCircleCI{}
		state := followed()
		state.keysRefused = true
		gh := fakeGitHub{noConfig: true, repo: state}
		require.NoError(t, stopping(gh, ci, &out).run(context.Background(), "giantswarm/github"))
		require.Equal(t, []string{"hook 720499358"}, state.deleted)
		require.Contains(t, out.String(), "CircleCI's deploy key not removed: GitHub refused the deploy keys")

		out.Reset()
		require.NoError(t, stopping(gh, ci, &out).run(context.Background(), "giantswarm/github"))
		require.Contains(t, out.String(), "giantswarm/github: no enabled CircleCI trigger or webhook, nothing to stop; deploy keys not checked")
		require.NotContains(t, out.String(), "webhook or deploy key")
		require.NotContains(t, out.String(), "deploy key not removed", "a no-op warns of no key it never saw")
	})
	t.Run("a refused key delete on a no-op names the key as staying", func(t *testing.T) {
		var out bytes.Buffer
		ci := &fakeCircleCI{}
		state := followed()
		state.hooks = nil
		state.deleteKeyRefused = true
		gh := fakeGitHub{noConfig: true, repo: state}
		require.NoError(t, stopping(gh, ci, &out).run(context.Background(), "giantswarm/github"))
		require.Empty(t, state.deleted)
		require.Contains(t, out.String(), "CircleCI's deploy key not removed: GitHub refused deleting the deploy key 172066078")
		require.Contains(t, out.String(), "giantswarm/github: no enabled CircleCI trigger or webhook, nothing to stop; CircleCI's deploy key stays")
		require.NotContains(t, out.String(), "deploy keys not checked")
	})
	t.Run("deletes the App trigger and stops the OAuth follow", func(t *testing.T) {
		var out bytes.Buffer
		ci := &fakeCircleCI{setUp: true}
		gh := fakeGitHub{noConfig: true, repo: followed()}
		require.NoError(t, stopping(gh, ci, &out).run(context.Background(), "giantswarm/github"))
		require.Equal(t, []string{"delete on"}, ci.writes)
		require.Equal(t, []string{"hook 720499358", "key 172066078"}, gh.repo.deleted)
	})
	t.Run("refused webhooks refuse the stop", func(t *testing.T) {
		var out bytes.Buffer
		ci := &fakeCircleCI{setUp: true}
		state := followed()
		state.hooksRefused = true
		err := stopping(fakeGitHub{noConfig: true, repo: state}, ci, &out).run(context.Background(), "github")
		require.True(t, circleciapp.IsHooksRefused(err), "%v", err)
		require.Contains(t, err.Error(), "nothing was changed")
		require.Empty(t, ci.writes)
		require.Empty(t, state.deleted)
	})
	t.Run("nothing enabled: nothing to stop", func(t *testing.T) {
		var out bytes.Buffer
		ci := &fakeCircleCI{}
		require.NoError(t, stopping(fakeGitHub{noConfig: true}, ci, &out).run(context.Background(), "github"))
		require.Empty(t, ci.writes)
		require.Contains(t, out.String(), "no enabled CircleCI trigger, webhook or deploy key, nothing to stop")
	})
	t.Run("refuses a repository whose default branch carries the configuration", func(t *testing.T) {
		var out bytes.Buffer
		ci := &fakeCircleCI{setUp: true}
		err := stopping(fakeGitHub{}, ci, &out).run(context.Background(), "mcp-template")
		require.True(t, circleciapp.IsHasConfig(err), "%v", err)
		require.Empty(t, ci.writes)
	})
	t.Run("a Read-only login asks for a login granting Write", func(t *testing.T) {
		var out bytes.Buffer
		err := stopping(fakeGitHub{noConfig: true}, &fakeCircleCI{setUp: true, refuse: http.StatusForbidden}, &out).run(context.Background(), "github")
		var authErr *authstore.AuthRequiredError
		require.ErrorAs(t, err, &authErr)
		require.Contains(t, err.Error(), "refused to delete the trigger")
	})
	t.Run("a refused read asks for no other login", func(t *testing.T) {
		var out bytes.Buffer
		ci := &fakeCircleCI{setUp: true, refuseReads: http.StatusForbidden}
		err := stopping(fakeGitHub{noConfig: true}, ci, &out).run(context.Background(), "github")
		var authErr *authstore.AuthRequiredError
		require.False(t, errors.As(err, &authErr), "%v", err)
		require.Contains(t, err.Error(), "CircleCI refused to read the pipelines or triggers of giantswarm/github")
		require.Empty(t, ci.writes)
	})
	t.Run("a failure after a delete names what was deleted", func(t *testing.T) {
		var out bytes.Buffer
		ci := &fakeCircleCI{setUp: true}
		state := followed()
		state.failHookDelete = true
		err := stopping(fakeGitHub{noConfig: true, repo: state}, ci, &out).run(context.Background(), "github")
		require.Error(t, err)
		require.Equal(t, []string{"delete on"}, ci.writes)
		require.Contains(t, out.String(), "giantswarm/github: deleted the trigger on of the pipeline")
	})
	t.Run("excludes --migrate, --pending and the wait", func(t *testing.T) {
		for _, f := range []flag{
			{Stop: true, Migrate: true},
			{Stop: true, Pending: true},
			{Stop: true, WaitSet: true},
		} {
			f.Output = "text"
			r := &runner{flag: &f}
			args := []string{"github"}
			if f.Pending {
				args = nil
			}
			err := r.validate(args)
			require.True(t, IsInvalidArg(err), "%+v: %v", f, err)
			require.Contains(t, err.Error(), "--stop", "%+v", f)
		}
	})
}
