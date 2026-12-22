package reconcile

import (
	"context"
	"errors"
	"fmt"
	"io"
	"slices"
	"strings"
	"time"

	"github.com/giantswarm/microerror"
	"github.com/google/go-github/v93/github"

	"github.com/giantswarm/devctl/v8/pkg/circleciclient"
	"github.com/giantswarm/devctl/v8/pkg/reposetup"
)

// LifecycleArchived is the lifecycle value that archives a repository.
const LifecycleArchived = reposetup.LifecycleArchived

// LifecycleDeleted is the lifecycle value that deletes a repository on
// GitHub; the entry stays in the team file as the record of the deletion.
const LifecycleDeleted = reposetup.LifecycleDeleted

// lifecycleOver says whether the declared lifecycle ends the repository's
// life — archived or deleted — so that the lifecycle step is the one that
// applies.
func lifecycleOver(lifecycle string) bool {
	return reposetup.LifecycleOver(lifecycle)
}

// flavourCustomer is the gen.flavours value of a customer repository: its
// branch protection and default branch are the customer's own flow and it
// has no CircleCI pipeline of ours. The protection, codeowners and release
// steps are skipped on it and its default branch is never renamed;
// protection: baseline opts it into the protection step. The circleci step
// only looks for a CircleCI pipeline that builds it all the same
// (circleCIOrphan). Settings, permissions, renovate, metadata, lifecycle and
// catalog run as declared.
const flavourCustomer = reposetup.FlavourCustomer

// flavourFork is the gen.flavours value of a fork line: the repository
// carries an upstream release plus the carried patches on the branch its
// entry declares as defaultBranch. The scaffold and codeowners steps are
// skipped on it and nothing is generated for it; every other step runs as
// declared, protection on the declared branch included. Its pull requests
// land by rebase merge, one upstream-ready commit per carried patch, so the
// settings step keeps rebase merges on it ([run.mergeMethods]).
const flavourFork = "fork"

// flavourMultiImage is the gen.flavours value of a repository of several
// images, one per toolchains/<name>/ directory, each released as its own
// <name>/vX.Y.Z line: the release step verifies every line's newest release.
const flavourMultiImage = "multi-image"

// componentTypeTemplate is the componentType of a template repository, one
// other repositories are created from: its chart lives under a placeholder
// directory (helm/{APP-NAME}) and carries the placeholders a created
// repository fills in, and nothing is released from it. The scaffold step
// does not check that chart against app-build-suite's prerequisites; the
// template's own pipeline builds a rendered copy (gen circleci's template
// chart job).
const componentTypeTemplate = "template"

// ReportedChecker returns the check contexts that have reported on the
// heads of the recently merged pull requests — the reported-only rule of
// `devctl repo checks`. *githubclient.Client satisfies it.
type ReportedChecker interface {
	ReportedChecks(ctx context.Context, repository *github.Repository, branch string) ([]string, error)
}

// ScaffoldRenderer renders the scaffold of an accepted entry into a
// directory. reposetup.Renderer satisfies it.
type ScaffoldRenderer interface {
	Render(ctx context.Context, req reposetup.RenderRequest) (*reposetup.Scaffold, error)
}

// Runner runs the set-up steps. GitHub is required; the others are optional
// and their absence skips what needs them: without CircleCI the CircleCI
// step reads the default branch's CircleCI statuses instead of the
// project's pipeline definitions, without Checks no check is required on the
// reported-only rule (none is removed on a guess either), without Renderer
// the scaffold cannot be repaired.
type Runner struct {
	// GitHub is the client the steps read and write GitHub with, under the
	// App installation token or the person's.
	GitHub *github.Client
	// Dispatch is the client the catalog step lists and dispatches the
	// catalog and mapping workflow runs with; nil means GitHub. A caller
	// whose GitHub identity holds no Actions permission on the catalog
	// repository gives the token that does (a workflow run's own, with
	// actions: write) here and keeps every read — the repository lookup,
	// the catalog and the mapping — with GitHub, which sees the private
	// repositories that token does not.
	Dispatch *github.Client
	// Checks answers which check contexts have reported.
	Checks ReportedChecker
	// PreserveCheckSources keeps existing required-check integration IDs and
	// leaves new checks unpinned. Callers accepting generic context names,
	// such as repo checks, cannot infer a GitHub Actions source from a name.
	// False pins the baseline's generated Actions gates as before.
	PreserveCheckSources bool
	// WriteClassicChecks replaces the full classic-protection write with a
	// checks-only writer. When set, only required-check differences are
	// compared; all other classic settings, including strictness, stay as
	// read. The writer receives the latest protection snapshot and must
	// refuse nil protection rather than creating it. Nil uses the baseline's
	// full protection policy. repo checks supplies its narrower writer here.
	WriteClassicChecks func(ctx context.Context, owner, repo, branch string, protection *github.Protection, want []string) error
	// CircleCI is a person's CircleCI client the circleci step reads the
	// project's pipeline definitions with; nil reads GitHub's statuses. The
	// engine writes nothing on CircleCI.
	CircleCI *circleciclient.Client
	// Renderer renders the scaffold the scaffold step pushes.
	Renderer ScaffoldRenderer
	// Baseline is the set-up applied on top of the declaration; nil means
	// [DefaultBaseline].
	Baseline *Baseline
	// DevctlAppID is the numeric id of the devctl GitHub App (the App's
	// settings page; not the client id): what the protection step's bypass
	// list takes to be compared and written. With it the step writes the
	// default branch's ruleset with the App and, for people, the owning
	// team (the team file's team) and the repository admins as bypass
	// actors in pull_request mode (none on agentMerge: false) and removes
	// classic protection; 0 reads a ruleset the repository has and compares
	// its rules alone, and writes classic branch protection as before where
	// there is none yet. An identity without write access to the ruleset
	// gets it without its bypass actors (GitHub returns the field to write
	// access alone): the list is then not compared either, and the summary
	// says so. The reconciler's wiring passes the id.
	DevctlAppID int64
	// AlignFilesAppID is the numeric id of the align-files GitHub App, whose
	// installation opens the generated-file pull requests and arms their
	// auto-merge. With it the protection step moves the review rule into the
	// ruleset [ReviewRulesetName], which the App and the Renovate App bypass
	// for pull requests beside the actors of [RulesetName]; the required
	// checks stay in [RulesetName], which they do not bypass. An entry with
	// agentMerge: false keeps the review in [RulesetName] without bypass. 0
	// keeps the review rule in [RulesetName] and deletes the review ruleset.
	AlignFilesAppID int64
	// ReleaseAppID is the numeric id of the giantswarm-release GitHub App,
	// which the generated release workflows authenticate as. It bypasses
	// [ReviewRulesetName] for pull requests beside the align-files and
	// Renovate Apps, so the version bump pull request the release workflow
	// opens and arms auto-merge on lands once the required checks of
	// [RulesetName], which it does not bypass, are green. 0 adds no release
	// App to the review ruleset.
	ReleaseAppID int64
	// NancyAppID bypasses review only for Go entries declaring gen.nancyRemediation.
	// Required checks remain in the default-branch ruleset; agentMerge: false wins.
	NancyAppID int64
	// GitHubRequests and CircleCIRequests count the requests the clients
	// send, when the caller built the clients' transports over them (one
	// [Counter] under GitHub, Checks and Dispatch, one under CircleCI). The
	// run's cost is what they counted over the run, in [Result.Requests]
	// and, per step, in the log. Nil counts nothing.
	GitHubRequests, CircleCIRequests *Counter
	// Log receives one line per step and change; nil discards.
	Log io.Writer
	// Now is the clock; nil means time.Now.
	Now func() time.Time
}

// Request is one run over one declared repository.
type Request struct {
	// Owner is the GitHub organization; empty means reposetup.DefaultOwner.
	Owner string
	// Team is the slug of the team file the entry lives in (team-bumblebee).
	Team string
	// Entry is an accepted entry of the front half's dry run; its Rendered
	// declaration is the desired state.
	Entry reposetup.Entry
	// Added says the triggering change added the entry: the one condition
	// under which a missing repository is created.
	Added bool
	// Unarchived says the triggering change took lifecycle: archived from the
	// entry: the one condition under which the lifecycle step unarchives a
	// repository archived on GitHub. An archive no declaration change undoes
	// stays the finding archived-undeclared.
	Unarchived bool
	// Mode is check or repair; empty means check.
	Mode Mode
	// Steps restricts the run to the named steps; nil runs every step. The
	// repository is looked up in any case.
	Steps []Step
	// RenderOptions selects among the template's options for the scaffold.
	RenderOptions map[string]string
	// Pipeline holds the documents of the generated CircleCI pipeline
	// (workflows.yml, custom.yml) the protection step reads the branch-side
	// jobs from instead of the repository's .circleci — the files a caller
	// has just generated and not pushed yet. Nil reads the repository.
	Pipeline [][]byte
	// CodeownersOverride is the repository's CODEOWNERS override, the file
	// align-files writes in place of the generated one
	// ([reposetup.CodeownersOverridePath] in giantswarm/github), resolved by
	// the caller with the entry: [reposetup.ReadCodeownersOverride] from a
	// checkout, [reposetup.Overrides] from the remote. The codeowners step
	// wants it verbatim; nil means the repository has none and the step
	// wants the generated file naming Team.
	CodeownersOverride []byte
}

// teamSteps are the steps that read the team: the scaffold names it in
// CODEOWNERS and the chart, the CODEOWNERS step writes it, the labels step
// keeps its label, the catalog maps the repository to it.
var teamSteps = []Step{StepScaffold, StepCodeowners, StepLabels, StepCatalog}

// needsTeam says whether a run over steps (nil: every step) reads the team.
func needsTeam(steps []Step) bool {
	if steps == nil {
		return true
	}
	for _, s := range steps {
		if containsStep(teamSteps, s) {
			return true
		}
	}
	return false
}

// run is the state the steps share.
type run struct {
	req      Request
	baseline Baseline
	owner    string
	// declared is the name in the team file, name the name the run
	// addresses (the renamed one after a redirect).
	declared, name string
	fields         reposetup.Fields
	repo           *github.Repository // nil when the repository does not exist
	// created says the create step created the repository in this run.
	created bool
	renamed bool
	// unarchive is the lifecycle step's unarchive, applied by the lookup
	// ahead of the steps an archived repository refuses (unarchiveRepository);
	// unarchiveErr is its error. The lifecycle step reports both.
	unarchive    *StepResult
	unarchiveErr error
	empty        bool // no commits on the default branch
	// scaffoldSHA is the scaffold commit the scaffold step pushed.
	scaffoldSHA string
	// scaffoldFailed says the scaffold step could not push the scaffold:
	// the steps that need it on the default branch wait for the next run,
	// as they do on an empty repository — protecting the branch first
	// would keep the scaffold from ever landing.
	scaffoldFailed bool
	// pipeline says whether the repository has a CircleCI pipeline, once
	// hasPipeline has read it; nil before. The circleci and release steps
	// share the one answer.
	pipeline *bool
	// reported is what Checks.ReportedChecks answered for the run's branch,
	// once reportedChecks has read it (reportedRead); the error is kept the
	// same way. The steps that read the reported checks share the one
	// discovery.
	reported     []string
	reportedErr  error
	reportedRead bool
	// hooks are the repository's webhooks, once readHooks has read them
	// (hooksRead); the response and the error are kept the same way.
	hooks     []*github.Hook
	hooksResp *github.Response
	hooksErr  error
	hooksRead bool
	// team is the organization's team of the team file's slug, once
	// owningTeam has read it (teamRead); the error is kept the same way.
	// The protection step names it as bypass actor of the ruleset.
	team     *github.Team
	teamErr  error
	teamRead bool
	log      io.Writer
}

// errReported marks a repair that ended in a finding instead of a change.
var errReported = errors.New("reported")

// Run executes the steps for req and returns the result. An error means the
// run could not start (an unaccepted entry, no GitHub client); a step that
// fails is a [VerdictFailed] in the result and the run continues.
func (r *Runner) Run(ctx context.Context, req Request) (*Result, error) {
	s, err := r.newRun(req)
	if err != nil {
		return nil, microerror.Mask(err)
	}
	req = s.req

	before := r.requests()
	res := &Result{
		Declared:   s.owner + "/" + s.declared,
		Team:       req.Team,
		Mode:       req.Mode,
		Added:      req.Added,
		Unarchived: req.Unarchived,
		StartedAt:  r.now(),
	}
	res.Converged = true
	for _, step := range Steps {
		selected := req.Steps == nil || containsStep(req.Steps, step)
		if !selected && step != StepCreate {
			continue
		}
		sr := r.execute(ctx, s, step)
		if !selected && sr.Converges() {
			continue // a successful prerequisite lookup need not be listed
		}
		res.Steps = append(res.Steps, *sr)
		if !sr.Converges() {
			res.Converged = false
		}
	}
	res.Repository = s.owner + "/" + s.name
	res.Requests = r.requests().since(before)
	res.FinishedAt = r.now()
	return res, nil
}

// requests is the counters' reading now; a run's cost is the difference
// between two readings.
func (r *Runner) requests() Requests {
	return Requests{GitHub: count(r.GitHubRequests), CircleCI: count(r.CircleCIRequests)}
}

// newRun checks what every run needs — a GitHub client, an accepted entry,
// the team where a step reads it, a known mode and known steps — fills the
// request's defaults and parses the rendered entry into the state the steps
// share. [Run] and [Create] start here.
func (r *Runner) newRun(req Request) (*run, error) {
	if r.GitHub == nil {
		return nil, microerror.Maskf(invalidConfigError, "%T.GitHub must not be empty", r)
	}
	if !req.Entry.Accepted {
		return nil, microerror.Maskf(invalidConfigError, "entry %q is not accepted: %d problems", req.Entry.Name, len(req.Entry.Problems))
	}
	if req.Team == "" && needsTeam(req.Steps) {
		return nil, microerror.Maskf(invalidConfigError, "%T.Team must not be empty: the scaffold, codeowners, labels and catalog steps name the team", req)
	}
	switch req.Mode {
	case "":
		req.Mode = ModeCheck
	case ModeCheck, ModeRepair:
	default:
		return nil, microerror.Maskf(invalidConfigError, "%T.Mode %q: want check or repair", req, req.Mode)
	}
	for _, step := range req.Steps {
		if !knownStep(step) {
			return nil, microerror.Maskf(invalidConfigError, "unknown step %q", step)
		}
	}
	if req.Owner == "" {
		req.Owner = reposetup.DefaultOwner
	}

	tf, err := reposetup.ParseTeamFile(req.Team, strings.NewReader(req.Entry.Rendered))
	if err != nil {
		return nil, microerror.Mask(err)
	}
	if len(tf.Entries) != 1 {
		return nil, microerror.Maskf(invalidConfigError, "entry %q: Rendered holds %d entries, want 1", req.Entry.Name, len(tf.Entries))
	}
	fields, err := tf.Entries[0].Fields()
	if err != nil {
		return nil, microerror.Mask(err)
	}

	s := &run{
		req:      req,
		baseline: DefaultBaseline(),
		owner:    req.Owner,
		declared: fields.Name,
		name:     fields.Name,
		fields:   fields,
		log:      io.Discard,
	}
	if r.Baseline != nil {
		s.baseline = *r.Baseline
	}
	if r.Log != nil {
		s.log = r.Log
	}
	return s, nil
}

// execute runs one step, applying the conditions under which a step does
// not run, and returns its result.
func (r *Runner) execute(ctx context.Context, s *run, step Step) *StepResult {
	before := r.requests()
	sr := &StepResult{Step: step}
	reason, err := r.skipReason(ctx, s, step)
	if err == nil {
		if reason != "" {
			sr.Verdict = VerdictSkipped
			sr.Summary = reason
			fmt.Fprintf(s.log, "%s/%s %s: skipped: %s%s\n", s.owner, s.name, step, reason, costLine(r.requests().since(before)))
			return sr
		}
		err = r.runStep(ctx, s, step, sr)
	}
	if err != nil && !errors.Is(err, errReported) {
		sr.Verdict = VerdictFailed
		sr.Summary = err.Error()
		if step == StepScaffold {
			s.scaffoldFailed = true
		}
	}
	s.finish(sr)
	fmt.Fprintf(s.log, "%s/%s %s: %s%s%s\n", s.owner, s.name, step, sr.Verdict, summaryLine(sr), costLine(r.requests().since(before)))
	return sr
}

// runStep runs one step's body into sr.
func (r *Runner) runStep(ctx context.Context, s *run, step Step, sr *StepResult) error {
	var err error
	switch step {
	case StepCreate:
		err = r.stepCreate(ctx, s, sr)
	case StepScaffold:
		err = r.stepScaffold(ctx, s, sr)
	case StepSettings:
		err = r.stepSettings(ctx, s, sr)
	case StepPermissions:
		err = r.stepPermissions(ctx, s, sr)
	case StepProtection:
		err = r.stepProtection(ctx, s, sr)
	case StepCircleCI:
		err = r.stepCircleCI(ctx, s, sr)
	case StepWebhooks:
		err = r.stepWebhooks(ctx, s, sr)
	case StepRenovate:
		err = r.stepRenovate(ctx, s, sr)
	case StepCodeowners:
		err = r.stepCodeowners(ctx, s, sr)
	case StepMetadata:
		err = r.stepMetadata(ctx, s, sr)
	case StepLabels:
		err = r.stepLabels(ctx, s, sr)
	case StepLifecycle:
		err = r.stepLifecycle(ctx, s, sr)
	case StepCatalog:
		err = r.stepCatalog(ctx, s, sr)
	case StepRelease:
		err = r.stepRelease(ctx, s, sr)
	}
	return err
}

// skipReason says why step does not run in the current state, or "". The
// release step applies to a repository with a pipeline only, which is read
// from the repository once (hasPipeline, noPipelineReason); the circleci
// step runs without one too, and looks for an orphaned pipeline instead.
func (r *Runner) skipReason(ctx context.Context, s *run, step Step) (string, error) {
	if step == StepCreate {
		return "", nil
	}
	if s.repo == nil {
		if s.fields.Lifecycle == LifecycleDeleted {
			return "deleted, as declared", nil
		}
		return "repository does not exist", nil
	}
	if lifecycleOver(s.fields.Lifecycle) && step != StepLifecycle {
		return "lifecycle: " + s.fields.Lifecycle, nil
	}
	if s.repo.GetArchived() && s.fields.Lifecycle != LifecycleArchived {
		switch step {
		case StepLifecycle, StepRelease:
		default:
			if s.unarchive != nil {
				return "archived on GitHub until the lifecycle step's unarchive", nil
			}
			return "archived on GitHub", nil
		}
	}
	if s.hasFlavour(flavourCustomer) {
		switch step {
		case StepProtection:
			if s.fields.Protection != reposetup.ProtectionBaseline {
				return "flavour " + flavourCustomer, nil
			}
		case StepCodeowners, StepRelease:
			// The circleci step runs: it looks for a CircleCI pipeline that
			// builds the repository all the same (circleCIOrphan).
			return "flavour " + flavourCustomer, nil
		}
	}
	if s.hasFlavour(flavourFork) {
		switch step {
		case StepScaffold, StepCodeowners:
			return "flavour " + flavourFork, nil
		}
	}
	switch step {
	case StepProtection, StepCircleCI, StepRenovate, StepCodeowners, StepRelease:
		if s.empty {
			return "repository is empty: the scaffold comes first", nil
		}
		if s.scaffoldFailed {
			return "the scaffold step failed: the scaffold comes first", nil
		}
	}
	if step == StepRelease {
		// The circleci step runs without a pipeline too: it looks for a
		// CircleCI pipeline that builds the repository all the same
		// (circleCIOrphan). A release CircleCI has nothing to build for is
		// not verified.
		return r.noPipelineReason(ctx, s)
	}
	return "", nil
}

// noPipelineReason says why CircleCI has nothing to build in the
// repository, or "" when it has a pipeline (hasPipeline): a customer
// repository has no CircleCI pipeline of ours, and a repository without one
// says whether its configuration is template content. The release step is
// skipped for the reason; the circleci step reads it as its summary when no
// CircleCI pipeline builds the repository all the same.
func (r *Runner) noPipelineReason(ctx context.Context, s *run) (string, error) {
	if s.hasFlavour(flavourCustomer) {
		return "flavour " + flavourCustomer, nil
	}
	pipeline, err := r.hasPipeline(ctx, s)
	switch {
	case err != nil:
		return "", err
	case pipeline:
		return "", nil
	case templateContent(s.fields):
		return "no CircleCI pipeline: .circleci/config.yml is template content (gen.ci.templateContent)", nil
	}
	return "no CircleCI pipeline", nil
}

// plan records a change: in check mode as what a repair would do, in repair
// mode by applying it. An apply that returns errReported recorded a finding
// instead; any other error fails the step.
func (s *run) plan(sr *StepResult, change string, apply func() error) error {
	if s.req.Mode == ModeCheck {
		sr.Changes = append(sr.Changes, change)
		return nil
	}
	fmt.Fprintf(s.log, "%s/%s %s: %s\n", s.owner, s.name, sr.Step, change)
	if err := apply(); err != nil {
		if errors.Is(err, errReported) {
			return err
		}
		return fmt.Errorf("%s: %w", change, err)
	}
	sr.Changes = append(sr.Changes, change)
	return nil
}

// report adds a finding.
func (s *run) report(sr *StepResult, kind FindingKind, message, fix string) {
	sr.Findings = append(sr.Findings, newFinding(kind, message, fix))
}

// finish sets the verdict a step did not set itself.
func (s *run) finish(sr *StepResult) {
	if sr.Verdict != "" {
		return
	}
	switch {
	case len(sr.Changes) > 0 && s.req.Mode == ModeCheck:
		sr.Verdict = VerdictDrift
	case len(sr.Changes) > 0:
		sr.Verdict = VerdictRepaired
	case len(sr.Findings) > 0:
		sr.Verdict = VerdictReported
	default:
		sr.Verdict = VerdictOK
	}
}

// dispatcher is the client for the workflow-run calls of the catalog step.
func (r *Runner) dispatcher() *github.Client {
	if r.Dispatch != nil {
		return r.Dispatch
	}
	return r.GitHub
}

func (r *Runner) now() time.Time {
	if r.Now != nil {
		return r.Now()
	}
	return time.Now()
}

// branch is the branch the steps read the repository on: its default branch
// on GitHub, the declared one until the repository has one.
func (s *run) branch() string {
	if b := s.repo.GetDefaultBranch(); b != "" {
		return b
	}
	return s.defaultBranch()
}

// defaultBranch is the branch the entry declares as the repository's default
// branch, the baseline's when it declares none: the branch the settings step
// keeps the repository on and the protection step protects.
func (s *run) defaultBranch() string {
	if s.fields.DefaultBranch != "" {
		return s.fields.DefaultBranch
	}
	return s.baseline.DefaultBranch
}

// hasFlavour says whether the entry declares flavour in gen.flavours.
func (s *run) hasFlavour(flavour string) bool {
	return s.fields.Gen != nil && slices.Contains(s.fields.Gen.Flavours, flavour)
}

// isTemplate says whether the entry declares a template repository.
func (s *run) isTemplate() bool {
	return s.fields.ComponentType == componentTypeTemplate
}

// agentMerge says whether the entry lets agents merge pull requests: true
// unless it declares agentMerge: false.
func (s *run) agentMerge() bool {
	return s.fields.AgentMerge == nil || *s.fields.AgentMerge
}

// dismissStaleReviews says whether a push that changes a pull request's diff
// dismisses its approvals: the entry's dismissStaleReviews, and false where
// the entry omits it.
func (s *run) dismissStaleReviews() bool {
	return s.fields.DismissStaleReviews != nil && *s.fields.DismissStaleReviews
}

// keepsDefaultBranch says the repository's default branch is its own and the
// settings step never renames it ([reposetup.Fields.KeepsDefaultBranch]).
func (s *run) keepsDefaultBranch() bool {
	return s.fields.KeepsDefaultBranch()
}

// slug is owner/name as the run addresses the repository.
func (s *run) slug() string { return s.owner + "/" + s.name }

func knownStep(step Step) bool { return containsStep(Steps, step) }

func containsStep(steps []Step, step Step) bool {
	for _, s := range steps {
		if s == step {
			return true
		}
	}
	return false
}

func summaryLine(sr *StepResult) string {
	var parts []string
	if sr.Summary != "" {
		parts = append(parts, sr.Summary)
	}
	if len(sr.Changes) > 0 {
		parts = append(parts, strings.Join(sr.Changes, "; "))
	}
	for _, f := range sr.Findings {
		parts = append(parts, string(f.Kind)+": "+f.Message)
	}
	if len(parts) == 0 {
		return ""
	}
	return " — " + strings.Join(parts, " | ")
}

// costLine is the step's cost at the end of its log line, "" when nothing
// was counted.
func costLine(cost Requests) string {
	if s := cost.String(); s != "" {
		return " [" + s + "]"
	}
	return ""
}

// isNotFound says whether a go-github call answered 404.
func isNotFound(resp *github.Response, err error) bool {
	if err == nil {
		return false
	}
	if resp != nil && resp.Response != nil && resp.StatusCode == 404 {
		return true
	}
	var ghErr *github.ErrorResponse
	return errors.As(err, &ghErr) && ghErr.Response != nil && ghErr.Response.StatusCode == 404
}

// sameSet says whether two lists hold the same names.
func sameSet(a, b []string) bool {
	if len(a) != len(b) {
		return false
	}
	seen := make(map[string]bool, len(a))
	for _, s := range a {
		seen[s] = true
	}
	for _, s := range b {
		if !seen[s] {
			return false
		}
	}
	return true
}
