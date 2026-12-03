// Package releasewait waits until a tag's images and charts are pullable:
// what `devctl release wait` does. A tag and a GitHub Release exist about a
// minute after a merge; the artifacts come from the CircleCI pipeline the
// tag triggers, minutes later, under names the repository's CI decides. The
// package reads those names from the sources that define them and never
// from the repository name: for generated CI from the team-file entry the
// generator renders (the `image.name` override included) plus the push jobs
// of the repository's custom.yml the tag pipeline runs, for hand-written CI
// from the push jobs of the tag pipeline matched with the tag's CircleCI
// configuration. When the sources disagree, or yield nothing while a
// Dockerfile exists at the tag, the wait ends with the disagreement instead
// of a guess.
//
// Availability is a digest and a green tag pipeline: every image and chart
// resolves to one in the registry, the public registry probed anonymously (a
// stale docker login cannot produce a false UNAUTHORIZED), the private one
// with the docker keychain, and every workflow of the tag pipeline, the
// newest run per workflow name, finished green. The names cover what devctl
// renders or the orb pushes, not a repository's own jobs outside the orb, so the
// pipeline is what says the release is complete. A failed or cancelled
// workflow ends the wait as the tag's CI failure with the failed jobs; a
// repository without CircleCI is judged by the Actions runs the tag
// triggered. A repository without image and chart is waited for through its
// published release and the tag's workflows.
//
// For a pull request the tag is the one auto-release puts on the merge
// commit, on whatever branch the pull request was merged into, and the merge
// commit's auto-release run says when none will come: a run that finished
// without a tag decided that the commits warranted no release, so the first
// tag on the base branch after the merge commit carries it, and without one
// the wait ends at once as no release following the merge ([NoReleaseError]),
// as does a repository that does not tag merge commits or whose auto-release
// push filters exclude the base branch. A commit carrying the
// release tags of two versions ends it at once too ([AmbiguousReleaseError]):
// the wait does not choose, the caller names the version. A repository that releases in two steps tags the merge commit with
// a release candidate and a promote later cuts the stable release; with
// [Config.PreferPromoted] the wait follows that promotion.
package releasewait

import (
	"context"
	"errors"
	"fmt"
	"io"
	"path"
	"slices"
	"strings"
	"time"

	"github.com/Masterminds/semver/v3"
	"github.com/google/go-github/v93/github"

	"github.com/giantswarm/devctl/v8/pkg/agentcli"
	"github.com/giantswarm/devctl/v8/pkg/circleciclient"
	"github.com/giantswarm/devctl/v8/pkg/githubclient"
	"github.com/giantswarm/devctl/v8/pkg/prwait"
	"github.com/giantswarm/devctl/v8/pkg/reposetup"
)

// Command is the envelope's command name.
const Command = "release wait"

// The poll interval's bounds at scale 1; between them it follows GitHub's
// rate-limit headers.
const (
	IntervalFloor   = 15 * time.Second
	IntervalCeiling = 60 * time.Second
)

// DefaultTimeout bounds a wait that gets no --timeout.
const DefaultTimeout = 60 * time.Minute

// GitHub is what the wait reads from GitHub; *githubclient.Client is one.
type GitHub interface {
	GetPullRequestMerge(ctx context.Context, owner, repo string, number int) (githubclient.PullRequestMerge, error)
	GetTagSHA(ctx context.Context, owner, repo, tag string) (string, error)
	FindTagsForCommit(ctx context.Context, owner, repo, sha string) ([]string, error)
	CommitTags(ctx context.Context, owner, repo string) (map[string][]string, error)
	CommitsAfter(ctx context.Context, owner, repo, sha, branch string) ([]string, error)
	GetReleaseByTag(ctx context.Context, owner, repo, tag string) (githubclient.Release, error)
	ListReleases(ctx context.Context, owner, repo string) ([]githubclient.Release, error)
	Reachable(ctx context.Context, owner, repo, ref, branch string) (bool, error)
	CheckRunsForRef(ctx context.Context, owner, repo, ref string) ([]*github.CheckRun, error)
	ListWorkflowRunsForSHA(ctx context.Context, owner, repo, sha string) ([]githubclient.WorkflowRun, error)
	ListCommitStatuses(ctx context.Context, owner, repo, sha string) ([]githubclient.CommitStatus, error)
	ListWorkflowRunJobs(ctx context.Context, owner, repo string, runID int64) ([]githubclient.WorkflowJob, error)
	JobLog(ctx context.Context, owner, repo string, jobID int64) (io.ReadCloser, error)
	ListDirectory(ctx context.Context, owner, repo, path, ref string) ([]string, error)
	GetFile(ctx context.Context, owner, repo, path, ref string) (githubclient.RepositoryFile, error)
	IsPrivateRepository(ctx context.Context, owner, repo string) (bool, error)
}

// CircleCI is what the wait reads from CircleCI; *circleciclient.Client is
// one.
type CircleCI interface {
	FindPipelineByTag(ctx context.Context, org, repo, tag string) (*circleciclient.Pipeline, error)
	ListPipelineWorkflows(ctx context.Context, pipelineID string) ([]circleciclient.Workflow, error)
	ListWorkflowJobs(ctx context.Context, workflowID string) ([]circleciclient.Job, error)
	GetProjectJob(ctx context.Context, org, repo string, number int64) (*circleciclient.ProjectJob, error)
	GetPipeline(ctx context.Context, id string) (*circleciclient.PipelineDetail, error)
	GetProjectPipeline(ctx context.Context, org, repo string, number int64) (*circleciclient.PipelineDetail, error)
	FailedStepsOutput(ctx context.Context, org, repo string, number int64) (string, error)
}

// EntryFinder returns the team-file entry that declares a repository, and
// false when no team file does.
type EntryFinder interface {
	FindEntry(ctx context.Context, owner, repo string) (*reposetup.Fields, bool, error)
}

// Prober answers whether an artifact is in its registry: the digest when it
// is, found false when the registry knows no such manifest, and an error for
// every other answer, which is a tooling failure and not a slow pipeline.
type Prober interface {
	Probe(ctx context.Context, artifact Artifact) (digest string, found bool, err error)
}

// CatalogReader says whether a catalog's index lists a chart version.
type CatalogReader interface {
	Lists(ctx context.Context, catalog, chart, version string) (bool, error)
}

// Config configures a Waiter.
type Config struct {
	// Owner and Repo name the repository. Required.
	Owner, Repo string
	// Version is the release to wait for, vX.Y.Z or X.Y.Z; empty with PR.
	Version string
	// PR is the merged pull request whose tag is waited for; 0 with Version.
	PR int
	// MergeCommitSHA is, with PR, the merge commit the caller knows already
	// (devctl pr merge, right after its merge); empty reads it from the pull
	// request.
	MergeCommitSHA string
	// PreferPromoted, with PR, follows a release candidate on the merge
	// commit to its promotion: the lowest stable release that contains the
	// merge commit is waited for instead. Before the promote the candidate
	// is, with Result.PromotePending set. devctl rollout wait sets it: an
	// installation that follows stable releases never deploys the candidate.
	PreferPromoted bool
	// Timeout bounds the wait; zero means DefaultTimeout. With Catalog,
	// repository publication evidence permits one CatalogPublishGrace extension.
	Timeout time.Duration
	// SinglePoll returns pending (exit 2) instead of waiting for another poll.
	SinglePoll bool
	// Catalog also waits for the catalog index to list every chart.
	Catalog bool
	// Images name the images a tag pipeline pushes outside the
	// architect orb (a plain docker push), which its configuration cannot
	// tell: repository paths such as giantswarm/dex, or with the public or
	// private registry host in front. Each is expected as <image>:<tag>, the
	// git tag as written ($CIRCLE_TAG, v2.43.3), beside what the push jobs
	// name (giantswarm/devctl#2418).
	Images []string
	// Charts name the charts a hand-written tag pipeline pushes outside the
	// architect orb (a helm push of its own), which its configuration cannot
	// tell either: repository paths such as giantswarm/kagent/helm/kagent,
	// or with the registry host in front. Each is expected as
	// <chart>:<version>, the bare version helm requires.
	Charts []string
	// FailedLogLines, when positive, makes a failed tag pipeline read the
	// log of each failed job once and keep that many of its last lines in
	// Result.FailedJobs, read and trimmed as pr wait's --failed-log does. A
	// green or pending tag reads no log.
	// prwait.FullFailedLogLines keeps the full log; zero reads no log.
	FailedLogLines int

	// GitHub is required. Entries and Registry are required; CircleCI is
	// called once when the tag carries a .circleci/config.yml, so a
	// repository without CircleCI needs no CircleCI token, and
	// [circleciclient.ErrFromStatuses] from it judges the tag's CircleCI
	// jobs from their commit statuses, as CircleCIFromStatuses does, with a
	// warning. CatalogIndex is required with Catalog.
	GitHub       GitHub
	Entries      EntryFinder
	CircleCI     func(ctx context.Context) (CircleCI, error)
	Registry     Prober
	CatalogIndex CatalogReader
	// CircleCIFromStatuses, without CircleCI, reads a tag pipeline on
	// CircleCI through the commit statuses it posts to GitHub alone: the
	// jobs the tag's configuration runs on the tag are listed from it, and
	// the tag's CI is green once each has posted and none is pending or
	// failed. FailedLogLines reads no CircleCI log then.
	// Release-assets waits still need a pipeline verified by tag and time
	// out in this mode: commit statuses cannot distinguish a promotion
	// from its candidate on the same commit.
	CircleCIFromStatuses bool

	// Endpoints name the registries. Zero means production.
	Endpoints agentcli.Endpoints
	// Clock paces the polls; zero means the wall clock at scale 1.
	Clock agentcli.Clock
	// Rate is the rate limit of the last GitHub response, the interval's
	// input; nil keeps the floor.
	Rate func() githubclient.RateLimit
	// Progress receives one line per step; nil is silent.
	Progress *agentcli.Progress
	// Warn receives the warnings the document carries beside the result: a
	// team-file entry whose release model lags the repository's workflows,
	// or artifacts a repository-owned job publishes that remain unchecked.
	// Nil drops them.
	Warn func(message string)
}

// ImageFlagUsage is the help of --image on the commands that wait for a
// release.
const ImageFlagUsage = "An image the tag pipeline pushes outside the architect orb (a plain docker push), as <owner>/<name> or with the registry host in front; expected as <image>:<git tag>, the tag as written (v1.2.3). Repeatable"

// ChartFlagUsage is the help of --chart on the commands that wait for a
// release.
const ChartFlagUsage = "A chart the hand-written tag pipeline pushes in a way neither the configuration nor the root Makefile shows, as its repository path (giantswarm/kagent/helm/kagent) or with the registry host in front; expected as <chart>:<version>, the bare version (1.2.3). Repeatable"

// Waiter runs one wait.
type Waiter struct {
	config   Config
	clock    agentcli.Clock
	progress *agentcli.Progress
	circleci CircleCI
	// baseRef is the pull request's base, read only when branch filters need it.
	baseRef string
	// statusesOnly: the tag's CI is on CircleCI and read through its commit
	// statuses (Config.CircleCIFromStatuses); circleJobs are the jobs the
	// tag's configuration runs, each expected to post a status.
	statusesOnly bool
	circleJobs   []string
	// releasePending names the release-assets evidence still missing.
	releasePending string
	// untagged is, while a pull request's tag is awaited, what the merge
	// commit's auto-release run was doing at the last poll, for the
	// timeout's reason.
	untagged string
	// unanswered is, while the tag's CI goes unanswered (CircleCI or GitHub
	// failing every try of a read), the last such failure, for the
	// timeout's reason; empty once a read is answered.
	unanswered string
	// statusPipelines is the tag pipeline's resolution from the tag
	// commit's CircleCI statuses, for when the pipeline listing does not
	// name it.
	statusPipelines statusPipelines
	// pendingStatuses are, once the artifacts are available and the tag's CI
	// green, the contexts of the tag commit's statuses still pending, for the
	// heartbeat and the timeout's reason.
	pendingStatuses []string
	// catalogWaiting names the charts still missing from Pages, distinguishing
	// repository publication from Pages publication.
	catalogWaiting  []string
	catalogExtended bool
	// warned are the warnings given already, each given once.
	warned map[string]bool
}

// New validates config and returns a Waiter.
func New(config Config) (*Waiter, error) {
	if config.Owner == "" || config.Repo == "" {
		return nil, usageErr("the repository is required as owner/repo")
	}
	if (config.Version == "") == (config.PR == 0) {
		return nil, usageErr("exactly one of a version and --pr is required")
	}
	if config.Version != "" {
		if _, err := ParseVersion(config.Version); err != nil {
			return nil, err
		}
	}
	if config.GitHub == nil || config.Entries == nil || config.Registry == nil || (config.CircleCI == nil) == !config.CircleCIFromStatuses {
		return nil, usageErr("%T.GitHub, Entries and Registry must not be empty, and exactly one of CircleCI and CircleCIFromStatuses set", config)
	}
	if config.Catalog && config.CatalogIndex == nil {
		return nil, usageErr("%T.CatalogIndex must not be empty with Catalog", config)
	}
	if config.Timeout <= 0 {
		config.Timeout = DefaultTimeout
	}
	if config.Endpoints == (agentcli.Endpoints{}) {
		config.Endpoints = agentcli.DefaultEndpoints()
	}
	for _, image := range config.Images {
		if _, _, err := namedImage(image, config.Endpoints); err != nil {
			return nil, err
		}
	}
	for _, chart := range config.Charts {
		if _, _, err := namedChart(chart, config.Endpoints); err != nil {
			return nil, err
		}
	}
	if config.Progress == nil {
		config.Progress = agentcli.NewProgress(nil, false)
	}
	return &Waiter{config: config, clock: config.Clock, progress: config.Progress}, nil
}

// Wait runs the wait and fills result as it learns; the error is the
// outcome of the exit-code table, nil when every artifact is available.
// result is partially filled when the error is not nil: what was known when
// the wait ended.
func (w *Waiter) Wait(ctx context.Context, result *Result) error {
	*result = NewResult(w.config.Owner + "/" + w.config.Repo)
	parent := ctx
	ctx, cancel := w.clock.Timeout(ctx, w.config.Timeout)
	defer cancel()

	err := w.wait(ctx, parent, result)
	var ambiguous *AmbiguousReleaseError
	if errors.As(err, &ambiguous) {
		result.ConflictingTags = ambiguous.Tags
	}
	if w.config.SinglePoll {
		return agentcli.SinglePollOutcome(ctx, err)
	}
	if err != nil && ctx.Err() != nil && !isOutcome(err) {
		return w.timeout(result)
	}
	return err
}

func (w *Waiter) wait(ctx, parent context.Context, result *Result) error {
	owner, repo := w.config.Owner, w.config.Repo

	// The release model decides how a version is found for a pull request,
	// so it is read at the merge commit before the tag is looked for; with
	// a version the tag is the reference for everything.
	var content *TagContent
	var entry *reposetup.Fields
	if w.config.PR != 0 {
		sha, err := w.mergeCommit(ctx)
		if err != nil {
			return err
		}
		result.SHA = sha
		w.progress.Printf("pull request #%d merged as %s", w.config.PR, short(sha))

		content, entry, err = w.readModels(ctx, sha, result)
		if err != nil {
			return err
		}
		if result.ReleaseModel != ReleaseModelAutoRelease {
			return noReleaseErr("%s/%s releases through the %s workflow, which does not tag the merge commit of #%d: a release of it is waited for by its version", owner, repo, result.ReleaseModel, w.config.PR)
		}
		tag, tagSHA, err := w.awaitTagForCommit(ctx, sha, content)
		if err != nil {
			return err
		}
		result.Tag = tag
		if tagSHA != sha {
			// A later commit's tag carries the merge: the release is read
			// at that commit.
			result.SHA = tagSHA
			content, entry, err = w.readModels(ctx, tagSHA, result)
			if err != nil {
				return err
			}
		}
		if w.config.PreferPromoted && isPrerelease(strings.TrimPrefix(tag, "v")) {
			content, err = w.followPromotion(ctx, sha, content, result)
			if err != nil {
				return err
			}
		}
	} else {
		version, _ := ParseVersion(w.config.Version)
		tag, sha, err := w.awaitTag(ctx, version)
		if err != nil {
			return err
		}
		result.Tag, result.SHA = tag, sha
		content, entry, err = w.readModels(ctx, sha, result)
		if err != nil {
			return err
		}
	}
	w.progress.Printf("tag %s at %s: release model %s, CI %s", result.Tag, short(result.SHA), result.ReleaseModel, result.CIModel)

	private, err := w.config.GitHub.IsPrivateRepository(ctx, owner, repo)
	if err != nil {
		return fmt.Errorf("reading the repository: %w", err)
	}
	image, version := tagVersion(result.Tag)

	if content.HasCircleCI() && w.config.CircleCIFromStatuses {
		w.statusesOnly = true
		if err := w.listCircleJobs(ctx, result); err != nil {
			return err
		}
	} else if content.HasCircleCI() {
		client, err := w.config.CircleCI(ctx)
		switch {
		case errors.Is(err, circleciclient.ErrFromStatuses):
			w.warn(err.Error())
			w.statusesOnly = true
			if err := w.listCircleJobs(ctx, result); err != nil {
				return err
			}
		case err != nil:
			return err
		default:
			w.circleci = boundedCircleCI{CircleCI: client, clock: w.clock}
		}
	}

	plan := &plan{version: version, private: private, content: content, entry: entry}
	switch result.CIModel {
	case CIModelGenerated:
		if entry == nil {
			return usageErr("no team-file entry declares %s/%s, and the artifacts of its generated pipeline (%s at %s) are named by the entry", owner, repo, circleCIWorkflows, short(result.SHA))
		}
		artifacts, err := GeneratedArtifacts(*entry, repo, image, version, *content, private, w.config.Endpoints, TagChartNames(ctx, w.config.GitHub, owner, repo, result.SHA))
		if err != nil {
			return err
		}
		plan.setArtifacts(result, artifacts)
		if content.HasCustomCircleCI() {
			plan.customJobs, err = CustomPushJobs(ctx, w.config.GitHub, owner, repo, result.SHA, *content)
			if err != nil {
				return err
			}
			plan.uncheckedImages, err = readUncheckedImageJobs(ctx, w.config.GitHub, owner, repo, result.SHA, *content)
			if err != nil {
				return err
			}
			plan.custom = len(plan.customJobs) > 0 || len(plan.uncheckedImages) > 0
			w.progress.Printf("%s/%s at %s declares %d push job(s) beyond the entry's artifacts", circleCIDir, circleCICustom, short(result.SHA), len(plan.customJobs))
		}
	case CIModelHandWritten:
		// An image's release of a multi-image repository cut before its
		// generated pipeline: the flavour names the image the hand-written
		// one pushed, which may generate its jobs at run time, out of reach
		// of the configuration. An image the caller names is read from the
		// pipeline's jobs as for any hand-written pipeline.
		if entryNamesImage(entry, result.Tag) && len(w.config.Images) == 0 && len(w.config.Charts) == 0 {
			artifacts, err := GeneratedArtifacts(*entry, repo, image, version, *content, private, w.config.Endpoints, nil)
			if err != nil {
				return err
			}
			plan.setArtifacts(result, artifacts)
		}
	case CIModelNone:
		// Nothing to derive: no CircleCI means no image and no chart.
		plan.setArtifacts(result, nil)
	}
	if len(w.config.Images) > 0 && result.CIModel == CIModelGenerated {
		images, err := namedImageArtifacts(w.config.Images, result.Tag, private, w.config.Endpoints)
		if err != nil {
			return err
		}
		plan.setArtifacts(result, dedupe(append(result.Artifacts, images...)))
	} else if len(w.config.Images) > 0 && result.CIModel != CIModelHandWritten {
		w.warn(fmt.Sprintf("--image names the images of a CircleCI tag pipeline; the CI of %s is %s, whose artifacts are derived as before, so %s is not probed", result.Tag, result.CIModel, strings.Join(w.config.Images, ", ")))
	}
	if len(w.config.Charts) > 0 && result.CIModel != CIModelHandWritten {
		w.warn(fmt.Sprintf("--chart names the charts of a hand-written tag pipeline; the CI of %s is %s, whose artifacts are derived as before, so %s is not probed", result.Tag, result.CIModel, strings.Join(w.config.Charts, ", ")))
	}
	for _, a := range result.Artifacts {
		w.progress.Printf("expecting %s %s", a.Kind, a.Reference)
	}
	err = w.loop(ctx, result, plan)
	if err == nil || w.config.SinglePoll || !w.config.Catalog || !plan.catalogReady || ctx.Err() == nil || parent.Err() != nil {
		return err
	}
	if isOutcome(err) && agentcli.Exit(err) != agentcli.ExitTimeout {
		return err
	}
	// Keep the same plan and evidence, with one extension from the caller's
	// context. The ordinary deadline cannot cancel this Pages allowance.
	ctx, cancel := w.clock.Timeout(parent, CatalogPublishGrace)
	defer cancel()
	w.catalogExtended = true
	w.progress.Printf("catalog charts are in their repositories; allowing %s more for Pages publication", CatalogPublishGrace)
	return w.loop(ctx, result, plan)
}

// mergeCommit is the merge commit of the pull request: the one the caller
// knows, or the one GitHub reports for a merged pull request.
func (w *Waiter) mergeCommit(ctx context.Context) (string, error) {
	if w.config.MergeCommitSHA != "" {
		return w.config.MergeCommitSHA, nil
	}
	owner, repo := w.config.Owner, w.config.Repo
	merge, err := w.config.GitHub.GetPullRequestMerge(ctx, owner, repo, w.config.PR)
	if err != nil {
		return "", fmt.Errorf("reading pull request #%d: %w", w.config.PR, err)
	}
	if !merge.Merged {
		return "", notApplicableErr("pull request %s/%s#%d is %s and not merged: there is no release to wait for", owner, repo, w.config.PR, merge.State)
	}
	w.baseRef = merge.BaseRef
	return merge.MergeCommitSHA, nil
}

// followPromotion turns the release candidate result.Tag, the tag on the
// merge commit sha, into its promotion when one exists: the tag and its
// commit become the promoted release's, whose content is returned. Without
// one the candidate stays and the promote is pending.
func (w *Waiter) followPromotion(ctx context.Context, sha string, content *TagContent, result *Result) (*TagContent, error) {
	owner, repo := w.config.Owner, w.config.Repo
	result.Candidate = result.Tag
	promoted, err := w.promotion(ctx, sha, result.Candidate)
	if err != nil {
		return nil, err
	}
	if promoted == "" {
		result.PromotePending = true
		w.progress.Printf("%s is a release candidate and no promoted release contains #%d yet: waiting for the candidate, the promote is pending", result.Candidate, w.config.PR)
		return content, nil
	}
	tagSHA, err := w.config.GitHub.GetTagSHA(ctx, owner, repo, promoted)
	if err != nil {
		return nil, fmt.Errorf("reading tag %s: %w", promoted, err)
	}
	content, err = ReadTagContent(ctx, w.config.GitHub, owner, repo, tagSHA)
	if err != nil {
		return nil, err
	}
	result.Tag, result.SHA = promoted, tagSHA
	w.progress.Printf("%s, the release candidate of #%d, is promoted as %s", result.Candidate, w.config.PR, promoted)
	return content, nil
}

// promotion is the promoted release that carries the merge commit sha of the
// release candidate: the lowest published stable release above the
// candidate whose tag contains sha. Empty before the promote.
func (w *Waiter) promotion(ctx context.Context, sha, candidate string) (string, error) {
	owner, repo := w.config.Owner, w.config.Repo
	floor, err := semver.NewVersion(candidate)
	if err != nil {
		return "", nil
	}
	releases, err := w.config.GitHub.ListReleases(ctx, owner, repo)
	if err != nil {
		return "", fmt.Errorf("listing the releases of %s/%s: %w", owner, repo, err)
	}
	type stable struct {
		tag     string
		version *semver.Version
	}
	var stables []stable
	for _, r := range releases {
		v, err := semver.NewVersion(r.Tag)
		if err != nil || !r.Published || r.Prerelease || v.Prerelease() != "" || !v.GreaterThan(floor) {
			continue
		}
		stables = append(stables, stable{r.Tag, v})
	}
	slices.SortFunc(stables, func(a, b stable) int { return a.version.Compare(b.version) })
	for _, s := range stables {
		contains, err := w.config.GitHub.Reachable(ctx, owner, repo, sha, s.tag)
		if err != nil {
			return "", fmt.Errorf("comparing %s with %s: %w", short(sha), s.tag, err)
		}
		if contains {
			return s.tag, nil
		}
	}
	return "", nil
}

// plan is what the loop knows beyond the document.
type plan struct {
	version string
	private bool
	content *TagContent
	entry   *reposetup.Fields
	// derived says the expected artifacts are known; hand-written CI
	// derives them from the tag pipeline's jobs once those exist.
	derived bool
	// customJobs are the push jobs a generated pipeline's custom.yml adds;
	// custom says they are still to be matched with the tag pipeline's
	// jobs, once those exist.
	customJobs []PushJob
	custom     bool
	// uncheckedImages are repository-owned publishers whose repositories
	// cannot be derived; matching tag jobs are warned about once known.
	uncheckedImages []uncheckedImageJob
	// releaseAssets: no image and no chart; the wait is on the published
	// release and the tag's workflows.
	releaseAssets bool
	// charts are the catalog names of the chart artifacts, for --catalog.
	charts []chartArtifact
	// catalogs are the catalogs --catalog reads, one per chart, once known.
	catalogs []string
	// catalogConfirmed caches repository evidence per chart. catalogReady
	// means every chart still missing from Pages has that evidence.
	catalogConfirmed map[int]bool
	catalogReady     bool
	// failures counts consecutive registry failures that were not answers.
	failures map[string]int
}

// setArtifacts records the expected artifacts; none means the wait is on
// the published release and the tag's workflows.
func (p *plan) setArtifacts(result *Result, artifacts []Artifact) {
	if artifacts == nil {
		artifacts = []Artifact{}
	}
	result.Artifacts = artifacts
	p.derived = true
	p.index(result)
}

// addArtifacts adds the artifacts of a generated pipeline's custom.yml to
// those the entry names.
func (p *plan) addArtifacts(result *Result, artifacts []Artifact) {
	result.Artifacts = dedupe(append(result.Artifacts, artifacts...))
	p.custom = false
	p.index(result)
}

func (p *plan) index(result *Result) {
	p.releaseAssets = len(result.Artifacts) == 0
	p.charts = nil
	for _, a := range result.Artifacts {
		// A chart --chart names goes to no catalog.
		if a.Kind == KindChart && a.catalog != "" {
			p.charts = append(p.charts, chartArtifact{name: a.chart, catalog: a.catalog, catalogTest: a.catalogTest})
		}
	}
}

type chartArtifact struct{ name, catalog, catalogTest string }

// loop polls until every artifact is available and the tag's CI is green,
// the tag's CI failed or the deadline passed.
func (w *Waiter) loop(ctx context.Context, result *Result, p *plan) error {
	for {
		// The jobs name the artifacts of hand-written and custom CI. For
		// release assets they also say whether the tag uploads binaries.
		needJobs := (!p.derived && result.CIModel == CIModelHandWritten) || p.custom || p.releaseAssets
		state, err := w.pipelineState(ctx, result, needJobs)
		if unanswered(ctx, err) {
			// An API that does not answer says nothing about the release:
			// the next poll reads again, until the deadline.
			w.unanswered = err.Error()
			if ctx.Err() != nil {
				return w.timeout(result)
			}
			// The registry answers for the artifacts whatever CircleCI
			// does: what it serves is available, never missing for want
			// of a CI answer.
			if p.derived {
				if err := w.probe(ctx, result, p); err != nil {
					if ctx.Err() != nil {
						return w.timeout(result)
					}
					return err
				}
			}
			if w.config.SinglePoll {
				return agentcli.NewExitError(agentcli.ExitTimeout, agentcli.VerdictPending, "the tag's CI went unanswered: %s", w.unanswered)
			}
			w.progress.Printf("the tag's CI went unanswered (%s); reading again in %s", err, w.interval())
			w.progress.Waiting(w.clock.Now(), "an answer from the tag's CI: "+err.Error())
			if err := w.clock.Sleep(ctx, w.interval()); err != nil {
				return w.timeout(result)
			}
			continue
		}
		if err != nil {
			return err
		}
		w.unanswered = ""
		// The registry answers for the artifacts even when CI has failed.
		// Observe them before returning that independent pipeline verdict.
		err = w.updateArtifacts(ctx, result, p, state)
		if state.failed {
			if err != nil {
				w.warn(fmt.Sprintf("reading artifact availability for %s: %v", result.Tag, err))
			}
			if w.config.FailedLogLines > 0 || w.config.FailedLogLines == prwait.FullFailedLogLines {
				result.FailedJobs = w.failedJobs(ctx, state)
			}
			return ciFailedErr("the tag pipeline of %s failed: %s", result.Tag, strings.Join(state.failedJobs, ", "))
		}

		if err != nil {
			return err
		}

		done := false
		switch {
		case !p.derived || p.custom:
		case p.releaseAssets:
			done, err = w.releasePublished(ctx, result, state)
			if err != nil {
				return err
			}
		default:
			// The artifacts the sources name are not the whole release: a
			// repository's own tag jobs outside the architect orb push more,
			// and a job signs what it pushed after the digest resolves. The
			// release is out when the tag pipeline is green as well.
			done = allAvailable(result.Artifacts)
			if done && !state.green {
				w.progress.Printf("every artifact is available; %s", stillRunning(result.Pipeline))
				done = false
			}
			if done && w.config.Catalog {
				done, err = w.catalogLists(ctx, result, p)
				if err != nil {
					return err
				}
			}
		}
		if done && result.Pipeline != nil && len(result.Pipeline.Unfinished) > 0 {
			// The document is what the caller acts on: a release it lists
			// unfinished workflows of is not available.
			done = false
		}
		if done {
			// The tag pipeline is not every status of its commit: a late
			// job, the branch pipeline and other CIs report there too, and
			// devctl release promote gates on them all.
			done, err = w.commitStatusesFinal(ctx, result)
			if unanswered(ctx, err) {
				w.unanswered, done, err = err.Error(), false, nil
			}
			if err != nil {
				return err
			}
		} else {
			w.pendingStatuses = nil
		}
		if done {
			return nil
		}

		pending := w.pending(result, p, state)
		if w.config.SinglePoll {
			return agentcli.NewExitError(agentcli.ExitTimeout, agentcli.VerdictPending, "waiting for %s", pending)
		}
		w.progress.Waiting(w.clock.Now(), pending)
		if err := w.clock.Sleep(ctx, w.interval()); err != nil {
			return w.timeout(result)
		}
	}
}

// updateArtifacts derives the expected artifacts once their jobs are known
// and probes those not yet available, independently of the pipeline verdict.
func (w *Waiter) updateArtifacts(ctx context.Context, result *Result, p *plan, state *pipelineState) error {
	owner, repo := w.config.Owner, w.config.Repo
	if !p.derived && result.CIModel == CIModelHandWritten && state.jobs != nil {
		artifacts, warnings, err := HandWrittenArtifacts(ctx, w.config.GitHub, owner, repo, result.SHA, p.version, result.Tag, *p.content, state.jobs, p.private, w.config.Images, w.config.Charts, w.config.Endpoints)
		if err != nil {
			return err
		}
		for _, warning := range warnings {
			w.warn(warning)
		}
		p.setArtifacts(result, artifacts)
		for _, a := range artifacts {
			w.progress.Printf("expecting %s %s", a.Kind, a.Reference)
		}
	}
	if p.custom && state.jobs != nil {
		artifacts, err := CustomArtifacts(ctx, w.config.GitHub, owner, repo, result.SHA, p.version, p.customJobs, state.jobs, p.private, w.config.Endpoints)
		if err != nil {
			return err
		}
		w.warnUncheckedImageJobs(p.uncheckedImages, state.jobs)
		p.addArtifacts(result, artifacts)
		for _, a := range artifacts {
			w.progress.Printf("expecting %s %s (%s/%s)", a.Kind, a.Reference, circleCIDir, circleCICustom)
		}
	}

	if p.derived {
		if err := w.probe(ctx, result, p); err != nil {
			return err
		}
	}
	return nil
}

// pending names what the wait still waits for, for the heartbeat of a wait
// without --progress: the artifacts not in their registry, the jobs a
// derivation needs, the tag's CI and the release.
func (w *Waiter) pending(result *Result, p *plan, state *pipelineState) string {
	var parts []string
	for _, a := range result.Artifacts {
		if a.State != StateAvailable {
			parts = append(parts, a.Kind+" "+a.Reference)
		}
	}
	if !p.derived || p.custom {
		parts = append(parts, "the tag pipeline's jobs, which name the artifacts")
	}
	switch {
	case !state.green && w.circleci == nil && !w.statusesOnly:
		parts = append(parts, fmt.Sprintf("the Actions runs of %s", result.Tag))
	case !state.green:
		parts = append(parts, stillRunning(result.Pipeline))
	case len(w.pendingStatuses) > 0:
		parts = append(parts, fmt.Sprintf("the commit statuses of %s: %s pending", short(result.SHA), strings.Join(w.pendingStatuses, ", ")))
	case p.releaseAssets:
		if w.releasePending != "" {
			parts = append(parts, w.releasePending)
		} else {
			parts = append(parts, fmt.Sprintf("the release of %s published", result.Tag))
		}
	case w.config.Catalog && len(parts) == 0:
		parts = append(parts, w.catalogWaiting...)
	}
	return strings.Join(parts, "; ")
}

// probe asks the registry for every artifact still missing.
func (w *Waiter) probe(ctx context.Context, result *Result, p *plan) error {
	if p.failures == nil {
		p.failures = map[string]int{}
	}
	for i := range result.Artifacts {
		a := &result.Artifacts[i]
		if a.State == StateAvailable || a.Kind == KindReleaseAsset {
			continue
		}
		digest, found, err := w.config.Registry.Probe(ctx, *a)
		if err != nil {
			// The wait's own deadline is no registry failure; a real error stays.
			if ctx.Err() == nil || !errors.Is(err, ctx.Err()) {
				a.LastProbeError = err.Error()
			}
			if ctx.Err() != nil {
				return err
			}
			var answer *RegistryAnswerError
			if errors.As(err, &answer) {
				if answer.anonymousDenied {
					a.State = StateInaccessible
				}
				return usageErr("%s: %v", a.Reference, err)
			}
			p.failures[a.Reference]++
			if p.failures[a.Reference] >= registryFailureLimit {
				return usageErr("probing %s failed %d times in a row: %v", a.Reference, p.failures[a.Reference], err)
			}
			w.progress.Printf("%s: probe failed (%v), retrying", a.Reference, err)
			continue
		}
		p.failures[a.Reference] = 0
		a.LastProbeError = ""
		if found {
			a.Digest, a.State = digest, StateAvailable
			w.progress.Printf("%s %s available (%s)", a.Kind, a.Reference, digest)
		} else {
			w.progress.Printf("%s %s not in the registry yet", a.Kind, a.Reference)
		}
	}
	return nil
}

// registryFailureLimit is how many consecutive non-answers (a connection
// refused, a timeout) a probe tolerates before the wait ends as a tooling
// failure.
const registryFailureLimit = 3

// releasePublished is the release-assets verdict: the release exists and is
// not a draft, every workflow of the tag finished green, and a pipeline
// that uploads release assets has at least one asset on its own release.
func (w *Waiter) releasePublished(ctx context.Context, result *Result, state *pipelineState) (bool, error) {
	w.releasePending = ""
	if (w.circleci != nil || w.statusesOnly) && w.statusPipelines.pipeline == nil {
		// The candidate and stable tag can share a commit. Its statuses
		// alone never prove that the stable tag's pipeline has finished.
		w.releasePending = fmt.Sprintf("no CircleCI pipeline verified for tag %s; commit statuses alone cannot identify the tag's pipeline", result.Tag)
		w.progress.Printf("%s", w.releasePending)
		return false, nil
	}
	if !state.green {
		w.progress.Printf("the tag's workflows have not all finished")
		return false, nil
	}
	release, err := w.config.GitHub.GetReleaseByTag(ctx, w.config.Owner, w.config.Repo, result.Tag)
	if githubclient.IsNotFound(err) {
		w.progress.Printf("no release for %s yet", result.Tag)
		return false, nil
	}
	if err != nil {
		return false, fmt.Errorf("reading the release of %s: %w", result.Tag, err)
	}
	if !release.Published {
		w.progress.Printf("the release of %s is a draft", result.Tag)
		return false, nil
	}
	result.Artifacts = make([]Artifact, 0, len(release.Assets))
	for _, asset := range release.Assets {
		result.Artifacts = append(result.Artifacts, Artifact{Kind: KindReleaseAsset, Reference: asset.URL, Digest: asset.Digest, State: StateAvailable})
	}
	count := len(release.Assets)
	result.ReleaseAssetCount = &count
	w.progress.Printf("release %s published with %d asset(s)", result.Tag, len(release.Assets))
	if count == 0 && result.Pipeline != nil && len(result.Pipeline.AssetUploadJobs) > 0 {
		w.releasePending = fmt.Sprintf("release %s has 0 assets after pipeline %d's %s; waiting for at least one release asset", result.Tag, result.Pipeline.Number, strings.Join(result.Pipeline.AssetUploadJobs, ", "))
		w.progress.Printf("%s", w.releasePending)
		return false, nil
	}
	return true, nil
}

// chartCatalogs are the catalogs the tag pipeline pushed each chart to: the
// production catalog, or the test catalog for a pre-release when the tag's
// architect orb sends pre-releases there.
func (w *Waiter) chartCatalogs(ctx context.Context, result *Result, p *plan) ([]string, error) {
	toTest := false
	if isPrerelease(p.version) {
		pin, err := ArchitectOrbPin(ctx, w.config.GitHub, w.config.Owner, w.config.Repo, result.SHA, *p.content)
		if err != nil {
			return nil, err
		}
		toTest = PrereleasesToTestCatalog(pin)
		if toTest {
			w.progress.Printf("%s is a pre-release and architect orb %s sends it to the test catalog", p.version, pin)
		}
	}
	catalogs := make([]string, len(p.charts))
	for i, c := range p.charts {
		catalogs[i] = c.catalog
		if toTest {
			catalogs[i] = c.catalogTest
		}
	}
	return catalogs, nil
}

// awaitTag polls until one spelling of the version exists as a tag.
func (w *Waiter) awaitTag(ctx context.Context, version Version) (tag, sha string, err error) {
	for {
		for _, candidate := range version.Tags() {
			sha, err := w.config.GitHub.GetTagSHA(ctx, w.config.Owner, w.config.Repo, candidate)
			if githubclient.IsNotFound(err) {
				continue
			}
			if err != nil {
				return "", "", fmt.Errorf("reading tag %s: %w", candidate, err)
			}
			return candidate, sha, nil
		}
		if w.config.SinglePoll {
			return "", "", agentcli.NewExitError(agentcli.ExitTimeout, agentcli.VerdictPending, "waiting for tag %s in %s/%s", version.Tags()[0], w.config.Owner, w.config.Repo)
		}
		w.progress.Printf("tag %s does not exist yet", version.Tags()[0])
		w.progress.Waiting(w.clock.Now(), fmt.Sprintf("tag %s to exist", version.Tags()[0]))
		if err := w.clock.Sleep(ctx, w.interval()); err != nil {
			return "", "", timeoutErr("tag %s did not appear in %s/%s within %s", version.Tags()[0], w.config.Owner, w.config.Repo, w.config.Timeout)
		}
	}
}

// awaitTagForCommit polls until a tag points at the merge commit, or the
// merge commit's auto-release run shows that none will, and returns the tag
// and its commit. A run that finished without a tag decided the commits
// since the last release warrant none: the release that carries the merge is
// then the first tag on the run's branch (the pull request's base branch)
// after the merge commit, and without one no release follows the merge. A run
// that failed before it tagged is the release's CI failure, and a run
// cancelled before it tagged was superseded by a newer push, whose tag
// carries the merge. The tags on the merge commit are read before its
// workflows: a commit that predates the auto-release workflow may still
// carry release tags.
func (w *Waiter) awaitTagForCommit(ctx context.Context, sha string, content *TagContent) (tag, tagSHA string, err error) {
	owner, repo, number := w.config.Owner, w.config.Repo, w.config.PR
	auto, _ := content.releaseWorkflows()
	if len(auto) == 0 {
		tag, err := w.commitTag(ctx, sha)
		if tag != "" || err != nil {
			return tag, sha, err
		}
		// The entry declares auto-release ahead of the repository: no
		// workflow at the merge commit tags it.
		return "", "", noReleaseErr("the team-file entry of %s/%s declares auto-release, but %s at %s holds no auto-release workflow: nothing tags the merge commit of #%d", owner, repo, workflowsDir, short(sha), number)
	}
	branchChecked := false
	for {
		tag, err := w.commitTag(ctx, sha)
		if tag != "" || err != nil {
			return tag, sha, err
		}
		if !branchChecked {
			if err := w.checkAutoReleaseBranch(ctx, sha, auto); err != nil {
				return "", "", err
			}
			branchChecked = true
		}
		run, err := w.autoReleaseRun(ctx, sha, auto)
		if err != nil {
			return "", "", err
		}
		if run != nil && run.Status == statusCompleted {
			// The run tags before it finishes, so a tag it made is in a
			// listing read after it finished.
			tag, err := w.commitTag(ctx, sha)
			if tag != "" || err != nil {
				return tag, sha, err
			}
			switch run.Conclusion {
			case "success", "neutral", "skipped":
				tag, tagSHA, err := w.firstTagAfter(ctx, sha, run.HeadBranch)
				if err != nil {
					return "", "", err
				}
				if tag != "" {
					w.progress.Printf("the %s run of %s tagged nothing; %s at %s on %s is the first release that carries #%d", run.Name, short(sha), tag, short(tagSHA), run.HeadBranch, number)
					return tag, tagSHA, nil
				}
				return "", "", noReleaseErr("the %s run %s of the merge commit %s of %s/%s#%d into %s finished without a tag, and no later tag on %s carries it: the commits since the last release warrant none", run.Name, run.URL, short(sha), owner, repo, number, run.HeadBranch, run.HeadBranch)
			case "cancelled":
				return "", "", notApplicableErr("the %s run %s of the merge commit %s of %s/%s#%d was cancelled before it tagged: a newer push to %s supersedes a pending run, and the next tag on %s carries #%d; wait for that version", run.Name, run.URL, short(sha), owner, repo, number, run.HeadBranch, run.HeadBranch, number)
			}
			return "", "", ciFailedErr("the %s run %s of the merge commit %s of %s/%s#%d concluded %s before it tagged", run.Name, run.URL, short(sha), owner, repo, number, run.Conclusion)
		}
		w.untagged = "no auto-release run of it has started"
		if run != nil {
			w.untagged = fmt.Sprintf("the %s run %s is %s", run.Name, run.URL, run.Status)
		}
		if w.config.SinglePoll {
			return "", "", agentcli.NewExitError(agentcli.ExitTimeout, agentcli.VerdictPending, "no tag on %s yet: %s", short(sha), w.untagged)
		}
		w.progress.Printf("no tag on %s yet; %s", short(sha), w.untagged)
		w.progress.Waiting(w.clock.Now(), fmt.Sprintf("a tag on the merge commit %s; %s", short(sha), w.untagged))
		if err := w.clock.Sleep(ctx, w.interval()); err != nil {
			return "", "", w.timeout(&Result{SHA: sha})
		}
	}
}

// firstTagAfter is the first tag on branch after sha, the oldest tagged
// commit of branch that contains sha, and that commit; empty when branch
// has no tagged commit since sha.
func (w *Waiter) firstTagAfter(ctx context.Context, sha, branch string) (tag, tagSHA string, err error) {
	if branch == "" {
		return "", "", nil
	}
	owner, repo := w.config.Owner, w.config.Repo
	commits, err := w.config.GitHub.CommitsAfter(ctx, owner, repo, sha, branch)
	if err != nil {
		return "", "", fmt.Errorf("comparing %s with %s: %w", short(sha), branch, err)
	}
	if len(commits) == 0 {
		return "", "", nil
	}
	tags, err := w.config.GitHub.CommitTags(ctx, owner, repo)
	if err != nil {
		return "", "", fmt.Errorf("listing tags: %w", err)
	}
	for _, commit := range commits {
		if names := tags[commit]; len(names) > 0 {
			tag, err := releaseTag(w.config.Owner+"/"+w.config.Repo, commit, names)
			return tag, commit, err
		}
	}
	return "", "", nil
}

// commitTag is the tag on sha, as [releaseTag] picks it from every tag
// there; "" while none is.
func (w *Waiter) commitTag(ctx context.Context, sha string) (string, error) {
	tags, err := w.config.GitHub.FindTagsForCommit(ctx, w.config.Owner, w.config.Repo, sha)
	if err != nil {
		return "", fmt.Errorf("listing tags: %w", err)
	}
	return releaseTag(w.config.Owner+"/"+w.config.Repo, sha, tags)
}

// autoReleaseRun is the newest run of an auto-release workflow (one of
// files) that the push of the merge commit started; nil before it exists.
func (w *Waiter) autoReleaseRun(ctx context.Context, sha string, files []string) (*githubclient.WorkflowRun, error) {
	runs, err := w.config.GitHub.ListWorkflowRunsForSHA(ctx, w.config.Owner, w.config.Repo, sha)
	if err != nil {
		return nil, fmt.Errorf("listing the Actions runs of %s: %w", short(sha), err)
	}
	for _, run := range runs {
		if run.Event == pushEvent && slices.Contains(files, path.Base(run.Path)) {
			return &run, nil
		}
	}
	return nil, nil
}

// readModels reads the tag's content at sha and settles the release and CI
// models from the team-file entry and the files.
func (w *Waiter) readModels(ctx context.Context, sha string, result *Result) (*TagContent, *reposetup.Fields, error) {
	content, err := ReadTagContent(ctx, w.config.GitHub, w.config.Owner, w.config.Repo, sha)
	if err != nil {
		return nil, nil, err
	}
	entry, found, err := w.config.Entries.FindEntry(ctx, w.config.Owner, w.config.Repo)
	if err != nil {
		return nil, nil, fmt.Errorf("reading the team-file entry of %s/%s: %w", w.config.Owner, w.config.Repo, err)
	}
	if !found {
		entry = nil
		w.progress.Printf("no team-file entry declares %s/%s: the models come from the tag's files", w.config.Owner, w.config.Repo)
	}
	if model := EntryReleaseModel(entry); w.config.PR != 0 && (model == "" || model == ReleaseModelNone) {
		if files, err := content.ReleaseModel(); err == nil && files == "" {
			result.CIModel = content.CIModel()
			if model == ReleaseModelNone {
				result.ReleaseModel = model
				return nil, nil, noReleaseErr("nothing tags the merge commit of %s/%s#%d: the team-file entry declares gen.ci.releaseWorkflow: none and %s at %s holds no release workflow", w.config.Owner, w.config.Repo, w.config.PR, workflowsDir, short(sha))
			}
			return nil, nil, noReleaseErr("nothing tags the merge commit of %s/%s#%d: no team-file entry declares a release model and %s at %s holds no release workflow", w.config.Owner, w.config.Repo, w.config.PR, workflowsDir, short(sha))
		}
	}
	models, err := ResolveModels(entry, *content, result.Tag)
	if err != nil {
		return nil, nil, err
	}
	for _, warning := range models.Warnings {
		w.warn(warning)
	}
	result.ReleaseModel, result.CIModel = models.Release, models.CI
	return content, entry, nil
}

// interval is the pause between polls: between the floor and the ceiling,
// following the rate limit GitHub reported last.
func (w *Waiter) interval() time.Duration {
	if w.config.Rate == nil {
		return IntervalFloor
	}
	rate := w.config.Rate()
	if !rate.Known {
		return IntervalFloor
	}
	if rate.Remaining <= 0 {
		return IntervalCeiling
	}
	untilReset := rate.Reset.Sub(w.clock.Now())
	if untilReset <= 0 {
		return IntervalFloor
	}
	d := untilReset / time.Duration(rate.Remaining)
	if d < IntervalFloor {
		return IntervalFloor
	}
	if d > IntervalCeiling {
		return IntervalCeiling
	}
	return d
}

func (w *Waiter) timeout(result *Result) error {
	var missing []string
	for _, a := range result.Artifacts {
		if a.State != StateAvailable {
			message := a.Kind + " " + a.Reference
			if a.LastProbeError != "" {
				message += " (missing; last probe error: " + a.LastProbeError + ")"
			}
			missing = append(missing, message)
		}
	}
	// What the tag pipeline was still doing, so the reason says where the
	// build stood: a workflow running, or one whose jobs never appeared.
	unfinished := ""
	if p := result.Pipeline; p != nil && len(p.Unfinished) > 0 {
		unfinished = "; " + stillRunning(p)
	}
	if w.unanswered != "" {
		unfinished += "; the release is unknown, not failed: the last read of the tag's CI went unanswered: " + w.unanswered
	}
	switch {
	case result.Tag == "" && w.untagged != "":
		return timeoutErr("no tag on the merge commit %s of %s/%s#%d within %s; %s", short(result.SHA), w.config.Owner, w.config.Repo, w.config.PR, w.config.Timeout, w.untagged)
	case result.Tag == "":
		return timeoutErr("no tag within %s", w.config.Timeout)
	case len(missing) > 0:
		return timeoutErr("not available within %s: %s%s", w.config.Timeout, strings.Join(missing, ", "), unfinished)
	case len(w.pendingStatuses) > 0:
		return timeoutErr("%s is available and its tag pipeline green, and the commit statuses of %s did not finish within %s: %s pending; devctl release promote refuses the commit until they succeed", result.Tag, short(result.SHA), w.config.Timeout, strings.Join(w.pendingStatuses, ", "))
	case len(w.catalogWaiting) > 0:
		bound := fmt.Sprintf("within %s", w.config.Timeout)
		if w.catalogExtended {
			bound += fmt.Sprintf(" plus the %s Pages publication extension", CatalogPublishGrace)
		}
		return timeoutErr("catalog publication for %s did not finish %s: %s%s", result.Tag, bound, strings.Join(w.catalogWaiting, "; "), unfinished)
	case w.releasePending != "":
		return timeoutErr("%s was not released within %s: %s%s", result.Tag, w.config.Timeout, w.releasePending, unfinished)
	case result.Pipeline == nil && result.CIModel != CIModelNone && w.unanswered == "":
		return timeoutErr("no CircleCI pipeline for %s within %s: the tag's webhook may not have reached CircleCI", result.Tag, w.config.Timeout)
	case len(result.Artifacts) > 0 && w.unanswered != "":
		return timeoutErr("every artifact of %s is available, and the tag's CI did not answer within %s; the release is unknown, not failed: the last read of the tag's CI went unanswered: %s", result.Tag, w.config.Timeout, w.unanswered)
	case len(result.Artifacts) > 0 && unfinished != "":
		return timeoutErr("every artifact of %s is available, the tag pipeline did not finish within %s%s", result.Tag, w.config.Timeout, unfinished)
	}
	return timeoutErr("%s was not released within %s%s", result.Tag, w.config.Timeout, unfinished)
}

// unanswered says whether err is a read of the tag's CI that went
// unanswered: one that failed every try in transit or with a 5xx, one that
// got no answer within [CircleCIReadBound], or one the deadline cut short.
func unanswered(ctx context.Context, err error) bool {
	if err == nil || isOutcome(err) {
		return false
	}
	var exhausted *agentcli.RetriesExhaustedError
	var timedOut *ReadTimeoutError
	return errors.As(err, &exhausted) || errors.As(err, &timedOut) || ctx.Err() != nil
}

// stillRunning names what keeps the tag pipeline from being green, for the
// progress line of a wait that outlasts its artifacts and the timeout's
// reason.
func stillRunning(p *Pipeline) string {
	switch {
	case p == nil:
		return "no CircleCI pipeline for the tag yet"
	case p.Number == 0 && len(p.Unfinished) > 0:
		return "the tag's CI unfinished: " + strings.Join(p.Unfinished, ", ")
	case len(p.Unfinished) == 0:
		return fmt.Sprintf("pipeline %d has no successful workflow", p.Number)
	}
	return fmt.Sprintf("pipeline %d unfinished: %s", p.Number, strings.Join(p.Unfinished, ", "))
}

func short(sha string) string {
	if len(sha) > 8 {
		return sha[:8]
	}
	return sha
}

// warn puts a warning in the progress stream and the document.
func (w *Waiter) warn(message string) {
	w.progress.Printf("%s", message)
	if w.config.Warn != nil {
		w.config.Warn(message)
	}
}
