package merge

import (
	"io"
	"os"

	"github.com/spf13/cobra"

	"github.com/giantswarm/devctl/v8/internal/versiongate"
	"github.com/giantswarm/devctl/v8/pkg/agentcli"
	"github.com/giantswarm/devctl/v8/pkg/authexec"
	"github.com/giantswarm/devctl/v8/pkg/authstore"
	"github.com/giantswarm/devctl/v8/pkg/mergejob"
)

const (
	name        = "merge <owner/repo> <number>"
	description = "Wait until the pull request's head is green, squash-merge it (rebase-merge on a fork line), delete the branch and wait until the release it triggers is pullable; one JSON document, an exit code."
	long        = `Wait until the outcome of a pull request's CI is known (the wait of devctl pr
wait), merge it and delete its branch, then wait until the release the merge
triggers is pullable (the wait of devctl release wait --pr), print one JSON
document on stdout and exit with a code that says what happened.

If its verified CircleCI tag pipeline fails, the CLI release wait marks the
GitHub release's notes "Not published" with a pipeline link. A later
successful wait removes the notice. Editing notes requires Contents: write;
an edit failure warns without replacing the release-failure outcome.
devctl release failed <owner/repo> lists recorded failures.

--circleci-from-statuses reads CircleCI jobs from the configuration and GitHub
commit statuses for both waits, without a CircleCI token, as in devctl serve.
Jobs that have not posted yet keep the wait pending. Without a usable CircleCI
token (none in the keychain, or an expired one) both waits do the same and
warn, instead of exit 8. --failed-log takes precedence and uses the CircleCI
API for its job logs, so it still needs the token.

Refused before any wait: a draft, a closed or merged pull request, one
conflicting with its base, or behind a strict base that requires branches
to be up to date (exit 3, naming the repository owner branch-protection
setting and --update-branch); a pull request opened by another human
(exit 5: bots, GitHub Apps such as giantswarm-release, which opens the
generated release pull requests, Giant Swarm's automation account
architectbot, and the caller's own pull requests are fine); a repository
whose team-file entry in giantswarm/github says agentMerge: false (exit 5,
naming the field). A repository no team file declares is not opted out.

--expected-head <full SHA> limits the merge to the commit already reviewed.
It refuses a different head, a changed base branch or a merge queue (exit 5).
--expected-base <full SHA> also checks the base commit before and after CI.
--before-merge <absolute path> runs a trusted local executable without a shell
just before the single merge attempt. It must exit 0 within 30 seconds.
Both require --expected-head, which excludes --update-branch, --accept-red
and workflow dispatch (including DEVCTL_MERGE_DISPATCH).

Green lands through the merge API as a squash (--rebase: a rebase merge) with
the judged head as the expected head, so a head that moved is not merged; the
squash commit's subject is the pull request's title with its number. A fork
line, a repository whose team-file entry lists the fork flavour in
gen.flavours (one commit per carried patch), lands with a rebase merge by
default; --squash squashes there. The repository's settings are read before
the wait: squash off and exactly one other method on lands the default squash
with that one (a merge commit, the same subject), with a warning; a method
they do not allow is otherwise exit 3 before the wait, naming the flag for the
other one, and an explicit --rebase or --squash is never replaced. A rebase
merge refuses commits whose subjects start with amend!, fixup! or squash!
(exit 3), listing their SHAs and subjects: autosquash them before merging.
This is checked before the wait and again on the judged head before the
merge; --accept-red does not override it. Squash merges are unaffected. The head
branch is deleted through the refs API; a head in a fork is left alone. A base
with a merge queue is enqueued instead, the pull request waited for until the
queue merged it, then the branch deleted. Nothing reads a protection setting
to change it and nothing writes one. The merge is made as you, with the user
token of devctl auth login: the review rule is passed through the bypass the
repository's ruleset grants your team or the repository's admins (the
alignment engine writes the owning team and the repository admins, beside
the devctl App, as bypass actors for pull requests; an App's bypass covers
its installation tokens, which devctl does not hold). In a repository
another team owns, unless you are one of its admins, your own green pull
request is declined until a reviewer with write access approves it: exit 3,
the reason naming the ruleset, its bypass actors and the owning team.

--carry-of <number>: the original pull request in the same repository whose
commits the caller carries in their own pull request. This requires rebase
merging, preserving each commit's original author and subject. Before the
wait and again before merging, every commit of the carrier is verified as
authored by the original pull request's author, using the GitHub account id
linked to its Git author. Mixed or unknown authorship and merge queues are
refused (exit 5); disabled rebase merging is exit 3. --squash is excluded.
The document's carryOf names the original pull request URL and its author.
The ordinary author, review and repository opt-out guards still apply.

--update-branch: a head behind its base is updated from the base before any
check is judged (GitHub's Update branch, which merges the base in; with a
rebase merge, Update with rebase, which rebases the head onto the base, so no
merge commit lands on the line), and the new head is what the wait
judges and the merge lands: behind a strict base by the mergeable state,
behind any other base by the comparison of base and head. With the flag, the head is compared
with the base again after the wait and updated and waited for again if the
base moved, at most three waits in all. Without the flag a green head behind
a non-strict base merges unchanged; a strict base still refuses it.
A merge GitHub declines as the pull request stands (a rule blocks
it, the base or the head moved) is exit 3 with GitHub's sentence.

The release: in a repository whose release model is auto-release, the tag
auto-release puts on the merge commit is waited for and then every image and
chart of it until each resolves to a digest in its registry, with the rules of
devctl release wait, within --release-timeout (the CI wait and a merge queue
have --timeout). No release follows a merge in a repository that does not tag
merge commits (the legacy release workflow, no release workflow at all) or
whose auto-release run finished without a tag because the commits warrant no
bump: that is exit 0, and the document says so. --no-release-wait ends the
command at the merge; devctl release wait remains the command for
a release on its own (a version, --catalog).

--accept-red <check> (repeatable): a failed check run, commit status or
CircleCI workflow of exactly that name does not refuse the merge, which
lands although that check is red; every other failed check is red, exit 1,
as without the flag. Judging that the check is red for a reason unrelated to
the pull request (red on the base's head too) is the caller's. Refused with
exit 3, naming the check: before any wait when the base requires the check
(branch protection or a ruleset) or it is a security scan (a name containing
nancy, gitleaks, govulncheck, trivy, kyverno or codeql); once the head is
green when no check, status or CircleCI workflow of the head carries the
name. The
document's acceptedRed[] lists each accepted failure {name, source,
conclusion, url}, and a warning names it.

--dispatch <owner>/<repo>/<workflow file>[@<ref>] (or DEVCTL_MERGE_DISPATCH,
for every merge on a machine; the flag wins): once the pull request is
merged, after its release wait whatever that ended with, the workflow of
that file in .github/workflows of the repository is dispatched on the ref
(the repository's default branch when none is given) through its
workflow_dispatch trigger, with the inputs repository (<owner/repo> of the
merge), pull_request (its number) and release (the tag the merge released,
empty when none follows or none was waited for); the workflow declares those
three inputs, GitHub refuses inputs a workflow does not declare. A dispatch
GitHub refuses is a warning and dispatch.reason in the document; the exit
code is the merge's. Nothing is dispatched when nothing merged. A site that
refreshes itself from merges and releases on a schedule learns of this one at
once.

Tokens come from the keychain (` + "`devctl auth login`" + `); the CircleCI token is
required only when CircleCI is consulted, as in devctl pr wait and devctl
release wait. The GitHub identity follows the owner: the devctl App login for giantswarm,
where the App is installed, your own gh login (gh auth token) for every other
owner; the document's identity says which ("app" or "gh").

The document (schemaVersion 1) is devctl pr wait's (command, exitCode,
verdict, reason, warnings, startedAt, finishedAt, repository, number, headSha,
baseRef, checks[], circleci{}, actions[], unfinished[], failedJobs[] on red
with --failed-log, whose tails also go to stderr, acceptedRed[] with
--accept-red) plus merged (whether a merge was acknowledged), mergeCommitSha
(the merge commit, empty when nothing merged), mergedBy (the login the merge
was made as, empty when nothing merged), method (squash|rebase|merge),
branchDeleted, enqueued, release: null with --no-release-wait or when
nothing merged, otherwise the release wait's verdict (available, no_release,
ci_failed, timeout, ...) and reason with its result (tag, sha, releaseModel,
ciModel, artifacts[{kind, reference, digest, state}], pipeline, actions),
and dispatch: null without --dispatch or when nothing merged, otherwise
{workflow, ref, inputs, dispatched, reason}. See docs/pr-merge.md.

--detach: the call is checked as above (arguments, flags, the version check,
the token), then the same merge runs in a process of its own, in a session of
its own, and the call returns within seconds: exit 0, verdict detached, with
the handle, the pid, the log and the status command. devctl pr merge status
<handle> reads the outcome: the merge's own document and exit code once it
ended, exit 10 while it runs. A second --detach of a pull request whose
detached merge runs is exit 3. --on-done <command> (with --detach) runs the
command in sh -c once the detached merge ended, with DEVCTL_MERGE_HANDLE,
DEVCTL_MERGE_EXIT_CODE, DEVCTL_MERGE_DOCUMENT, DEVCTL_MERGE_REPOSITORY and
DEVCTL_MERGE_NUMBER set. The blocking call stays the default.

The wait ignores SIGHUP and reads no stdin, so it outlives its terminal.

Exit codes 6, 9 and 14 mean the pull request was merged; never merge it again.

Exit codes:
  0  merged (or enqueued and merged by the queue), branch deleted, and the
     release is pullable or no release follows the merge
  1  red: a check, status, run or workflow failed, or the queue dropped it
  2  timeout or SIGINT/SIGTERM before the merge; unfinished names what
     was still open, reason identifies an interrupted wait
  3  not applicable: draft, closed, merged, conflicting, behind a strict base
     (without --update-branch), a rebase carries autosquash commits,
     GitHub declined the merge as it stands, or
     --accept-red names a required check, a security scan or no check of
     the head
  4  a required status context never reported, or Actions runs await a
     member's approval and nothing else is pending
  5  refused: another human's pull request, or agentMerge: false
  6  merged, and the release failed: the merge commit's auto-release run or
     the tag's pipeline failed (release.pipeline.failedJobs)
  7  usage or a tooling failure
  8  authentication required; reason names the devctl auth login (or gh auth
     login, for an owner outside giantswarm) to run
  9  merged, and the release was not confirmed: --release-timeout passed
     first, SIGINT/SIGTERM interrupted the wait, or the release wait could
     not judge it (release.verdict and the
     reason say which; devctl release wait <owner/repo> --pr <n> resumes it)
 13  remote_error: a CircleCI request failed before the merge
 14  tag_pipeline_empty: merged, and the tag pipeline settled without
     workflows although its configuration admits the tag; re-trigger the
     tag pipeline named in release.pipeline`
	example = `  devctl pr merge giantswarm/devctl 2278
  devctl pr merge giantswarm/devctl 2278 --timeout 45m --release-timeout 30m --progress
  devctl pr merge giantswarm/devctl 2278 --no-release-wait
  devctl pr merge giantswarm/kagent-upstream 12
  devctl pr merge giantswarm/kagent-upstream 12 --squash
  devctl pr merge giantswarm/devctl 2278 --update-branch
  devctl pr merge giantswarm/devctl 2278 --accept-red "e2e / aws"
  devctl pr merge giantswarm/devctl 2278 --dispatch giantswarm/team-magazine/refresh.yaml
  DEVCTL_MERGE_DISPATCH=giantswarm/team-magazine/refresh.yaml devctl pr merge giantswarm/devctl 2278`
)

type Config struct {
	Stderr io.Writer
	Stdout io.Writer
}

func New(config Config) (*cobra.Command, error) {
	if config.Stderr == nil {
		config.Stderr = os.Stderr
	}
	if config.Stdout == nil {
		config.Stdout = os.Stdout
	}

	f := &flag{}

	r := &runner{
		gate:            versiongate.Check,
		flag:            f,
		stderr:          config.Stderr,
		stdout:          config.Stdout,
		requireGitHub:   authstore.RequireGitHub,
		personGitHub:    authexec.PersonGitHub,
		requireCircleCI: authstore.RequireCircleCI,
		renewGitHub:     authstore.RenewGitHubToken,
		endpoints:       agentcli.EndpointsFromEnv,
		clock:           agentcli.SystemClock,
		jobRoot:         mergejob.Root,
		executable:      os.Executable,
		github:          newClients,
	}

	c := &cobra.Command{
		Use:     name,
		Short:   description,
		Long:    long,
		Example: example,
		// The arguments are checked by the runner: a usage error is exit 7
		// with a document, like every other outcome.
		Args:        cobra.ArbitraryArgs,
		RunE:        r.Run,
		Annotations: agentcli.AgentFacing(),
	}
	c.SetFlagErrorFunc(r.FlagError)

	f.Init(c)
	c.AddCommand(newStatus(config))

	return c, nil
}
