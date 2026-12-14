package releasewait

import (
	"errors"
	"fmt"

	"github.com/giantswarm/devctl/v8/pkg/agentcli"
	"github.com/giantswarm/devctl/v8/pkg/prwait"
)

// The release models: how a repository turns a merge into a tag.
const (
	// ReleaseModelAutoRelease tags the merge commit of every push to main
	// that warrants a bump, from conventional commits.
	ReleaseModelAutoRelease = "auto-release"
	// ReleaseModelLegacy tags from a release branch and a release pull
	// request; the tag is not on the merge commit of a feature pull request.
	ReleaseModelLegacy = "legacy"
	// ReleaseModelNone is an entry that declares no release workflow: the
	// repository is never released.
	ReleaseModelNone = "none"
)

// The CI models: where the names of the artifacts come from.
const (
	// CIModelGenerated: devctl renders .circleci/config.yml and workflows.yml
	// from the team-file entry; the entry names the artifacts.
	CIModelGenerated = "generated"
	// CIModelHandWritten: the repository maintains its CircleCI
	// configuration; its push jobs name the artifacts.
	CIModelHandWritten = "hand-written"
	// CIModelNone: no CircleCI and no check runs on the tag's commit; the tag
	// is judged by its Actions runs.
	CIModelNone = "none"
	// CIModelActions: no CircleCI, and the tag's commit carries check runs
	// (GitHub Actions jobs): they are the tag's pipeline.
	CIModelActions = "actions"
)

// The artifact kinds.
const (
	KindImage        = "image"
	KindChart        = "chart"
	KindReleaseAsset = "release-asset"
)

// The artifact states.
const (
	StateAvailable    = "available"
	StateMissing      = "missing"
	StateInaccessible = "inaccessible"
)

// Artifact is one thing the release ships and where it stands.
type Artifact struct {
	// Kind is image, chart or release-asset.
	Kind string `json:"kind"`
	// Reference is the pullable reference (registry/name:tag) or, for a
	// release asset, its download URL.
	Reference string `json:"reference"`
	// Digest is set once the artifact is available.
	Digest string `json:"digest"`
	// State is available, missing, or inaccessible when a private registry denies an anonymous read.
	State string `json:"state"`
	// LastProbeError is the latest failed probe, cleared once the registry
	// answers whether the artifact exists.
	LastProbeError string `json:"lastProbeError,omitempty"`

	// private selects the private registry and its keychain.
	private bool
	// chart, catalog and catalogTest, for a chart: what the catalog index
	// lists it as, in the production catalog and in the test catalog.
	chart, catalog, catalogTest string
}

// Private says whether the artifact lives in the private registry.
func (a Artifact) Private() bool { return a.private }

// Pipeline is the tag pipeline as the document reports it: on CircleCI, or
// for ciModel actions the check runs of the tag's commit, one workflow entry
// each (no id, number or url of a pipeline).
type Pipeline struct {
	ID     string `json:"id"`
	Number int64  `json:"number"`
	URL    string `json:"url"`
	// Workflows are the newest run of every workflow name.
	Workflows []PipelineWorkflow `json:"workflows"`
	// FailedJobs are workflow/job of every failed job when the tag's CI
	// failed; empty otherwise.
	FailedJobs []string `json:"failedJobs"`
	// Unfinished names the workflows (newest run per name) that have not
	// finished, as "name (status)"; one whose jobs the artifact derivation
	// needs and CircleCI does not list yet carries ", jobs not visible
	// yet". Empty once every workflow has finished: what a timeout was
	// still waiting for.
	Unfinished []string `json:"unfinished"`
	// AssetUploadJobs names the workflow/job entries that upload release
	// assets, once the tag pipeline's jobs are visible.
	AssetUploadJobs []string `json:"assetUploadJobs,omitempty"`
}

// PipelineWorkflow is one workflow of the tag pipeline.
type PipelineWorkflow struct {
	Name   string `json:"name"`
	Status string `json:"status"`
	// Conclusion is the conclusion of a check run, once it finished; absent
	// for a CircleCI workflow.
	Conclusion string `json:"conclusion,omitempty"`
}

// ActionsRun is one GitHub Actions run the tag triggered, for a repository
// without CircleCI.
type ActionsRun struct {
	Name       string `json:"name"`
	RunID      int64  `json:"runId"`
	Status     string `json:"status"`
	Conclusion string `json:"conclusion"`
	URL        string `json:"url"`
}

// Status is one context's newest commit status of the tag's commit.
type Status struct {
	Context string `json:"context"`
	// State is pending, success, failure or error.
	State string `json:"state"`
	URL   string `json:"url"`
}

// Result is the command's document below the envelope.
type Result struct {
	Repository string `json:"repository"`
	Tag        string `json:"tag"`
	SHA        string `json:"sha"`
	// Candidate is, for a pull request followed to its promotion, the
	// release candidate auto-release tagged on its merge commit; Tag is the
	// promoted release, or the candidate itself while PromotePending.
	Candidate string `json:"candidate,omitempty"`
	// PromotePending says no promoted release contains the candidate yet.
	PromotePending bool   `json:"promotePending,omitempty"`
	ReleaseModel   string `json:"releaseModel"`
	CIModel        string `json:"ciModel"`
	// Artifacts are the expected images and charts, or the release assets
	// of a repository that ships neither.
	Artifacts []Artifact `json:"artifacts"`
	// ReleaseAssetCount is the asset count of the published GitHub release
	// in a release-assets wait; absent until that release has been read.
	ReleaseAssetCount *int `json:"releaseAssetCount,omitempty"`
	// Pipeline is the tag pipeline, or the check runs of an Actions-only
	// repository's tag; null for a repository without CircleCI and check runs.
	Pipeline *Pipeline `json:"pipeline"`
	// Actions are the runs the tag triggered; empty with CircleCI.
	Actions []ActionsRun `json:"actions"`
	// Statuses are the newest commit status of every context of the tag's
	// commit, read once the artifacts are available and the tag's CI is
	// green: what devctl release promote gates a candidate on. Empty before.
	Statuses []Status `json:"statuses"`
	// FailedJobs are, with Config.FailedLogLines, the failed jobs of a
	// failed tag pipeline or of the tag's failed Actions runs with the tails
	// of their logs; absent otherwise.
	FailedJobs []prwait.FailedJob `json:"failedJobs,omitempty"`
	// ConflictingTags are, when the commit carries the release tags of more
	// than one version, every release tag on it, newest first; absent
	// otherwise.
	ConflictingTags []string `json:"conflictingTags,omitempty"`
}

// NewResult is the result before anything is known: the repository, empty
// arrays, no pipeline.
func NewResult(repository string) Result {
	return Result{Repository: repository, Artifacts: []Artifact{}, Actions: []ActionsRun{}, Statuses: []Status{}}
}

// Document is the command's JSON: the envelope and the result.
type Document struct {
	agentcli.Envelope
	// Identity names the GitHub identity used for the observation.
	Identity string `json:"identity,omitempty"`
	Result
}

func allAvailable(artifacts []Artifact) bool {
	for _, a := range artifacts {
		if a.State != StateAvailable {
			return false
		}
	}
	return len(artifacts) > 0
}

// The outcomes of the exit-code table this command produces.
func ciFailedErr(format string, args ...any) error {
	return agentcli.NewExitError(agentcli.ExitRed, agentcli.VerdictCIFailed, format, args...)
}

func statusFailedErr(format string, args ...any) error {
	return agentcli.NewExitError(agentcli.ExitStatusFailed, agentcli.VerdictStatusFailed, format, args...)
}

func timeoutErr(format string, args ...any) error {
	return agentcli.NewExitError(agentcli.ExitTimeout, agentcli.VerdictTimeout, format, args...)
}

func notApplicableErr(format string, args ...any) error {
	return agentcli.NewExitError(agentcli.ExitNotApplicable, agentcli.VerdictNotApplicable, format, args...)
}

// NoReleaseError says that no release follows a pull request's merge: the
// repository does not tag merge commits (the legacy release workflow, or no
// release workflow at all, or its auto-release push filters exclude the base),
// or its auto-release run finished without a tag
// because the commits since the last release warrant none and no later tag
// on the pull request's base branch carries the merge. Exit 3 with the
// no_release verdict; devctl pr merge reports the merge as done with no
// release to wait for.
type NoReleaseError struct {
	Reason string
}

func (e *NoReleaseError) Error() string { return e.Reason }

// ExitCode implements [agentcli.ExitCoder].
func (e *NoReleaseError) ExitCode() int { return agentcli.ExitNotApplicable }

// ExitVerdict implements [agentcli.ExitCoder].
func (e *NoReleaseError) ExitVerdict() agentcli.Verdict { return agentcli.VerdictNoRelease }

// IsNoRelease asserts [*NoReleaseError] anywhere in err's chain.
func IsNoRelease(err error) bool {
	var noRelease *NoReleaseError
	return errors.As(err, &noRelease)
}

// AmbiguousReleaseError says that the commit a pull request resolves to
// carries the release tags of more than one version: the wait does not
// choose, the caller names the version. Exit 11 with the ambiguous_release
// verdict; Tags are every release tag on the commit, newest first.
type AmbiguousReleaseError struct {
	Reason string
	Tags   []string
}

func (e *AmbiguousReleaseError) Error() string { return e.Reason }

// ExitCode implements [agentcli.ExitCoder].
func (e *AmbiguousReleaseError) ExitCode() int { return agentcli.ExitAmbiguousRelease }

// ExitVerdict implements [agentcli.ExitCoder].
func (e *AmbiguousReleaseError) ExitVerdict() agentcli.Verdict {
	return agentcli.VerdictAmbiguousRelease
}

func noReleaseErr(format string, args ...any) error {
	return &NoReleaseError{Reason: fmt.Sprintf(format, args...)}
}

func usageErr(format string, args ...any) error {
	return agentcli.NewExitError(agentcli.ExitUsage, agentcli.VerdictUsage, format, args...)
}

// isOutcome says whether err already carries its exit code.
func isOutcome(err error) bool {
	var coder agentcli.ExitCoder
	return errors.As(err, &coder)
}

// RegistryAnswerError is a registry answer that is neither a digest nor
// "manifest unknown": the probe's failure, which ends the wait at once.
type RegistryAnswerError struct {
	Reference string
	Status    int
	Code      string
	Hint      string
	// anonymousDenied marks a private registry refusing a read without credentials.
	anonymousDenied bool
}

func (e *RegistryAnswerError) Error() string {
	msg := fmt.Sprintf("the registry answered HTTP %d %s", e.Status, e.Code)
	if e.Hint != "" {
		msg += ": " + e.Hint
	}
	return msg
}
