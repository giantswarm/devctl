// Package agentcli is what devctl's agent-facing commands share: the JSON
// envelope every one of them prints as its only stdout output, the exit-code
// table, the clock that DEVCTL_TIME_SCALE speeds up for tests, the endpoint
// configuration read from the environment, the --progress writer and the
// retrying transport under the API clients.
//
// An agent-facing command blocks, prints one JSON document on stdout when it
// finishes and nothing else, and exits with a code from the table below.
// Progress, when asked for with --progress, goes to stderr.
package agentcli

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"time"
)

// SchemaVersion is the version of the envelope; a breaking change to any
// command's document bumps it.
const SchemaVersion = 1

// Verdict is the one-word outcome of a command.
type Verdict string

// The verdicts a command reports.
const (
	VerdictGreen              Verdict = "green"
	VerdictRed                Verdict = "red"
	VerdictTimeout            Verdict = "timeout"
	VerdictTransient          Verdict = "transient"
	VerdictNotApplicable      Verdict = "not_applicable"
	VerdictRequiredMissing    Verdict = "required_missing"
	VerdictApprovalRequired   Verdict = "approval_required"
	VerdictNoChecks           Verdict = "no_checks"
	VerdictRefused            Verdict = "refused"
	VerdictAvailable          Verdict = "available"
	VerdictCIFailed           Verdict = "ci_failed"
	VerdictNoRelease          Verdict = "no_release"
	VerdictReleaseFailed      Verdict = "release_failed"
	VerdictReleaseUnconfirmed Verdict = "release_unconfirmed"
	VerdictAuthRequired       Verdict = "auth_required"
	VerdictUsage              Verdict = "usage"
	VerdictRemoteError        Verdict = "remote_error"
	// VerdictAmbiguousRelease: the commit carries the release tags of more
	// than one version; the caller names the version.
	VerdictAmbiguousRelease Verdict = "ambiguous_release"
	// VerdictStatusFailed: the artifacts are available and the tag's CI is
	// green, and a commit status of the tag's commit failed.
	VerdictStatusFailed Verdict = "status_failed"
	// VerdictDetached: devctl pr merge --detach started the merge in a
	// process of its own; the handle reads its outcome.
	VerdictDetached Verdict = "detached"
	// VerdictRunning: a detached merge has no outcome yet.
	VerdictRunning Verdict = "running"
	// VerdictListed: a read-only view (devctl ci jobs) was read in full; the
	// document, not the verdict, says where the pipeline stands.
	VerdictListed Verdict = "listed"
	// VerdictTagPipelineEmpty: the tag pipeline settled without workflows
	// although its configuration admits the tag; re-trigger the pipeline.
	VerdictTagPipelineEmpty Verdict = "tag_pipeline_empty"
	// VerdictPending: a single poll (devctl serve's waits with timeout 0s)
	// found the subject undecided, or could not read it this time: no
	// verdict yet, poll again. Its exit code is ExitTimeout's.
	VerdictPending Verdict = "pending"
	// VerdictUnavailable: an App-mode read could not observe its source. Poll again for a verdict.
	VerdictUnavailable Verdict = "unavailable"
)

// The exit codes of every agent-facing command. 6, 9 and 14 say that devctl pr
// merge merged: they are never a reason to merge again.
const (
	// ExitOK: the wait ended green, the merge happened, the release is
	// available or none follows the merge.
	ExitOK = 0
	// ExitRed: a check is red or the tag's CI failed.
	ExitRed = 1
	// ExitTimeout: the deadline or a read's retry window passed; the
	// document names what was unfinished or the transient read failure.
	ExitTimeout = 2
	// ExitNotApplicable: draft, closed, conflicting, behind a strict base, a
	// version that does not resolve.
	ExitNotApplicable = 3
	// ExitRequiredMissing: a required context never reported, the head
	// waits only for Actions runs a member has to approve, or its
	// pull_request workflows never started.
	ExitRequiredMissing = 4
	// ExitRefused: the command declines (another author, an opt-out).
	ExitRefused = 5
	// ExitReleaseFailed: merged, and the release the merge triggered failed:
	// its auto-release run or its tag's CI.
	ExitReleaseFailed = 6
	// ExitUsage: wrong usage or a tooling failure.
	ExitUsage = 7
	// ExitAuthRequired: no usable token; the reason names `devctl auth login`.
	ExitAuthRequired = 8
	// ExitReleaseUnconfirmed: merged, and the release was not confirmed
	// pullable: the release timeout passed first, or the release wait could
	// not judge it.
	ExitReleaseUnconfirmed = 9
	// ExitRunning: devctl pr merge status found the detached merge still
	// running.
	ExitRunning = 10
	// ExitAmbiguousRelease: the commit a release wait resolves to carries
	// the release tags of more than one version; the reason names them, and
	// a wait given the version waits on it.
	ExitAmbiguousRelease = 11
	// ExitStatusFailed: a release wait found every artifact available and
	// the tag's CI green, and a commit status of the tag's commit (a branch
	// pipeline's, another CI's) failed: devctl release promote refuses the
	// commit. The reason names the failed statuses.
	ExitStatusFailed = 12
	// ExitRemoteError: a CircleCI request failed; retrying the command may
	// succeed. The command line itself was valid.
	ExitRemoteError = 13
	// ExitTagPipelineEmpty: the tag pipeline settled without workflows
	// although its configuration admits the tag. After pr merge, the merge
	// already happened: re-trigger the tag pipeline, never merge again.
	ExitTagPipelineEmpty = 14
	// ExitUnavailable: an App-mode read could not observe its source.
	ExitUnavailable = 15
)

// Envelope is the head of every command's JSON document. A command's document
// embeds it and adds its own fields.
type Envelope struct {
	Command       string    `json:"command"`
	SchemaVersion int       `json:"schemaVersion"`
	ExitCode      int       `json:"exitCode"`
	Verdict       Verdict   `json:"verdict"`
	Reason        string    `json:"reason"`
	Warnings      []string  `json:"warnings"`
	StartedAt     time.Time `json:"startedAt"`
	FinishedAt    time.Time `json:"finishedAt"`
}

// NewEnvelope starts the envelope of command at now.
func NewEnvelope(command string, now time.Time) Envelope {
	return Envelope{
		Command:       command,
		SchemaVersion: SchemaVersion,
		Warnings:      []string{},
		StartedAt:     now.UTC(),
	}
}

// Warn appends a warning; an empty message is ignored.
func (e *Envelope) Warn(message string) {
	if message == "" {
		return
	}
	e.Warnings = append(e.Warnings, message)
}

// Finish completes the envelope at now from the command's error: nil is exit
// 0 with the ok verdict, otherwise the code and verdict of [Outcome].
func (e *Envelope) Finish(now time.Time, ok Verdict, err error) {
	e.FinishedAt = now.UTC()
	if err == nil {
		e.ExitCode = ExitOK
		e.Verdict = ok
		e.Reason = ""
		return
	}
	e.ExitCode, e.Verdict = Outcome(err)
	e.Reason = err.Error()
}

// Err is the error a command returns to cobra after emitting its document:
// nil on exit 0, otherwise an [*ExitError] carrying the envelope's code. The
// process exit code follows it; nothing is printed for it, the document was.
func (e Envelope) Err() error {
	if e.ExitCode == ExitOK {
		return nil
	}
	return &ExitError{Code: e.ExitCode, Verdict: e.Verdict, Reason: e.Reason}
}

// annotation marks an agent-facing command on its cobra command.
const annotation = "devctl.giantswarm.io/agent-facing"

// AgentFacing is the annotation of an agent-facing command: the checks that
// precede other commands (the version gate) run inside it and end in its
// document, never as an error printed for a person.
func AgentFacing() map[string]string {
	return map[string]string{annotation: "true"}
}

// IsAgentFacing reports whether a command's annotations carry [AgentFacing].
func IsAgentFacing(annotations map[string]string) bool {
	return annotations[annotation] == "true"
}

// Document is a command's JSON document: a pointer to a struct that embeds
// [Envelope] and adds the command's own fields.
type Document interface {
	Finish(now time.Time, ok Verdict, err error)
	Err() error
}

// Report finishes doc from the command's error, the ok verdict when there is
// none, writes it on w and returns what the command returns to cobra: nil on
// exit 0, otherwise the [*ExitError] the process exit code follows.
func Report(w io.Writer, doc Document, ok Verdict, err error) error {
	doc.Finish(time.Now(), ok, err)
	if err := Emit(w, doc); err != nil {
		return err
	}
	return doc.Err()
}

// FlagError is the error of a flag cobra could not parse, as a command's
// reason: the parser's message and where the flags are listed. The command
// reports it with its document, exit 7, like any other wrong call.
func FlagError(command string, err error) error {
	return fmt.Errorf("%w; devctl %s --help lists the flags", err, command)
}

// Emit writes document as one indented JSON document followed by a newline.
func Emit(w io.Writer, document any) error {
	b, err := json.MarshalIndent(document, "", "  ")
	if err != nil {
		return fmt.Errorf("encoding the document: %w", err)
	}
	_, err = w.Write(append(b, '\n'))
	return err
}

// ExitCoder is an error that knows its place in the exit-code table.
type ExitCoder interface {
	error
	ExitCode() int
	ExitVerdict() Verdict
}

// ExitError is an outcome with its exit code: what a command returns after
// its document is written, and what any error of the table can be expressed
// as.
type ExitError struct {
	Code    int
	Verdict Verdict
	Reason  string
}

// NewExitError returns an ExitError with a formatted reason.
func NewExitError(code int, verdict Verdict, format string, args ...any) *ExitError {
	return &ExitError{Code: code, Verdict: verdict, Reason: fmt.Sprintf(format, args...)}
}

func (e *ExitError) Error() string { return e.Reason }

// ExitCode implements [ExitCoder].
func (e *ExitError) ExitCode() int { return e.Code }

// ExitVerdict implements [ExitCoder].
func (e *ExitError) ExitVerdict() Verdict { return e.Verdict }

// Deferred is an outcome that asks to be read again later, as pro's lane
// does when it is busy (429): a single poll answers it as pending.
type Deferred interface {
	Deferred() bool
}

// SinglePollOutcome keeps a decided outcome, and reports an exhausted read,
// a deferred read or a poll deadline as pending. Keep the cause available to
// the caller.
func SinglePollOutcome(ctx context.Context, err error) error {
	if err == nil {
		return nil
	}
	code, verdict := Outcome(err)
	var classified ExitCoder
	var deferred Deferred
	switch {
	case verdict == VerdictPending:
		return err
	case code == ExitTimeout:
		return &pendingError{err: err}
	case errors.As(err, &deferred) && deferred.Deferred():
		return &pendingError{err: err}
	case ctx.Err() != nil && !errors.As(err, &classified):
		return &pendingError{err: err}
	default:
		return err
	}
}

type pendingError struct{ err error }

func (e *pendingError) Error() string        { return e.err.Error() }
func (e *pendingError) Unwrap() error        { return e.err }
func (e *pendingError) ExitCode() int        { return ExitTimeout }
func (e *pendingError) ExitVerdict() Verdict { return VerdictPending }

// Exit maps err to the process exit code: 0 for nil, the code of an
// [ExitCoder] anywhere in the chain, [ExitTimeout] for an exhausted read,
// [ExitRemoteError] for a [RemoteError],
// [ExitUsage] for any other error.
func Exit(err error) int {
	if err == nil {
		return ExitOK
	}
	code, _ := Outcome(err)
	return code
}

// Outcome is err's place in the exit-code table: the code and verdict of an
// [ExitCoder] anywhere in the chain, or a transient outcome for an exhausted
// read not handled by its wait, [ExitRemoteError] for a [RemoteError]. Any
// other error is [ExitUsage]. err must not
// be nil.
func Outcome(err error) (int, Verdict) {
	var coder ExitCoder
	if errors.As(err, &coder) {
		return coder.ExitCode(), coder.ExitVerdict()
	}
	var exhausted *RetriesExhaustedError
	if errors.As(err, &exhausted) {
		return ExitTimeout, VerdictTransient
	}
	var remote *RemoteError
	if errors.As(err, &remote) {
		return ExitRemoteError, VerdictRemoteError
	}
	return ExitUsage, VerdictUsage
}
