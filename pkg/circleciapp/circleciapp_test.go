package circleciapp

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/google/go-github/v93/github"
	"github.com/stretchr/testify/require"

	"github.com/giantswarm/devctl/v8/pkg/circleciclient"
)

func clientError(code int) error {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(code)
		_, _ = w.Write([]byte(`{"message":"Permission denied."}`))
	}))
	defer srv.Close()
	c, err := circleciclient.New(circleciclient.Config{Token: "t", BaseURL: srv.URL})
	if err != nil {
		panic(err)
	}
	_, err = c.GetProject(context.Background(), "giantswarm", "sample")
	return err
}

var repo = Repository{Owner: "giantswarm", Name: "sample", ID: 42}

// TestEnsureCreatesTheAppPipelineOnce: a project with the implicit OAuth
// definition alone gets <repo>-app with an all-pushes trigger, naming the
// repository by GitHub id; a second Ensure finds both and writes nothing.
func TestEnsureCreatesTheAppPipelineOnce(t *testing.T) {
	ci := newFake(oauthDef())
	result, err := Ensure(context.Background(), ci, &fakeGitHub{}, repo, false)
	require.NoError(t, err)
	require.True(t, result.CreatedDefinition)
	require.True(t, result.CreatedTrigger)
	require.Equal(t, []string{
		"create definition sample-app repo 42 file .circleci/config.yml",
		"create trigger all-pushes on created",
	}, ci.writes)

	ci.writes = nil
	again, err := Ensure(context.Background(), ci, &fakeGitHub{}, repo, false)
	require.NoError(t, err)
	require.False(t, again.Changed())
	require.Equal(t, "created", again.Definition.ID)
	require.Empty(t, ci.writes)
}

// TestEnsureReportsAndMigratesTheOAuthTrigger: an OAuth project building
// through CircleCI's webhook is reported; with migrate the webhook is
// removed on GitHub, not the synthetic OAuth trigger on CircleCI (which
// answers 404), the deploy key stays, and a second run finds nothing to
// report. The disabled App trigger counts as none.
func TestEnsureReportsAndMigratesTheOAuthTrigger(t *testing.T) {
	ci := newFake(oauthDef(), appDef())
	ci.triggers["oauth"] = []circleciclient.Trigger{{ID: "implicit"}}
	ci.triggers["app"] = []circleciclient.Trigger{{ID: "off", Disabled: true}}
	gh := &fakeGitHub{hooks: []*github.Hook{circleCIHook()}, keys: []*github.Key{circleCIKey()}}

	result, err := Ensure(context.Background(), ci, gh, repo, false)
	require.NoError(t, err)
	require.False(t, result.CreatedDefinition)
	require.True(t, result.CreatedTrigger)
	require.Equal(t, []string{"implicit"}, result.OAuthTriggers)
	require.Empty(t, gh.deleted)

	ci.writes = nil
	result, err = Ensure(context.Background(), ci, gh, repo, true)
	require.NoError(t, err)
	require.Equal(t, []int64{720499358}, result.DeletedOAuthHooks)
	require.True(t, result.Changed())
	require.Empty(t, ci.writes, "no trigger is deleted on CircleCI")
	require.Equal(t, []string{"hook 720499358"}, gh.deleted)
	require.Len(t, gh.keys, 1, "the deploy key stays")

	result, err = Ensure(context.Background(), ci, gh, repo, false)
	require.NoError(t, err)
	require.Empty(t, result.OAuthTriggers, "without its webhook the OAuth trigger builds nothing")
	require.False(t, result.Changed())
}

// TestEnsureMigrateWithRefusedWebhooks: GitHub refusing the webhooks does not
// fail the set-up; the result says why the OAuth pipeline still builds.
func TestEnsureMigrateWithRefusedWebhooks(t *testing.T) {
	ci := newFake(oauthDef(), appDef())
	ci.triggers["oauth"] = []circleciclient.Trigger{{ID: "implicit"}}
	gh := &fakeGitHub{hooksRefused: true}
	result, err := Ensure(context.Background(), ci, gh, repo, true)
	require.NoError(t, err)
	require.Contains(t, result.OAuthHooksUnremoved, "GitHub refused the repository's webhooks")
	require.Empty(t, result.DeletedOAuthHooks)

	result, err = Ensure(context.Background(), ci, gh, repo, false)
	require.NoError(t, err)
	require.Equal(t, []string{"implicit"}, result.OAuthTriggers, "unreadable webhooks leave the trigger to say it")
	require.Empty(t, result.OAuthHooksUnremoved, "nothing was to be removed without migrate")
}

// TestEnsureReadsNoWebhooksWithoutAnOAuthTrigger: without migrate and an
// enabled OAuth trigger, the webhooks are not read at all.
func TestEnsureReadsNoWebhooksWithoutAnOAuthTrigger(t *testing.T) {
	ci := newFake(oauthDef(), appDef())
	ci.triggers["app"] = []circleciclient.Trigger{{ID: "all-pushes"}}
	result, err := Ensure(context.Background(), ci, &fakeGitHub{hooksRefused: true}, repo, false)
	require.NoError(t, err)
	require.Empty(t, result.OAuthHooksUnremoved)
	require.Empty(t, result.OAuthTriggers)
}

// TestEnsureFollowsAMissingProject: CircleCI knows no project for a new
// repository, so Ensure follows it as the person, which creates the project,
// sets up the App pipeline and removes the webhook the follow registered,
// also without migrate; the follow's synthetic OAuth trigger is not deleted
// (CircleCI answers 404).
func TestEnsureFollowsAMissingProject(t *testing.T) {
	gh := &fakeGitHub{}
	ci := newFake()
	ci.noProject = true
	ci.followCreates = true
	ci.github = gh
	result, err := Ensure(context.Background(), ci, gh, repo, false)
	require.NoError(t, err)
	require.True(t, result.FollowedProject)
	require.True(t, result.Changed())
	require.True(t, result.CreatedDefinition)
	require.True(t, result.CreatedTrigger)
	require.Equal(t, []int64{720499358}, result.DeletedOAuthHooks)
	require.Empty(t, result.OAuthTriggers)
	require.Equal(t, []string{
		"follow giantswarm/sample",
		"create definition sample-app repo 42 file .circleci/config.yml",
		"create trigger all-pushes on created",
	}, ci.writes)
	require.Equal(t, []string{"hook 720499358"}, gh.deleted)

	// A second run finds the project and changes nothing.
	ci.writes = nil
	result, err = Ensure(context.Background(), ci, gh, repo, false)
	require.NoError(t, err)
	require.False(t, result.FollowedProject)
	require.False(t, result.Changed())
	require.Empty(t, ci.writes)
}

// TestEnsureRefusals: no project after the follow is IsProjectNotFound; a
// Read-only login is refused with CircleCI's 403 on the first write.
func TestEnsureRefusals(t *testing.T) {
	ci := &fakeCircleCI{noProject: true, triggers: map[string][]circleciclient.Trigger{}}
	_, err := Ensure(context.Background(), ci, &fakeGitHub{}, repo, false)
	require.True(t, IsProjectNotFound(err), "%v", err)
	require.Equal(t, []string{"follow giantswarm/sample"}, ci.writes)

	ci = &fakeCircleCI{noProject: true, forbidden: true}
	_, err = Ensure(context.Background(), ci, &fakeGitHub{}, repo, false)
	require.True(t, circleciclient.IsForbidden(err), "%v", err)

	ci = newFake()
	ci.forbidden = true
	_, err = Ensure(context.Background(), ci, &fakeGitHub{}, repo, false)
	require.True(t, circleciclient.IsForbidden(err), "%v", err)
}

// TestSetupRunsWhatWasNotBuilt: a new set-up runs the default branch and
// the latest release, whose commit carries only the branch build's statuses
// (its workflow started before the release); a set-up in place with a built
// release runs nothing.
func TestSetupRunsWhatWasNotBuilt(t *testing.T) {
	published := time.Date(2026, 11, 2, 11, 20, 53, 0, time.UTC)
	now := func() time.Time { return published.Add(time.Hour) }
	gh := &fakeGitHub{
		release: release("v0.1.0", published),
		statuses: []*github.RepoStatus{
			status("go-build", "success", "branch-build", published.Add(40*time.Second)),
			status("go-build", "pending", "branch-build", published.Add(-12*time.Second)),
		},
	}
	ci := newFake(oauthDef())
	report, err := Setup(context.Background(), ci, gh, "giantswarm", "sample", Options{Now: now, Wait: true, Waiter: Waiter{CircleCI: ci, Sleep: noSleep}})
	require.NoError(t, err)
	require.Len(t, report.Runs, 2)
	require.True(t, report.Green())
	require.Equal(t, "run created on tag v0.1.0", ci.writes[2], "the tag runs first")
	require.Equal(t, "run created on branch main", ci.writes[3])

	// The tag's own build, started after the release, counts as built, and
	// the branch carries the App pipeline's status: nothing runs.
	gh.built()
	gh.statuses = append([]*github.RepoStatus{status("go-build", "success", "tag-build", published.Add(70*time.Second)), status("setup", "pending", "tag-setup", published.Add(2*time.Second))}, gh.statuses...)
	ci.writes = nil
	report, err = Setup(context.Background(), ci, gh, "giantswarm", "sample", Options{Now: now})
	require.NoError(t, err)
	require.Empty(t, report.Runs)
	require.Empty(t, ci.writes)
}

// TestSetupLeavesAFreshTagToItsTrigger: a release published a minute ago on
// a pipeline whose trigger existed already is the trigger's to build; the
// same release with a trigger created now never reached a pipeline.
func TestSetupLeavesAFreshTagToItsTrigger(t *testing.T) {
	published := time.Date(2026, 11, 2, 12, 0, 0, 0, time.UTC)
	now := func() time.Time { return published.Add(time.Minute) }
	gh := (&fakeGitHub{release: release("v1.2.0", published)}).built()

	ci := newFake(appDef())
	ci.triggers["app"] = []circleciclient.Trigger{{ID: "on"}}
	report, err := Setup(context.Background(), ci, gh, "giantswarm", "sample", Options{Now: now})
	require.NoError(t, err)
	require.Empty(t, report.Runs)

	ci = newFake(appDef())
	report, err = Setup(context.Background(), ci, gh, "giantswarm", "sample", Options{Now: now})
	require.NoError(t, err)
	require.Len(t, report.Runs, 2)
	require.Equal(t, circleciclient.Ref{Tag: "v1.2.0"}, report.Runs[0].Ref)
}

// TestWaitFollowsTheSetupContinuation: the setup workflow's success alone
// does not settle a continuing pipeline; the build's workflows do, and a
// failed one is named.
func TestWaitFollowsTheSetupContinuation(t *testing.T) {
	setup := circleciclient.Workflow{Name: "setup", Status: "success", Tag: circleciclient.WorkflowTagSetup}
	ci := newFake()
	ci.reads = []pipelineRead{
		{state: "setup", workflows: []circleciclient.Workflow{{Name: "setup", Status: "running", Tag: circleciclient.WorkflowTagSetup}}},
		{state: "pending", workflows: []circleciclient.Workflow{setup}},
		{state: "created", workflows: []circleciclient.Workflow{setup, {Name: "build", Status: "running"}}},
		{state: "created", workflows: []circleciclient.Workflow{setup, {Name: "build", Status: "failed"}}},
	}
	outcome, err := Waiter{CircleCI: ci, Sleep: noSleep}.Wait(context.Background(), "pl1")
	require.NoError(t, err)
	require.False(t, outcome.Green)
	require.Equal(t, []string{"build (failed)"}, outcome.Failed)
	require.Equal(t, 4, ci.read)
}

// TestWaitTakesASetupOnlyRun: a continuation that creates no workflow (a
// branch every job's filter ignores) settles green after a few reads.
func TestWaitTakesASetupOnlyRun(t *testing.T) {
	ci := newFake()
	ci.reads = []pipelineRead{{state: "created", workflows: []circleciclient.Workflow{{Name: "setup", Status: "success", Tag: circleciclient.WorkflowTagSetup}}}}
	outcome, err := Waiter{CircleCI: ci, Sleep: noSleep}.Wait(context.Background(), "pl1")
	require.NoError(t, err)
	require.True(t, outcome.Green)
	require.Equal(t, setupOnlyReads, ci.read)
}

// TestWaitReturnsASetupApprovalHold: setup approvals settle the wait even
// before continuation, without another read or the setup-only grace period.
func TestWaitReturnsASetupApprovalHold(t *testing.T) {
	for _, state := range []string{"setup", "created"} {
		t.Run(state, func(t *testing.T) {
			ci := newFake()
			ci.reads = []pipelineRead{{state: state, workflows: []circleciclient.Workflow{
				{Name: "prepare", Status: "on_hold", Tag: circleciclient.WorkflowTagSetup},
			}}}
			sleeps := 0
			outcome, err := (Waiter{CircleCI: ci, Sleep: func(context.Context, time.Duration) error {
				sleeps++
				return context.DeadlineExceeded
			}}).Wait(context.Background(), "pl1")
			require.NoError(t, err)
			require.True(t, outcome.Green)
			require.Empty(t, outcome.Failed)
			require.Equal(t, []string{"prepare"}, outcome.OnHold)
			require.Equal(t, 1, ci.read)
			require.Zero(t, sleeps)
		})
	}
}

// TestSetupRefusesARepositoryWithoutConfig: no .circleci/config.yml on the
// default branch is IsNoConfig, before any write.
func TestSetupRefusesARepositoryWithoutConfig(t *testing.T) {
	ci := newFake(oauthDef())
	_, err := Setup(context.Background(), ci, &fakeGitHub{noConfig: true}, "giantswarm", "sample", Options{})
	require.True(t, IsNoConfig(err), "%v", err)
	require.Empty(t, ci.writes)
}

// TestEnsureSwitchesSetupWorkflowsOn: a project with setup workflows off has
// them switched on (the generated dynamic config needs them); a refused read
// is noted and does not fail the set-up.
func TestEnsureSwitchesSetupWorkflowsOn(t *testing.T) {
	ci := newFake(appDef())
	ci.triggers["app"] = []circleciclient.Trigger{{ID: "on"}}
	ci.setupWorkflows = false
	result, err := Ensure(context.Background(), ci, &fakeGitHub{}, repo, false)
	require.NoError(t, err)
	require.True(t, result.EnabledSetupWorkflows)
	require.True(t, result.Changed())
	require.Equal(t, []string{"setup workflows true"}, ci.writes)

	ci = newFake(appDef())
	ci.triggers["app"] = []circleciclient.Trigger{{ID: "on"}}
	ci.settingsRefused = true
	result, err = Ensure(context.Background(), ci, &fakeGitHub{}, repo, false)
	require.NoError(t, err)
	require.NotEmpty(t, result.SetupWorkflowsUnread)
	require.False(t, result.Changed())
}

// TestSetupSwitchesAutoCancelOn: a set-up in place with the auto-cancel off
// has it switched on, which starts no pipeline by itself; an opted-out
// repository keeps it. What stops the switch is a warning, and the rest of
// the set-up goes on.
func TestSetupSwitchesAutoCancelOn(t *testing.T) {
	const warning = "giantswarm/sample: left the project's auto-cancel of redundant workflows as it is"
	for name, tc := range map[string]struct {
		ci     func(*fakeCircleCI)
		gh     *fakeGitHub
		writes []string
		line   string
	}{
		"off": {
			gh:     (&fakeGitHub{}).built(),
			writes: []string{"auto-cancel true"},
			line:   "giantswarm/sample: switched the project's auto-cancel of redundant workflows on",
		},
		"off, the branch unbuilt": {
			gh:     &fakeGitHub{},
			writes: []string{"auto-cancel true", "run app on branch main"},
			line:   "giantswarm/sample: switched the project's auto-cancel of redundant workflows on",
		},
		"opted out": {
			gh: (&fakeGitHub{autoCancelOff: true}).built(),
		},
		"the team files unreadable": {
			ci:     func(ci *fakeCircleCI) { ci.setupWorkflows = false },
			gh:     (&fakeGitHub{teamFileErr: errors.New("GitHub 502")}).built(),
			writes: []string{"setup workflows true", "run app on branch main"},
			line:   warning + ": the team files could not be read for an opt-out (gen.ci.autoCancel): GitHub 502",
		},
		"the settings unreadable": {
			ci:     func(ci *fakeCircleCI) { ci.settingsRefused = true },
			gh:     &fakeGitHub{},
			writes: []string{"run app on branch main"},
			line:   warning + ": CircleCI refused the project settings",
		},
		"the write refused": {
			ci:     func(ci *fakeCircleCI) { ci.settingsReadOnly = true },
			gh:     &fakeGitHub{},
			writes: []string{"run app on branch main"},
			line:   warning + ": CircleCI refused the project settings",
		},
	} {
		t.Run(name, func(t *testing.T) {
			ci := newFake(appDef())
			ci.triggers["app"] = []circleciclient.Trigger{{ID: "on"}}
			ci.autoCancel = false
			if tc.ci != nil {
				tc.ci(ci)
			}
			var out strings.Builder
			_, err := Setup(context.Background(), ci, tc.gh, "giantswarm", "sample", Options{Progress: func(format string, args ...any) { fmt.Fprintf(&out, format+"\n", args...) }})
			require.NoError(t, err)
			require.Equal(t, tc.writes, ci.writes)
			if tc.line == "" {
				require.NotContains(t, out.String(), "auto-cancel")
				return
			}
			require.Contains(t, out.String(), tc.line)
		})
	}
}

// TestEnsureRemovesTheFollowsWebhookWithoutTheAutoCancel: only the run that
// followed the repository removes the webhook of its follow, so a failed write
// of the auto-cancel must not end it.
func TestEnsureRemovesTheFollowsWebhookWithoutTheAutoCancel(t *testing.T) {
	gh := &fakeGitHub{}
	ci := newFake()
	ci.noProject, ci.followCreates, ci.github = true, true, gh
	ci.autoCancel, ci.failAutoCancel = false, true

	result, err := Ensure(context.Background(), ci, gh, repo, false)

	require.NoError(t, err)
	require.Equal(t, []string{"hook 720499358"}, gh.deleted)
	require.False(t, result.EnabledAutoCancel)
	require.NotEmpty(t, result.AutoCancelUnset)
}

// TestSetupOutlivesASlowTeamFile: team files that do not answer cost the
// auto-cancel, not the rest of a set-up running against a deadline, as the
// automatic pass does.
func TestSetupOutlivesASlowTeamFile(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
		defer cancel()
		ci := newFake(appDef())
		ci.setupWorkflows, ci.autoCancel = false, false

		report, err := Setup(ctx, ci, &fakeGitHub{teamFileHangs: true}, "giantswarm", "sample", Options{})

		require.NoError(t, err)
		require.NoError(t, ctx.Err(), "the lookup left time for the rest")
		require.Equal(t, []string{"create trigger all-pushes on app", "setup workflows true", "run app on branch main"}, ci.writes)
		require.NotEmpty(t, report.Result.AutoCancelUnset)
	})
}

// TestWaitEndsOnHoldAndOnEmptyPipelines: a workflow waiting for an approval
// and one not run end the wait; a settled pipeline without any workflow ends
// it green after a few reads.
func TestWaitEndsOnHoldAndOnEmptyPipelines(t *testing.T) {
	ci := newFake()
	ci.reads = []pipelineRead{{state: "created", workflows: []circleciclient.Workflow{
		{Name: "build", Status: "success"}, {Name: "deploy", Status: "on_hold"}, {Name: "nightly", Status: "not_run"},
	}}}
	outcome, err := Waiter{CircleCI: ci, Sleep: noSleep}.Wait(context.Background(), "pl1")
	require.NoError(t, err)
	require.True(t, outcome.Green)
	require.Equal(t, []string{"deploy"}, outcome.OnHold)

	ci = newFake()
	ci.reads = []pipelineRead{{state: "created"}}
	outcome, err = Waiter{CircleCI: ci, Sleep: noSleep}.Wait(context.Background(), "pl1")
	require.NoError(t, err)
	require.True(t, outcome.Green)
	require.Equal(t, setupOnlyReads, ci.read)
}

// TestEnsurePrefersTheTriggeredAppDefinition: a dormant App definition
// listed before the triggered one gets no trigger; the triggered one is the
// pipeline, and nothing is written.
func TestEnsurePrefersTheTriggeredAppDefinition(t *testing.T) {
	dormant := circleciclient.AppDefinition("sample-old", "", "42")
	dormant.ID = "dormant"
	ci := newFake(oauthDef(), dormant, appDef())
	ci.triggers["app"] = []circleciclient.Trigger{{ID: "on"}}
	result, err := Ensure(context.Background(), ci, &fakeGitHub{}, repo, false)
	require.NoError(t, err)
	require.Equal(t, "app", result.Definition.ID)
	require.False(t, result.Changed())
	require.Empty(t, ci.writes)
}

// TestEnsureTriggersTheCheckoutRepository: the trigger watches the
// repository the definition checks out, not the one its configuration comes
// from.
func TestEnsureTriggersTheCheckoutRepository(t *testing.T) {
	d := circleciclient.AppDefinition("sample-app", "", "42")
	d.ID = "app"
	d.ConfigSource.Repo.ExternalID = "7" // a shared configuration repository
	ci := newFake(d)
	_, err := Ensure(context.Background(), ci, &fakeGitHub{}, repo, false)
	require.NoError(t, err)
	require.Equal(t, "42", ci.triggers["app"][0].EventSource.Repo.ExternalID)
}

// TestSetupRunsFlowReleasesOnly: a latest release outside the vX.Y.Z flow is
// not run; a multi-image repository runs the newest unbuilt release of every
// image line.
func TestSetupRunsFlowReleasesOnly(t *testing.T) {
	published := time.Date(2026, 11, 2, 12, 0, 0, 0, time.UTC)
	now := func() time.Time { return published.Add(time.Hour) }
	ci := newFake(appDef())
	ci.triggers["app"] = []circleciclient.Trigger{{ID: "on"}}
	report, err := Setup(context.Background(), ci, (&fakeGitHub{release: release("base/0.1", published)}).built(), "giantswarm", "sample", Options{Now: now})
	require.NoError(t, err)
	require.Empty(t, report.Runs)

	gh := (&fakeGitHub{
		release:  release("b/v0.2.0", published),
		releases: []*github.RepositoryRelease{release("b/v0.2.0", published), release("a/v0.1.1", published), release("a/v0.1.0", published.Add(-time.Hour))},
	}).built()
	report, err = Setup(context.Background(), ci, gh, "giantswarm", "sample", Options{Now: now})
	require.NoError(t, err)
	require.Len(t, report.Runs, 2)
	require.Equal(t, circleciclient.Ref{Tag: "a/v0.1.1"}, report.Runs[0].Ref)
	require.Equal(t, circleciclient.Ref{Tag: "b/v0.2.0"}, report.Runs[1].Ref)
}

// TestSetupRunsAnUnbuiltBranch: a set-up in place whose default branch
// carries no App status (a pipeline made by hand, a run that failed after the
// set-up) runs the branch, so "nothing to do" never leaves it unbuilt.
func TestSetupRunsAnUnbuiltBranch(t *testing.T) {
	ci := newFake(appDef())
	ci.triggers["app"] = []circleciclient.Trigger{{ID: "on"}}
	report, err := Setup(context.Background(), ci, &fakeGitHub{}, "giantswarm", "sample", Options{})
	require.NoError(t, err)
	require.Len(t, report.Runs, 1)
	require.Equal(t, circleciclient.Ref{Branch: "main"}, report.Runs[0].Ref)
}

// TestSetupNeverRebuildsAnOAuthBuiltTag: a tag whose OAuth status links a
// job of the tag's own pipeline reads built, so the App pipeline does not
// publish it again; so does one whose OAuth job CircleCI does not show, as
// nothing tells it was not built.
func TestSetupNeverRebuildsAnOAuthBuiltTag(t *testing.T) {
	published := time.Date(2026, 11, 2, 12, 0, 0, 0, time.UTC)
	opts := Options{Now: func() time.Time { return published.Add(time.Hour) }}
	branchJob := oauthWorkflowStatus("go-build", "success", "alice", "wf-branch", published.Add(2*time.Minute))
	for name, tc := range map[string]struct {
		jobs     map[int64]string
		statuses []*github.RepoStatus
	}{
		"the tag's job": {jobs: map[int64]string{7: "v1.0.0"}, statuses: []*github.RepoStatus{oauthStatus("go-build", "success", "alice", 7, published.Add(time.Minute))}},
		"an unseen job": {jobs: map[int64]string{}, statuses: []*github.RepoStatus{oauthStatus("go-build", "success", "alice", 7, published.Add(time.Minute))}},
		"no job URL": {statuses: []*github.RepoStatus{func() *github.RepoStatus {
			st := oauthStatus("go-build", "success", "alice", 7, published.Add(time.Minute))
			st.TargetURL = nil
			return st
		}()}},
		"a later branch job": {jobs: map[int64]string{7: "v1.0.0"}, statuses: []*github.RepoStatus{branchJob, oauthStatus("go-build", "success", "alice", 7, published.Add(time.Minute))}},
	} {
		t.Run(name, func(t *testing.T) {
			gh := (&fakeGitHub{release: release("v1.0.0", published), statuses: tc.statuses}).built()
			ci := newFake(appDef())
			ci.triggers["app"] = []circleciclient.Trigger{{ID: "on"}}
			ci.oauthJobs = tc.jobs
			ci.oauthWorkflows = map[string]string{"wf-branch": ""}
			report, err := Setup(context.Background(), ci, gh, "giantswarm", "sample", opts)
			require.NoError(t, err)
			require.Empty(t, report.Runs)
		})
	}
}

// TestSetupBuildsATagAfterFollowingTheProject: the follow builds the default
// branch on the OAuth pipeline, and a first release shares that commit, so
// its OAuth statuses land on the tag after the release. Their job ran in the
// branch's pipeline, not the tag's: the tag runs, in the run that followed
// and in a rerun after that run failed before running it.
func TestSetupBuildsATagAfterFollowingTheProject(t *testing.T) {
	published := time.Date(2026, 11, 2, 12, 0, 0, 0, time.UTC)
	for name, st := range map[string]*github.RepoStatus{
		// The form a follow posts, seen live: the job by workflow.
		"workflow URL": oauthWorkflowStatus("setup", "failure", "alice", "wf1", published.Add(time.Minute)),
		"job URL":      oauthStatus("setup", "failure", "alice", 1, published.Add(time.Minute)),
	} {
		t.Run(name, func(t *testing.T) {
			gh := &fakeGitHub{
				release:  release("v0.1.0", published),
				statuses: []*github.RepoStatus{st},
				shas:     map[string]string{"main": "scaffold", "v0.1.0": "scaffold"},
			}
			ci := newFake()
			ci.noProject = true
			ci.followCreates = true
			ci.oauthJobs = map[int64]string{1: ""}
			ci.oauthWorkflows = map[string]string{"wf1": ""}
			opts := Options{Now: func() time.Time { return published.Add(time.Hour) }}
			report, err := Setup(context.Background(), ci, gh, "giantswarm", "sample", opts)
			require.NoError(t, err)
			require.True(t, report.Result.FollowedProject)
			require.Len(t, report.Runs, 1)
			require.Equal(t, circleciclient.Ref{Tag: "v0.1.0"}, report.Runs[0].Ref)

			// The rerun finds the project the follow created.
			report, err = Setup(context.Background(), ci, gh, "giantswarm", "sample", opts)
			require.NoError(t, err)
			require.False(t, report.Result.FollowedProject)
			require.NotEmpty(t, report.Runs)
			require.Equal(t, circleciclient.Ref{Tag: "v0.1.0"}, report.Runs[0].Ref)
		})
	}
}

// TestSetupSkipsTheBranchOnTheTagsCommit: a new repository's first tag is
// its branch's head, the scaffold commit; the tag run builds it, and no
// branch run posts the same contexts after it.
func TestSetupSkipsTheBranchOnTheTagsCommit(t *testing.T) {
	published := time.Date(2026, 11, 2, 12, 0, 0, 0, time.UTC)
	gh := &fakeGitHub{release: release("v0.1.0", published), shas: map[string]string{"main": "scaffold", "v0.1.0": "scaffold"}}
	ci := newFake(oauthDef())
	report, err := Setup(context.Background(), ci, gh, "giantswarm", "sample", Options{Now: func() time.Time { return published.Add(time.Hour) }})
	require.NoError(t, err)
	require.Len(t, report.Runs, 1)
	require.Equal(t, circleciclient.Ref{Tag: "v0.1.0"}, report.Runs[0].Ref)
}

// TestWaitRetriesFailedReads: a CircleCI hiccup is read again; three
// failures in a row end the wait.
func TestWaitRetriesFailedReads(t *testing.T) {
	ci := newFake()
	ci.failReads = 2
	outcome, err := Waiter{CircleCI: ci, Sleep: noSleep}.Wait(context.Background(), "pl1")
	require.NoError(t, err)
	require.True(t, outcome.Green)

	ci = newFake()
	ci.failReads = readFailures
	_, err = Waiter{CircleCI: ci, Sleep: noSleep}.Wait(context.Background(), "pl1")
	require.Error(t, err)
}
