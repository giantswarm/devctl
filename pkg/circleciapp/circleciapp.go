// Package circleciapp sets a repository up on a CircleCI GitHub App
// pipeline, as the person running devctl: a pipeline definition reading
// .circleci/config.yml through the CircleCI GitHub App, an all-pushes
// trigger on it, and optionally the OAuth pipeline's triggers deleted.
//
// CircleCI has no service accounts, so the writes are the person's, with
// their devctl CircleCI login (granted Write). Afterwards nobody is
// load-bearing: checkout, events and statuses go through the App's
// installation, and the pipeline keeps building when its creator leaves.
// That is what an OAuth follow cannot do, whose builds run through the
// follower's GitHub grant.
package circleciapp

import (
	"context"
	"fmt"
	"slices"
	"strconv"
	"time"

	"github.com/giantswarm/microerror"
	"github.com/google/go-github/v93/github"

	"github.com/giantswarm/devctl/v8/pkg/circleciclient"
)

// CircleCI is what Ensure and Wait ask of CircleCI, as the person.
type CircleCI interface {
	GetProject(ctx context.Context, org, repo string) (*circleciclient.Project, error)
	Follow(ctx context.Context, org, repo string) error
	ListPipelineDefinitions(ctx context.Context, projectID string) ([]circleciclient.PipelineDefinition, error)
	CreatePipelineDefinition(ctx context.Context, projectID string, def circleciclient.PipelineDefinition) (*circleciclient.PipelineDefinition, error)
	ListTriggers(ctx context.Context, projectID, definitionID string) ([]circleciclient.Trigger, error)
	CreateTrigger(ctx context.Context, projectID, definitionID string, trigger circleciclient.Trigger) (*circleciclient.Trigger, error)
	DeleteTrigger(ctx context.Context, projectID, triggerID string) error
	RunPipeline(ctx context.Context, org, repo, definitionID string, ref circleciclient.Ref) (*circleciclient.Pipeline, error)
	GetPipeline(ctx context.Context, id string) (*circleciclient.PipelineDetail, error)
	GetWorkflow(ctx context.Context, id string) (*circleciclient.WorkflowDetail, error)
	GetProjectJob(ctx context.Context, org, repo string, number int64) (*circleciclient.ProjectJob, error)
	GetProjectSettings(ctx context.Context, org, repo string) (*circleciclient.ProjectSettings, error)
	UpdateProjectSettings(ctx context.Context, org, repo string, settings circleciclient.ProjectSettings) (*circleciclient.ProjectSettings, error)
	ListPipelineWorkflows(ctx context.Context, pipelineID string) ([]circleciclient.Workflow, error)
}

// Repository is the GitHub repository to set up: its owner and name, and
// GitHub's id of it, which CircleCI names the repository by.
type Repository struct {
	Owner, Name string
	ID          int64
}

// Slug is owner/name.
func (r Repository) Slug() string { return r.Owner + "/" + r.Name }

// DefinitionName is the name of the GitHub App pipeline Ensure creates,
// <repository>-app: what the CircleCI UI suggests, and what the pipelines
// set up by hand on 2026-10-22 and 2026-11-02 are named.
func DefinitionName(repo string) string { return repo + "-app" }

// Result is what Ensure found and did.
type Result struct {
	ProjectID string
	// FollowedProject says Ensure followed the repository as the person,
	// because CircleCI knew no project for it.
	FollowedProject bool
	// Definition is the GitHub App pipeline, found or created.
	Definition circleciclient.PipelineDefinition
	// CreatedDefinition and CreatedTrigger say Ensure created them.
	CreatedDefinition, CreatedTrigger bool
	// OAuthTriggers are the enabled triggers of the OAuth pipeline left in
	// place (without migrate) while CircleCI's webhook is on the repository:
	// every push builds on both pipelines.
	OAuthTriggers []string
	// DeletedOAuthHooks are CircleCI's webhooks (reconcile.IsCircleCIHook)
	// Ensure removed, with migrate or after its own follow: the OAuth
	// pipeline builds through them.
	DeletedOAuthHooks []int64
	// OAuthHooksUnremoved is why CircleCI's webhook could not be read or
	// removed, empty when it was or nothing was to remove: GitHub may refuse
	// the person the repository's webhooks. The set-up stands; the OAuth
	// pipeline builds beside it until a repository admin removes the hook.
	OAuthHooksUnremoved string
	// EnabledSetupWorkflows says Ensure switched the project's setup
	// workflows on.
	EnabledSetupWorkflows bool
	// SetupWorkflowsUnread is why the setting could not be read or written,
	// empty when it was: CircleCI may refuse the person its project
	// settings, and a project created since late 2023 has them on anyway.
	SetupWorkflowsUnread string
	// EnabledAutoCancel says Ensure switched the project's auto-cancel of
	// redundant workflows on.
	EnabledAutoCancel bool
	// AutoCancelUnset is why the auto-cancel could not be read or switched
	// on, empty when it was, or was not to be: CircleCI refused the person the
	// project settings or failed the write, or the team file that may opt the
	// repository out could not be read.
	AutoCancelUnset string
}

// Changed says Ensure wrote anything.
func (r *Result) Changed() bool {
	return r.ChangedPipeline() || r.EnabledAutoCancel
}

// ChangedPipeline says Ensure wrote anything that decides whether or how the
// repository builds, so that the default branch needs a run. The auto-cancel
// decides neither.
func (r *Result) ChangedPipeline() bool {
	return r.FollowedProject || r.CreatedDefinition || r.CreatedTrigger || len(r.DeletedOAuthHooks) > 0 || r.EnabledSetupWorkflows
}

// AutoCancelWarning is the line that says why the auto-cancel of slug was not
// switched on, empty when there is nothing to warn of.
func (r *Result) AutoCancelWarning(slug string) string {
	if r.AutoCancelUnset == "" {
		return ""
	}
	return fmt.Sprintf("%s: left the project's auto-cancel of redundant workflows as it is: %s", slug, r.AutoCancelUnset)
}

// Ensure makes repo build on a GitHub App pipeline, idempotently: it finds
// the project's GitHub App definition that checks out repo through the App,
// or creates DefinitionName(repo), and
// gives it an all-pushes trigger unless it has an enabled trigger already.
// With migrate the OAuth pipeline is stopped after, so a push builds once,
// on the App: CircleCI's webhook is removed from the repository (an OAuth
// project builds through it; the trigger CircleCI's API lists for the
// implicit OAuth definition is synthetic and cannot be deleted). The OAuth
// definition itself is CircleCI's and stays, and so does CircleCI's deploy
// key, which builds nothing without the webhook. The project's setup workflows, which the generated dynamic
// configuration needs, are switched on when they are off; CircleCI refusing
// the person the settings (403) is noted in the result, not an error. The
// project's auto-cancel of redundant workflows is switched on with them,
// unless the repository's team-file entry opts out (gen.ci.autoCancel: false);
// a team file that cannot be read leaves it alone and is noted too. A login
// that granted Read access only is refused with circleciclient.IsForbidden on
// the first write.
//
// CircleCI creates no project for a new organization repository on its own,
// although its GitHub App is installed on all of them. When it knows none,
// Ensure follows the repository as the person, which creates the project,
// and removes the webhook that the follow registered, as with migrate:
// nothing else builds through it yet. GitHub refusing the person the
// webhooks is noted in the result, not an error.
func Ensure(ctx context.Context, ci CircleCI, gh GitHub, repo Repository, migrate bool) (*Result, error) {
	followed := false
	project, err := ci.GetProject(ctx, repo.Owner, repo.Name)
	if circleciclient.IsNotFound(err) {
		if err := ci.Follow(ctx, repo.Owner, repo.Name); err != nil {
			return nil, microerror.Mask(err)
		}
		followed = true
		migrate = true
		project, err = ci.GetProject(ctx, repo.Owner, repo.Name)
	}
	switch {
	case circleciclient.IsNotFound(err):
		return nil, microerror.Maskf(projectNotFoundError, "CircleCI knows no project %s, also after following it as you", repo.Slug())
	case err != nil:
		return nil, microerror.Mask(err)
	}
	result := &Result{ProjectID: project.ID, FollowedProject: followed}
	defs, err := ci.ListPipelineDefinitions(ctx, project.ID)
	if err != nil {
		return nil, microerror.Mask(err)
	}
	// The App definition that is triggered already is the pipeline, as the
	// reconciler's circleci step reads it; an untriggered one is taken only
	// when none is, so a dormant definition never gets a second trigger.
	var app, dormant *circleciclient.PipelineDefinition
	var oauth []circleciclient.PipelineDefinition
	repoID := strconv.FormatInt(repo.ID, 10)
	triggered := map[string]bool{}
	for i, d := range defs {
		if !d.GitHubApp() {
			oauth = append(oauth, d)
			continue
		}
		// A project may also have App pipelines for another checkout.
		// They cannot replace this repository's OAuth pipeline. Shared
		// configuration is fine: only the checkout must name repo.
		if d.CheckoutSource.Provider != circleciclient.ProviderGitHubApp || d.CheckoutSource.Repo.ExternalID != repoID {
			continue
		}
		triggers, err := ci.ListTriggers(ctx, project.ID, d.ID)
		if err != nil {
			return nil, microerror.Mask(err)
		}
		triggered[d.ID] = hasEnabled(triggers)
		switch {
		case triggered[d.ID] && app == nil:
			app = &defs[i]
		case !triggered[d.ID] && dormant == nil:
			dormant = &defs[i]
		}
	}
	if app == nil {
		app = dormant
	}
	if app == nil {
		def := circleciclient.AppDefinition(DefinitionName(repo.Name), "GitHub App pipeline, created by devctl repo follow-circleci", repoID)
		app, err = ci.CreatePipelineDefinition(ctx, project.ID, def)
		if err != nil {
			return nil, microerror.Mask(err)
		}
		result.CreatedDefinition = true
	}
	result.Definition = *app

	if !triggered[app.ID] {
		// The trigger watches the repository the pipeline checks out: a
		// definition reading its configuration from another repository
		// still builds this one.
		repoID := app.CheckoutSource.Repo.ExternalID
		if repoID == "" {
			repoID = strconv.FormatInt(repo.ID, 10)
		}
		if _, err := ci.CreateTrigger(ctx, project.ID, app.ID, circleciclient.AllPushesTrigger(repoID)); err != nil {
			return nil, microerror.Mask(err)
		}
		result.CreatedTrigger = true
	}

	if err := ensureSettings(ctx, ci, gh, repo, result); err != nil {
		return nil, microerror.Mask(err)
	}

	if len(oauth) > 0 {
		if err := stopOAuth(ctx, ci, gh, repo, project.ID, oauth, migrate, result); err != nil {
			return nil, microerror.Mask(err)
		}
	}
	return result, nil
}

// stopOAuth is Ensure's part on the OAuth pipeline: with migrate CircleCI's
// webhooks are removed, without it the OAuth triggers are reported while a
// webhook is active (or the webhooks cannot be read).
func stopOAuth(ctx context.Context, ci CircleCI, gh GitHub, repo Repository, projectID string, oauth []circleciclient.PipelineDefinition, migrate bool, result *Result) error {
	var enabled []string
	for _, d := range oauth {
		triggers, err := ci.ListTriggers(ctx, projectID, d.ID)
		if err != nil {
			return microerror.Mask(err)
		}
		for _, t := range triggers {
			if !t.Disabled {
				enabled = append(enabled, t.ID)
			}
		}
	}
	if !migrate && len(enabled) == 0 {
		return nil // nothing to report, nothing to remove
	}
	hooks, err := gh.CircleCIHooks(ctx, repo.Owner, repo.Name)
	switch {
	case IsGitHubRefused(err) && !migrate:
		// Unreadable webhooks leave the trigger to say it builds.
		result.OAuthTriggers = enabled
		return nil
	case IsGitHubRefused(err):
		result.OAuthHooksUnremoved = "GitHub refused the repository's webhooks: " + err.Error()
		return nil
	case err != nil:
		return microerror.Mask(fmt.Errorf("reading the webhooks of %s: %w", repo.Slug(), err))
	}
	if !migrate {
		if slices.ContainsFunc(hooks, func(h *github.Hook) bool { return h.GetActive() }) {
			result.OAuthTriggers = enabled
		}
		return nil
	}
	for _, h := range hooks {
		err := gh.DeleteHook(ctx, repo.Owner, repo.Name, h.GetID())
		switch {
		case IsGitHubRefused(err):
			result.OAuthHooksUnremoved = fmt.Sprintf("GitHub refused deleting the webhook %d: %v", h.GetID(), err)
			return nil
		case err != nil:
			return microerror.Mask(fmt.Errorf("deleting the webhook %d of %s: %w", h.GetID(), repo.Slug(), err))
		}
		result.DeletedOAuthHooks = append(result.DeletedOAuthHooks, h.GetID())
	}
	return nil
}

// ensureSettings switches the project's setup workflows and its auto-cancel of
// redundant workflows on when they are off, and changes no other setting. A
// refusal (403, or 404 for settings the person may not see) is noted in
// result.SetupWorkflowsUnread and result.AutoCancelUnset.
func ensureSettings(ctx context.Context, ci CircleCI, gh GitHub, repo Repository, result *Result) error {
	settings, err := ci.GetProjectSettings(ctx, repo.Owner, repo.Name)
	switch {
	case circleciclient.IsForbidden(err) || circleciclient.IsNotFound(err):
		result.SetupWorkflowsUnread = err.Error()
		result.AutoCancelUnset = "CircleCI refused the project settings: " + err.Error()
		return nil
	case err != nil:
		return microerror.Mask(err)
	}
	if sw := settings.Advanced.SetupWorkflows; sw == nil || !*sw {
		on := true
		_, err = ci.UpdateProjectSettings(ctx, repo.Owner, repo.Name, circleciclient.ProjectSettings{Advanced: circleciclient.AdvancedSettings{SetupWorkflows: &on}})
		switch {
		case circleciclient.IsForbidden(err) || circleciclient.IsNotFound(err):
			result.SetupWorkflowsUnread = err.Error()
		case err != nil:
			return microerror.Mask(err)
		default:
			result.EnabledSetupWorkflows = true
		}
	}
	if ac := settings.Advanced.AutocancelBuilds; ac == nil || !*ac {
		enableAutoCancel(ctx, ci, gh, repo, result)
	}
	return nil
}

// optOutTimeout bounds the read of the team files, one request per team: the
// automatic pass has 20 seconds for everything.
const optOutTimeout = 5 * time.Second

// enableAutoCancel switches the auto-cancel on unless the repository opts out.
// The builds need none of it, so whatever stops it is noted in
// result.AutoCancelUnset and the set-up goes on: a run that ended here would
// leave the webhook of its own follow, which no later run removes.
func enableAutoCancel(ctx context.Context, ci CircleCI, gh GitHub, repo Repository, result *Result) {
	readCtx, cancel := context.WithTimeout(ctx, optOutTimeout)
	defer cancel()
	wanted, err := gh.AutoCancel(readCtx, repo.Owner, repo.Name)
	if err != nil {
		result.AutoCancelUnset = "the team files could not be read for an opt-out (gen.ci.autoCancel): " + err.Error()
		return
	}
	if !wanted {
		return
	}
	on := true
	_, err = ci.UpdateProjectSettings(ctx, repo.Owner, repo.Name, circleciclient.ProjectSettings{Advanced: circleciclient.AdvancedSettings{AutocancelBuilds: &on}})
	switch {
	case circleciclient.IsForbidden(err) || circleciclient.IsNotFound(err):
		result.AutoCancelUnset = "CircleCI refused the project settings: " + err.Error()
	case err != nil:
		result.AutoCancelUnset = "writing the project settings failed: " + err.Error()
	default:
		result.EnabledAutoCancel = true
	}
}

func hasEnabled(triggers []circleciclient.Trigger) bool {
	for _, t := range triggers {
		if !t.Disabled {
			return true
		}
	}
	return false
}

// Outcome is how a pipeline Wait followed ended.
type Outcome struct {
	Pipeline circleciclient.Pipeline
	// Green says every workflow succeeded; Failed names the ones that did
	// not, with their status.
	Green  bool
	Failed []string
	// OnHold names the workflows waiting for an approval: settled as far as
	// the wait goes, a person approves them in the CircleCI UI.
	OnHold []string
}

// Waiter follows one pipeline until it settles.
type Waiter struct {
	CircleCI CircleCI
	// Sleep waits between reads; Interval is how long.
	Sleep    func(ctx context.Context, d time.Duration) error
	Interval time.Duration
}

// setupOnlyReads is how many reads in a row a settled pipeline that lists its
// setup workflow alone must answer so before Wait takes it as finished: a
// continuation may create no workflow (a branch every job's filter
// ignores), and CircleCI's listing may lag behind the ones it created.
const setupOnlyReads = 3

// Wait reads the pipeline of id until its workflows are finished: a setup
// pipeline first runs its setup workflow, then the continuation creates the
// workflows that carry the build. The newest run of every workflow name
// counts. The caller's context bounds the wait.
func (w Waiter) Wait(ctx context.Context, id string) (*Outcome, error) {
	setupOnly, failedReads := 0, 0
	for {
		p, workflows, err := w.read(ctx, id)
		if err != nil {
			// A CircleCI hiccup (a 5xx, a rate limit) is read again; only
			// readFailures in a row, or the context ending, end the wait.
			if failedReads++; failedReads >= readFailures || ctx.Err() != nil {
				return nil, microerror.Mask(err)
			}
			if err := w.Sleep(ctx, w.Interval); err != nil {
				return nil, microerror.Mask(err)
			}
			continue
		}
		failedReads = 0
		if p.State == "errored" {
			return &Outcome{Pipeline: p.Pipeline, Failed: []string{"pipeline (errored: its configuration did not compile)"}}, nil
		}
		workflows = circleciclient.NewestWorkflows(workflows)
		outcome := finished(p.Pipeline, workflows)
		switch {
		case len(workflows) == 0 && !circleciclient.PipelineContinuing(p.State):
			// A settled pipeline without a workflow: its filters run
			// nothing on this ref, or the listing lags behind.
			if setupOnly++; setupOnly >= setupOnlyReads {
				return &Outcome{Pipeline: p.Pipeline, Green: true}, nil
			}
		case outcome == nil:
			setupOnly = 0
		case len(outcome.OnHold) > 0:
			// An approval can precede continuation in the setup workflow.
			// Nothing can continue until the approval is given.
			return outcome, nil
		case outcome.Green && circleciclient.SetupOnly(workflows):
			if circleciclient.PipelineContinuing(p.State) {
				setupOnly = 0
				break
			}
			if setupOnly++; setupOnly >= setupOnlyReads {
				return outcome, nil
			}
		default:
			return outcome, nil
		}
		if err := w.Sleep(ctx, w.Interval); err != nil {
			return nil, microerror.Mask(err)
		}
	}
}

// The workflow states that end the wait without a verdict of their own: a
// workflow waiting for an approval, and one CircleCI did not run.
const (
	workflowOnHold = "on_hold"
	workflowNotRun = "not_run"
)

// readFailures is how many failed reads in a row end Wait.
const readFailures = 3

// read is one read of the pipeline and its workflows.
func (w Waiter) read(ctx context.Context, id string) (*circleciclient.PipelineDetail, []circleciclient.Workflow, error) {
	p, err := w.CircleCI.GetPipeline(ctx, id)
	if err != nil {
		return nil, nil, err
	}
	workflows, err := w.CircleCI.ListPipelineWorkflows(ctx, id)
	if err != nil {
		return nil, nil, err
	}
	return p, workflows, nil
}

// finished is the outcome of a pipeline whose listed workflows are all
// finished, on hold or not run, nil while one runs or none is listed yet. A
// setup workflow that failed is a red outcome: nothing continues it.
func finished(p circleciclient.Pipeline, workflows []circleciclient.Workflow) *Outcome {
	if len(workflows) == 0 {
		return nil
	}
	outcome := &Outcome{Pipeline: p, Green: true}
	for _, wf := range workflows {
		switch {
		case wf.Status == workflowOnHold:
			outcome.OnHold = append(outcome.OnHold, wf.Name)
		case wf.Status == workflowNotRun:
		case circleciclient.WorkflowRunning(wf.Status) || !circleciclient.WorkflowFinished(wf.Status):
			// A failing workflow has a failed job, but its other jobs still
			// run. Wait for them as for a running workflow.
			return nil
		case circleciclient.WorkflowFailed(wf.Status):
			outcome.Green = false
			outcome.Failed = append(outcome.Failed, fmt.Sprintf("%s (%s)", wf.Name, wf.Status))
		}
	}
	return outcome
}
