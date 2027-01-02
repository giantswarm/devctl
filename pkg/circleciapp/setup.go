package circleciapp

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/Masterminds/semver/v3"
	"github.com/giantswarm/microerror"
	"github.com/google/go-github/v93/github"

	"github.com/giantswarm/devctl/v8/pkg/circleciclient"
	"github.com/giantswarm/devctl/v8/pkg/releasewait"
	"github.com/giantswarm/devctl/v8/pkg/reposetup/reconcile"
)

// GitHub is what Setup reads on GitHub.
type GitHub interface {
	// Repository returns GitHub's id of owner/repo and its default branch.
	Repository(ctx context.Context, owner, repo string) (id int64, defaultBranch string, err error)
	// LatestRelease returns the repository's latest release, nil when it has
	// none.
	LatestRelease(ctx context.Context, owner, repo string) (*github.RepositoryRelease, error)
	// Releases returns the repository's published releases, drafts and
	// pre-releases left out.
	Releases(ctx context.Context, owner, repo string) ([]*github.RepositoryRelease, error)
	// CircleCIStatuses returns the CircleCI statuses of ref's commit, newest
	// first.
	CircleCIStatuses(ctx context.Context, owner, repo, ref string) ([]*github.RepoStatus, error)
	// HasConfig says whether ref carries .circleci/config.yml.
	HasConfig(ctx context.Context, owner, repo, ref string) (bool, error)
	// HasFile says whether ref carries path.
	HasFile(ctx context.Context, owner, repo, ref, path string) (bool, error)
	// CommitSHA returns the commit ref points at.
	CommitSHA(ctx context.Context, owner, repo, ref string) (string, error)
	// CircleCIHooks returns the repository's webhooks of a CircleCI OAuth
	// project (reconcile.IsCircleCIHook), active or not; IsGitHubRefused
	// when GitHub refuses the list (it takes a repository admin).
	CircleCIHooks(ctx context.Context, owner, repo string) ([]*github.Hook, error)
	// DeleteHook deletes the repository's webhook id.
	DeleteHook(ctx context.Context, owner, repo string, id int64) error
	// CircleCIDeployKeys returns the deploy keys CircleCI added to the
	// repository for an OAuth project (reconcile.IsCircleCIDeployKey);
	// IsGitHubRefused when GitHub refuses the list.
	CircleCIDeployKeys(ctx context.Context, owner, repo string) ([]*github.Key, error)
	// DeleteKey deletes the repository's deploy key id.
	DeleteKey(ctx context.Context, owner, repo string, id int64) error
	// TemplateContent says the repository's team-file entry declares its
	// .circleci/config.yml template content (gen.ci.templateContent); false
	// for a repository no team file declares.
	TemplateContent(ctx context.Context, owner, repo string) (bool, error)
}

// NewGitHub is the GitHub of a go-github client.
func NewGitHub(client *github.Client) GitHub { return gitHub{client} }

type gitHub struct{ c *github.Client }

func (g gitHub) Repository(ctx context.Context, owner, repo string) (int64, string, error) {
	r, _, err := g.c.Repositories.Get(ctx, owner, repo)
	if err != nil {
		return 0, "", err
	}
	return r.GetID(), r.GetDefaultBranch(), nil
}

func (g gitHub) LatestRelease(ctx context.Context, owner, repo string) (*github.RepositoryRelease, error) {
	release, resp, err := g.c.Repositories.GetLatestRelease(ctx, owner, repo)
	if resp != nil && resp.StatusCode == 404 {
		return nil, nil
	}
	return release, err
}

func (g gitHub) Releases(ctx context.Context, owner, repo string) ([]*github.RepositoryRelease, error) {
	var out []*github.RepositoryRelease
	opts := &github.ListOptions{PerPage: 100}
	for {
		page, resp, err := g.c.Repositories.ListReleases(ctx, owner, repo, opts)
		if err != nil {
			return nil, err
		}
		for _, r := range page {
			if !r.GetDraft() && !r.GetPrerelease() {
				out = append(out, r)
			}
		}
		if resp.NextPage == 0 {
			return out, nil
		}
		opts.Page = resp.NextPage
	}
}

func (g gitHub) CommitSHA(ctx context.Context, owner, repo, ref string) (string, error) {
	sha, _, err := g.c.Repositories.GetCommitSHA1(ctx, owner, repo, ref, "")
	return sha, err
}

func (g gitHub) HasConfig(ctx context.Context, owner, repo, ref string) (bool, error) {
	return g.HasFile(ctx, owner, repo, ref, circleciclient.ConfigFile)
}

func (g gitHub) HasFile(ctx context.Context, owner, repo, ref, path string) (bool, error) {
	_, _, resp, err := g.c.Repositories.GetContents(ctx, owner, repo, path, &github.RepositoryContentGetOptions{Ref: ref})
	if resp != nil && resp.StatusCode == 404 {
		return false, nil
	}
	return err == nil, err
}

// TemplateContent reads the entry from giantswarm/github's team files, as
// devctl pr wait does (releasewait.TeamFileEntries).
func (g gitHub) TemplateContent(ctx context.Context, owner, repo string) (bool, error) {
	fields, found, err := releasewait.TeamFileEntries{GitHub: g.c}.FindEntry(ctx, owner, repo)
	if err != nil {
		return false, err
	}
	return found && fields.Gen != nil && fields.Gen.CI != nil && fields.Gen.CI.TemplateContent, nil
}

func (g gitHub) CircleCIHooks(ctx context.Context, owner, repo string) ([]*github.Hook, error) {
	var out []*github.Hook
	opts := &github.ListOptions{PerPage: 100}
	for {
		page, resp, err := g.c.Repositories.ListHooks(ctx, owner, repo, opts)
		if err != nil {
			return nil, err
		}
		for _, h := range page {
			if reconcile.IsCircleCIHook(h) {
				out = append(out, h)
			}
		}
		if resp.NextPage == 0 {
			return out, nil
		}
		opts.Page = resp.NextPage
	}
}

func (g gitHub) DeleteHook(ctx context.Context, owner, repo string, id int64) error {
	_, err := g.c.Repositories.DeleteHook(ctx, owner, repo, id)
	return err
}

func (g gitHub) CircleCIDeployKeys(ctx context.Context, owner, repo string) ([]*github.Key, error) {
	var out []*github.Key
	opts := &github.ListOptions{PerPage: 100}
	for {
		page, resp, err := g.c.Repositories.ListKeys(ctx, owner, repo, opts)
		if err != nil {
			return nil, err
		}
		for _, k := range page {
			if reconcile.IsCircleCIDeployKey(k) {
				out = append(out, k)
			}
		}
		if resp.NextPage == 0 {
			return out, nil
		}
		opts.Page = resp.NextPage
	}
}

func (g gitHub) DeleteKey(ctx context.Context, owner, repo string, id int64) error {
	_, err := g.c.Repositories.DeleteKey(ctx, owner, repo, id)
	return err
}

func (g gitHub) CircleCIStatuses(ctx context.Context, owner, repo, ref string) ([]*github.RepoStatus, error) {
	return reconcile.ListCircleCIStatuses(ctx, g.c, owner, repo, ref)
}

// Options are Setup's.
type Options struct {
	// Migrate deletes the OAuth pipeline's triggers (Ensure).
	Migrate bool
	// Wait follows the runs Setup starts until they settle.
	Wait bool
	// Waiter follows them when Wait is set.
	Waiter Waiter
	// Progress receives one line per step; nil discards.
	Progress func(format string, args ...any)
	// Now is the clock; nil means time.Now.
	Now func() time.Time
}

// Run is a pipeline Setup started, and how it ended when waited for.
type Run struct {
	Ref      circleciclient.Ref
	Pipeline circleciclient.Pipeline
	Outcome  *Outcome
}

// Report is what Setup found and did.
type Report struct {
	Result *Result
	Runs   []Run
	// EnabledAutoCancel says Setup switched the project's auto-cancel of
	// redundant workflows on.
	EnabledAutoCancel bool
	// AutoCancelWarning is the line that says why it could not, empty when it
	// did or when the setting was on.
	AutoCancelWarning string
}

// Changed says Setup wrote a setting or a part of the pipeline; the runs it
// started are in Runs.
func (r *Report) Changed() bool {
	return r.Result.Changed() || r.EnabledAutoCancel
}

// Green says every run waited for succeeded.
func (r *Report) Green() bool {
	for _, run := range r.Runs {
		if run.Outcome != nil && !run.Outcome.Green {
			return false
		}
	}
	return true
}

// releasesToBuild are the releases Setup checks for their tag's build: the
// latest release when it is a vX.Y.Z tag, and for a multi-image repository,
// whose latest release is a <name>/vX.Y.Z tag, the newest release of every
// image line. A latest release tagged otherwise is outside the generated tag
// filters and is not run.
func releasesToBuild(ctx context.Context, gh GitHub, owner, repo string, progress func(string, ...any)) ([]*github.RepositoryRelease, error) {
	latest, err := gh.LatestRelease(ctx, owner, repo)
	if err != nil {
		return nil, fmt.Errorf("reading the latest release of %s/%s: %w", owner, repo, err)
	}
	if latest == nil {
		return nil, nil
	}
	line, _, ok := reconcile.ReleaseLine(latest.TagName)
	switch {
	case !ok:
		progress("%s/%s: latest release %s is no vX.Y.Z tag, not run", owner, repo, latest.TagName)
		return nil, nil
	case line == "":
		return []*github.RepositoryRelease{latest}, nil
	}
	all, err := gh.Releases(ctx, owner, repo)
	if err != nil {
		return nil, fmt.Errorf("reading the releases of %s/%s: %w", owner, repo, err)
	}
	newest := map[string]*github.RepositoryRelease{}
	versions := map[string]*semver.Version{}
	for _, r := range all {
		line, v, ok := reconcile.ReleaseLine(r.TagName)
		if !ok || line == "" {
			continue
		}
		if cur, seen := versions[line]; !seen || v.GreaterThan(cur) {
			newest[line], versions[line] = r, v
		}
	}
	lines := make([]string, 0, len(newest))
	for l := range newest {
		lines = append(lines, l)
	}
	slices.Sort(lines)
	out := make([]*github.RepositoryRelease, 0, len(lines))
	for _, l := range lines {
		out = append(out, newest[l])
	}
	return out, nil
}

// Setup sets owner/repo up on a GitHub App pipeline as the person (Ensure)
// and runs what the pipeline has not built. First the release tags whose
// commit carries no status of their own build (reconcile.TagBuildStatuses on
// the App pipeline's statuses for single-image tags; multi-image tags are
// checked against each workflow's checkout tag). An OAuth status after a
// single-image release counts as built; ambiguous OAuth evidence for an
// image tag stops dispatch. A tag cut before the trigger existed reached no
// pipeline, as the scaffold's v0.1.0 of a new repository does. Then the default branch, when
// Ensure wrote anything or its head carries no App status, unless a tag run
// builds the branch's head already. A repository without
// .circleci/config.yml on its default branch is IsNoConfig, before any
// write. Last, the project's auto-cancel of redundant workflows is switched on
// when it is off (enableAutoCancel). With Wait set the runs are followed until
// they settle.
func Setup(ctx context.Context, ci CircleCI, gh GitHub, owner, repo string, opts Options) (*Report, error) {
	progress := opts.Progress
	if progress == nil {
		progress = func(string, ...any) {}
	}
	now := opts.Now
	if now == nil {
		now = time.Now
	}
	id, branch, err := gh.Repository(ctx, owner, repo)
	if err != nil {
		return nil, microerror.Mask(fmt.Errorf("reading %s/%s on GitHub: %w", owner, repo, err))
	}
	config, err := gh.HasConfig(ctx, owner, repo, branch)
	if err != nil {
		return nil, microerror.Mask(fmt.Errorf("reading %s of %s/%s: %w", circleciclient.ConfigFile, owner, repo, err))
	}
	if !config {
		return nil, microerror.Maskf(noConfigError, "%s/%s carries no %s on %s: CircleCI has nothing to build", owner, repo, circleciclient.ConfigFile, branch)
	}
	repository := Repository{Owner: owner, Name: repo, ID: id}
	result, err := Ensure(ctx, ci, gh, repository, opts.Migrate)
	if err != nil {
		return nil, microerror.Mask(err)
	}
	report := &Report{Result: result}
	slug := repository.Slug()
	def := result.Definition
	if result.FollowedProject {
		progress("%s: CircleCI knew no project, followed it as you to create it", slug)
	}
	switch {
	case result.CreatedDefinition:
		progress("%s: created the GitHub App pipeline %s (%s)", slug, def.Name, def.ID)
	default:
		progress("%s: GitHub App pipeline %s (%s) present", slug, def.Name, def.ID)
	}
	if result.CreatedTrigger {
		progress("%s: added the all-pushes trigger to %s", slug, def.Name)
	}
	switch {
	case result.EnabledSetupWorkflows:
		progress("%s: switched the project's setup workflows on", slug)
	case result.SetupWorkflowsUnread != "":
		progress("%s: could not read the project's setup workflows setting (%s); a project created since late 2023 has it on, and a pipeline that fails with \"Use of setup workflows must be enabled\" needs it switched on in the project settings", slug, result.SetupWorkflowsUnread)
	}
	for _, id := range result.DeletedOAuthHooks {
		progress("%s: removed CircleCI's webhook %d, which the OAuth pipeline builds through", slug, id)
	}
	if result.OAuthHooksUnremoved != "" {
		progress("%s: could not remove CircleCI's webhook (%s): the OAuth pipeline still builds every push; a repository admin removes the https://circleci.com/hooks/github webhook under Settings → Webhooks, or runs --migrate", slug, result.OAuthHooksUnremoved)
	}
	if len(result.OAuthTriggers) > 0 {
		progress("%s: the OAuth pipeline still builds through CircleCI's webhook (trigger %s): every push builds twice until it is gone; --migrate removes the webhook", slug, strings.Join(result.OAuthTriggers, ", "))
	}

	// The release tags run first, the default branch after them, and not at
	// all when a tag run builds the branch's head already.
	var refs []circleciclient.Ref
	releases, err := releasesToBuild(ctx, gh, owner, repo, progress)
	if err != nil {
		return nil, microerror.Mask(err)
	}
	builds := tagBuildReader{
		ci: ci, project: circleciclient.ProjectSlug(owner, repo),
		workflows: map[string]string{}, pipelines: map[string]string{},
	}
	for _, release := range releases {
		published := release.GetPublishedAt().Time
		if published.IsZero() {
			published = release.GetCreatedAt().Time
		}
		statuses, err := gh.CircleCIStatuses(ctx, owner, repo, release.TagName)
		if err != nil {
			return nil, microerror.Mask(fmt.Errorf("reading the statuses of %s: %w", release.TagName, err))
		}
		// An OAuth status names its job, whose pipeline names the ref it
		// checked out: a tag an OAuth pipeline built is never republished,
		// and the default branch build of the follow that created the
		// project, on the commit a first release shares, is no build of
		// the tag.
		appBuilt := len(reconcile.TagBuildStatuses(reconcile.AppStatuses(statuses), published)) > 0
		line, _, _ := reconcile.ReleaseLine(release.TagName)
		if line != "" {
			// Image tags can share a commit and its status contexts. Only
			// the checkout tag of a workflow's pipeline identifies its image.
			appBuilt, err = builds.built(ctx, release.TagName, reconcile.AppStatuses(statuses))
			if err != nil {
				return nil, microerror.Mask(fmt.Errorf("checking the build of %s: %w", release.TagName, err))
			}
		}
		built := appBuilt
		if !built {
			oauthBuilt, identified, err := builds.oauthBuilt(ctx, owner, repo, release.TagName, statuses, published)
			if err != nil {
				return nil, microerror.Mask(fmt.Errorf("checking the OAuth build of %s: %w", release.TagName, err))
			}
			if line != "" && oauthBuilt && !identified {
				return nil, fmt.Errorf("cannot identify which image tag the OAuth statuses built; refusing to republish %s", release.TagName)
			}
			built = oauthBuilt
		}
		recent := now().Sub(published) < reconcile.TagBuildGrace && !result.CreatedTrigger
		switch {
		case built:
			progress("%s: release %s built", slug, release.TagName)
		case recent:
			progress("%s: release %s published %s ago, its build has not reported yet", slug, release.TagName, now().Sub(published).Round(time.Second))
		default:
			refs = append(refs, circleciclient.Ref{Tag: release.TagName})
		}
	}

	// The default branch runs when the set-up changed anything, or when its
	// head carries no status of the App pipeline: a pipeline made by hand, or
	// a run of this command that failed after the set-up, leaves it unbuilt
	// until the next push.
	runBranch := result.Changed()
	if !runBranch {
		head, err := gh.CircleCIStatuses(ctx, owner, repo, branch)
		if err != nil {
			return nil, microerror.Mask(fmt.Errorf("reading the statuses of %s: %w", branch, err))
		}
		runBranch = len(reconcile.AppStatuses(head)) == 0
	}
	if runBranch && len(refs) > 0 {
		// A tag run on the branch's head builds that commit already; a
		// second, branch run on it would post the same contexts after the
		// tag's and could be read for the tag's build. The scaffold commit
		// of a new repository is both. The read only saves that run: when it
		// fails, the branch runs.
		head, err := gh.CommitSHA(ctx, owner, repo, branch)
		var unread []string
		if err != nil {
			unread = append(unread, fmt.Sprintf("the head of %s (%v)", branch, err))
		}
		for _, ref := range refs {
			if err != nil {
				break
			}
			sha, terr := gh.CommitSHA(ctx, owner, repo, ref.Tag)
			if terr != nil {
				unread = append(unread, fmt.Sprintf("the commit of %s (%v)", ref.Tag, terr))
				continue
			}
			if sha == head {
				runBranch = false
				progress("%s: %s is the head of %s: its run builds the branch's commit too", slug, ref.Tag, branch)
				break
			}
		}
		if runBranch && len(unread) > 0 {
			progress("%s: could not read %s: running the branch too", slug, strings.Join(unread, ", "))
		}
	}
	if runBranch {
		refs = append(refs, circleciclient.Ref{Branch: branch})
	}

	for _, ref := range refs {
		p, err := ci.RunPipeline(ctx, owner, repo, def.ID, ref)
		if err != nil {
			return nil, microerror.Mask(fmt.Errorf("running %s of %s: %w", ref, slug, err))
		}
		progress("%s: ran %s: pipeline %d, %s", slug, ref, p.Number, circleciclient.PipelineURL(owner, repo, p.Number))
		report.Runs = append(report.Runs, Run{Ref: ref, Pipeline: *p})
	}
	enableAutoCancel(ctx, ci, repository, report)
	switch {
	case report.EnabledAutoCancel:
		progress("%s: switched the project's auto-cancel of redundant workflows on", slug)
	case report.AutoCancelWarning != "":
		progress("%s", report.AutoCancelWarning)
	}
	if !opts.Wait {
		return report, nil
	}
	for i := range report.Runs {
		run := &report.Runs[i]
		outcome, err := opts.Waiter.Wait(ctx, run.Pipeline.ID)
		if err != nil {
			return report, microerror.Mask(fmt.Errorf("waiting for pipeline %d (%s) of %s: %w", run.Pipeline.Number, run.Ref, slug, err))
		}
		run.Outcome = outcome
		switch {
		case outcome.Green && len(outcome.OnHold) > 0:
			progress("%s: pipeline %d (%s) green so far, %s on hold for an approval in CircleCI", slug, run.Pipeline.Number, run.Ref, strings.Join(outcome.OnHold, ", "))
		case outcome.Green:
			progress("%s: pipeline %d (%s) green", slug, run.Pipeline.Number, run.Ref)
		default:
			progress("%s: pipeline %d (%s) red: %s", slug, run.Pipeline.Number, run.Ref, strings.Join(outcome.Failed, ", "))
		}
	}
	return report, nil
}

// autoCancelTimeout bounds the write of enableAutoCancel: it uses the time of
// what follows, the wait for the runs or the pass's next repository.
const autoCancelTimeout = 3 * time.Second

// enableAutoCancel switches the project's auto-cancel of redundant workflows
// on when Ensure read it off, and changes no other setting. No build needs
// it, so Setup calls it after everything it must do, and a refusal or a
// failure is report.AutoCancelWarning, not an error.
func enableAutoCancel(ctx context.Context, ci CircleCI, repo Repository, report *Report) {
	const warning = "%s: could not switch the project's auto-cancel of redundant workflows on: %s"
	settings := report.Result.settings
	if settings == nil {
		report.AutoCancelWarning = fmt.Sprintf(warning, repo.Slug(), report.Result.SetupWorkflowsUnread)
		return
	}
	if ac := settings.Advanced.AutocancelBuilds; ac != nil && *ac {
		return
	}
	ctx, cancel := context.WithTimeout(ctx, autoCancelTimeout)
	defer cancel()
	on := true
	if _, err := ci.UpdateProjectSettings(ctx, repo.Owner, repo.Name, circleciclient.ProjectSettings{Advanced: circleciclient.AdvancedSettings{AutocancelBuilds: &on}}); err != nil {
		report.AutoCancelWarning = fmt.Sprintf(warning, repo.Slug(), err)
		return
	}
	report.EnabledAutoCancel = true
}
