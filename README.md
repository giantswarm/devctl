[![CircleCI](https://dl.circleci.com/status-badge/img/gh/giantswarm/devctl/tree/main.svg?style=svg)](https://dl.circleci.com/status-badge/redirect/gh/giantswarm/devctl/tree/main)

# devctl

`devctl` is a command-line tool designed to streamline development workflows at Giant Swarm. It provides various commands to help manage repositories and generate files.

## Installation

> **Important**: We recommend downloading the latest release from our [releases page](https://github.com/giantswarm/devctl/releases) rather than using `go install`. This ensures you get a properly built binary with:
> - Correct version information
> - Git commit information for traceability
> - Build timestamps
> - All necessary build flags
> - Generated code and mocks for testing
>
> While `go install` will work, it won't include this important metadata and may miss generated code that helps with debugging and version tracking.

```bash
# Not recommended
go install github.com/giantswarm/devctl/v7@latest
```

**Recommended**: Download the latest release from

https://github.com/giantswarm/devctl/releases

### Verifying a release

Every release binary is signed in CircleCI with [cosign](https://github.com/sigstore/cosign) (keyless) and published next to its Sigstore bundle, `<asset>.bundle`. There is no checksums file: the bundle is what a download verifies against. With cosign v2.4 or later:

```bash
VERSION=v8.128.1        # the release to verify
ASSET=devctl-linux-amd64 # devctl-{linux,darwin}-{amd64,arm64}, devctl-windows-{amd64,arm64}.exe

curl -fsSLO "https://github.com/giantswarm/devctl/releases/download/${VERSION}/${ASSET}"
curl -fsSLO "https://github.com/giantswarm/devctl/releases/download/${VERSION}/${ASSET}.bundle"

cosign verify-blob "${ASSET}" \
  --bundle "${ASSET}.bundle" \
  --certificate-identity "https://circleci.com/api/v2/projects/8a2733c3-f425-4856-91cd-ca36104ab8eb/pipeline-definitions/e50b2edc-4a9e-5142-9c1b-c5dcda3e15d6" \
  --certificate-oidc-issuer "https://oidc.circleci.com"
```

`Verified OK` means the binary was signed by the release pipeline of the giantswarm/devctl CircleCI project:

- **OIDC issuer**: `https://oidc.circleci.com`, CircleCI's OpenID Connect issuer.
- **Certificate identity**: the CircleCI project and pipeline definition of giantswarm/devctl, `https://circleci.com/api/v2/projects/8a2733c3-f425-4856-91cd-ca36104ab8eb/pipeline-definitions/e50b2edc-4a9e-5142-9c1b-c5dcda3e15d6`. The certificate also records the source repository (`github.com/giantswarm/devctl`) and the release tag (`refs/tags/<version>`).

`devctl version update` does this verification itself: it downloads the bundle published next to this platform's binary and installs the new binary only when the bundle verifies for a CircleCI build of `github.com/giantswarm/devctl` (CircleCI issuer, a CircleCI pipeline-definition identity, and the certificate's source repository pinned to giantswarm/devctl). A release without a bundle, or a binary that does not match its signature, is refused and the installed binary stays as it is.

### Version checks

Commands protected by the version gate require the latest release. Update with
`devctl version update`, or allow one specific installed version with
`DEVCTL_UNSAFE_FORCE_VERSION=<running-version>`.

To disable the version gate independently of the installed version, set
`DEVCTL_UNSAFE_SKIP_VERSION_CHECK=true` in the command environment. Only the exact
value `true` disables it; unset, empty, false and other values keep checks enabled.
This skips updater setup, release lookups, cache access and authentication for the
version check, including with `--no-cache` and development builds. It does not
change explicit `devctl version` commands or other command guards. Orchestrators
such as beekeeper can set it while their guards are off and remove it when guards
are enabled again. This intentionally permits outdated binaries to run; prefer
the version-specific override for a one-time exception.

## Features

### Authentication for the agent-facing commands (`devctl auth`)

`devctl auth login` logs in to GitHub (the device flow of the devctl GitHub App, refreshed without a human) and CircleCI (OAuth 2.0 with PKCE and dynamic client registration, a 90-day token) and keeps both tokens in the OS keychain; `devctl auth login --muster-only` signs in to muster the same way, for the `repo` commands that call giantswarm-repo-manager through it, and completes the sign-in to the manager; `devctl auth status` shows the identities and validates the CircleCI token, never printing a token; `devctl auth exec -- gh …` (or a `gh` link to devctl first on an agent's `PATH`) runs gh with the App's short-lived token, never your long-lived gh login. Commands that need a token exit 8 naming `devctl auth login` when none is usable. See [docs/auth.md](docs/auth.md).

`devctl nancy` scans a local Go repository with CircleCI's dependency selection and Nancy scan options,
including both repository ignore files. Its OSS Index username and token come from the OS keychain's
`devctl/ossindex` record and reach only Nancy's environment. See [docs/nancy.md](docs/nancy.md) for setup.

```bash
devctl auth login
devctl auth login --muster-only
devctl auth status
```

`pr wait`, `pr merge` and `release wait` recover from a CircleCI 401 by pausing two seconds,
re-reading the keychain once and retrying the read. A persistent CircleCI error is exit 13
(`remote_error`); missing credentials remain exit 8, except that `pr wait` and `pr merge` without
`--failed-log` judge CircleCI from the commit statuses its jobs post to GitHub when no CircleCI token
is usable, and say so in a warning.

### Waiting for a pull request's CI (`devctl pr wait`)

`devctl pr wait <owner/repo> <number>` blocks until the pull request's head is green as the merge box sees it (the latest run per check, every CircleCI workflow of the head revision, no GitHub Actions run still open or awaiting approval, every required context reported), red, or in a state no CI can turn green (closed, conflicting, behind a strict base), then prints one JSON document and exits 0, 1, 2 (timeout), 3, 4 (a required context never reported), 7, 8 or 13 (`remote_error`). Drafts wait for their checks too, with their latest state in `draft`; `pr merge` still refuses them with exit 3. See [docs/pr-wait.md](docs/pr-wait.md).

```bash
devctl pr wait giantswarm/devctl 2277 --timeout 45m --progress
```

### Rerunning failed CircleCI workflows (`devctl pr rerun`, `devctl release rerun`)

`devctl pr rerun <owner/repo> <number>` reruns every failed CircleCI workflow of the pull request head's pipeline from failed, `devctl release rerun <owner/repo> <tag>` those of a tag's pipeline: the fix for a job that failed on a transient cause, without an empty commit or a new tag. A workflow still running is not rerun (exit 5), a pipeline without a failed job is exit 3. The rerun is started, not waited for (`pr wait`, `release wait` wait for it), and takes the `devctl auth login` CircleCI login granted Write access. See [docs/pr-rerun.md](docs/pr-rerun.md).

For a head pipeline stalled without a workflow, `pr rerun` redelivers its push once and checks for a newer pipeline for at most one minute. If none appears, it exits 5 with `redelivery deduplicated; push a new head`: push an empty commit to the PR branch or merge its base, then `pr wait` follows the new head. GitHub accepting a redelivery alone does not confirm recovery.

```nohighlight
devctl pr rerun giantswarm/devctl 2277
devctl release rerun giantswarm/devctl v8.123.0
```

### CircleCI pipelines (`devctl ci jobs`, `devctl ci job`, `devctl ci rerun`, `devctl ci cancel`)

`devctl ci jobs <owner/repo> <pipeline number|id>` reads a pipeline at the job level: every workflow run with its jobs, their start and stop times, and for a running job the step it is in and how long ago that step last wrote output, which tells a slow job from a stuck one while the workflow reads `running`. `devctl ci job <owner/repo> <job number>` reads one job: its steps with their status and the end of its failed steps' output, why it failed, without the CircleCI UI. Add `--step-output` for the first and last lines of every step, including successful ones, to read a soft-passed nancy outage. `devctl ci rerun <owner/repo> <workflow id> [--from-failed] [--cancel]` reruns one workflow, once an hour: a second rerun of the workflow's name in the same pipeline within an hour is refused (exit 5), as is a workflow still running unless `--cancel` cancels it first, the recovery of a stuck one. All take the `devctl auth login` CircleCI login (Write access for the rerun) and read nothing on GitHub. `devctl ci cancel <owner/repo> <workflow id>` cancels a workflow, or all active workflows of a pipeline with `--pipeline`. `devctl ci cancel <owner/repo> --stale --dry-run` previews queued workflows made obsolete by changed branch heads or closed PRs; omit `--dry-run` to request cancellation. Stale cleanup also reads GitHub and protects tags, the default branch, started jobs and approval workflows. See [docs/ci.md](docs/ci.md).

```nohighlight
devctl ci jobs giantswarm/devctl 3885
devctl ci job giantswarm/devctl 7781 --step-output
devctl ci rerun giantswarm/devctl f1290c29-9a4b-4e0e-8c6a-0b7d3e5f2a11 --from-failed
```

### Waiting for a release (`devctl release wait`)

`devctl release wait <owner/repo> (<vX.Y.Z> | --pr <n>)`, the wait `pr merge` runs after its merge, blocks until every image and chart of the tag is pullable and the tag pipeline is green (a repository's own tag jobs included), and prints one JSON document with the digests. The artifact names come from the sources that define them (the team-file entry for generated CI, the tag pipeline's push jobs for hand-written CI), never from the repository name; the public registry is probed anonymously, the private one with the docker keychain; a failed tag pipeline ends the wait as exit 1 with the failed jobs, a timeout as exit 2 naming what is missing, and a settled tag pipeline without workflows whose configuration admits the tag as exit 14 (`tag_pipeline_empty`) advising re-triggering it. See [docs/release-wait.md](docs/release-wait.md) for the model, the JSON and the exit codes.

Repository-owned publishing jobs in a generated pipeline's `custom.yml` warn about unchecked images;
`--image` explicitly adds image repositories to probe at the git tag, for generated CI too.

```bash
devctl release wait giantswarm/devctl v8.9.0
devctl release wait giantswarm/devctl --pr 2289 --progress
```

When the CLI observes a failed, verified CircleCI tag pipeline, it marks the GitHub release's notes
**Not published** with a pipeline link. A later successful wait removes the notice. The release
wait after `pr merge` does the same. `devctl release failed <owner/repo>` lists these recorded
failures in one JSON document; see [docs/release-wait.md](docs/release-wait.md) for permissions and bounds.

### Promoting release candidates (`devctl release promote`)

`devctl release promote (<owner/repo>... | --team <team>) [--dry-run]` promotes the latest release candidate of auto-release repositories to a stable release (`--version vX.Y.Z-rc.N` with one repository promotes that candidate instead: a published pre-release newer than the latest stable release and reachable from the default branch, else `failed`, on a workflow that takes its `version` input, else `outdated_workflow`; the stable tag lands on that candidate's commit, and the candidates cut after it are named in `later` as not in the release): for each repository (named, or every entry of `repositories/<team>.yaml` in giantswarm/github whose release model is auto-release) it requires the auto-release workflow of devctl v8.102.0 or later on the default branch, picks the highest `vX.Y.Z-rc.N` GitHub release newer than the latest stable release, both reachable from the default branch (`failed` when that candidate is a full release, not a pre-release, as the workflow refuses it), checks that the combined commit status of the candidate's commit is success (or that no status reported), and dispatches `zz_generated.auto_release.yaml` on the default branch with `release-type: stable`; the workflow does the promotion, the repository's stable gate (`.github/release-gate.custom.sh`) among its checks. It then follows each dispatched run until it concludes, at most `--follow-timeout` (20m; `--no-follow` returns right after the dispatch): a run that concludes other than success cut no release and is `refused`, its message naming the run's URL and the errors its failed jobs annotated (the gate's "Stable gate refused"), `failedJobs[]` the end of each failed job's log, where the gate's own output is; a run still going at the timeout stays `dispatched` with a warning. The release built from the tag is `devctl release wait <owner/repo> vX.Y.Z`'s. One JSON document with a `repositories[]` entry per repository (`repository`, `stable`, `candidate`, `newestBuilt`, `later`, `statusState`, `state`, `message`, `run`, `failedJobs`; `newestBuilt`, for `not_built`, is the highest other candidate that is built, to promote with `--version` instead of waiting), exit 0 when each was dispatched and its run passed or still runs (`would_dispatch` with `--dry-run`) or has nothing to promote, 1 when any is `not_built`, `not_auto_release`, `outdated_workflow`, `refused` or `failed`, 7 usage, 8 not signed in. Dispatching needs Actions write, which the devctl GitHub App carries: the `devctl auth login` identity dispatches wherever you may run the workflow yourself, and `identity` in the document names the token's source and, for the login, its account. A 403 on a dispatch says the token needs Actions write on that repository.

```bash
devctl release promote --team team-bumblebee --dry-run
devctl release promote giantswarm/devctl giantswarm/klaus --progress
devctl release promote giantswarm/devctl --version v1.2.3-rc.14
devctl release promote giantswarm/substrate --ref release-1.9 --dry-run
```

For one repository, `--ref <branch>` selects the default branch or a maintenance branch `release-X.Y`
whose auto-release workflow enables pushes on that branch and manual dispatch. The workflow is read,
candidate reachability checked, and stable promotion dispatched on that branch. Maintenance refs use
the highest reachable stable of their X.Y series as the baseline; `--version` can name an older candidate
on the same branch. An unsupported ref is exit 7 before candidate checks or dispatch. Calls without
`--ref` retain their behavior, including the older `--branch` option; the two options cannot be combined.

### Waiting for a rollout (`devctl rollout wait`)

`devctl rollout wait <installation> <owner/repo> (<vX.Y.Z> | --pr <n>)` runs the release wait, then blocks until every Flux HelmRelease and App CR on the installation's management cluster that deploys one of the release's charts runs the version, is ready and has its Deployments, StatefulSets and DaemonSets rolled out. It reads the cluster through the kube context `tsh kube login` writes, as you; `--reconcile` asks Flux to look now. A deployment pinned elsewhere is reported and warned about; a failed install or upgrade of the version is exit 1, a timeout exit 2 naming what is missing. See [docs/rollout-wait.md](docs/rollout-wait.md).

For a component rolled by a version range while its meta chart stays unchanged, use
`devctl rollout wait <installation> --chart <name> --version <vX.Y.Z>`. It waits directly for the
component chart on the installation, without repository release checks or a GitHub login, and reports
the chart and running version.

A repository may also be retained in the document:
`devctl rollout wait <installation> <owner/repo> --chart <name> <version>` skips release checks
for that single bare chart name. OCI chart paths continue to check repository releases.

```nohighlight
devctl rollout wait myinstallation giantswarm/app-operator v7.5.4 --progress
```

### Checking a laptop for post-quantum readiness (`devctl workstation check`)

`devctl workstation check` checks whether the CLIs, OpenSSH, TLS libraries, the Teleport and VPN clients and the kubeconfig's credential plugins on this machine offer hybrid post-quantum key exchange, and whether its environment holds credentials, and prints the command that fixes each finding on this OS. It is read-only and sends no results anywhere; `--output json` prints a versioned document. See [docs/workstation.md](docs/workstation.md).

```nohighlight
devctl workstation check
```

### Merging a pull request (`devctl pr merge`)

SIGINT or SIGTERM during `pr merge`, `pr wait`, `release wait` or `rollout wait` still produces the JSON document,
with an interrupted reason and the last observed state. The wait exits 2; after an acknowledged merge,
`pr merge` exits 9 with `merged: true`, the merge commit and the `devctl release wait` confirmation command.

Without an explicit method, an unreadable `gen.flavours` or a GitHub fork whose team-file entry does not declare
`fork` is refused before waiting or writing (exit 3). Repair the declaration or choose `--rebase` or `--squash`.

`devctl pr merge <owner/repo> <number>` is the one call an agent makes to land its own pull request: it runs the wait of `pr wait`, squash-merges the pull request (`--rebase` for a rebase merge, the default on a fork line, whose team-file entry lists the `fork` flavour, where `--squash` squashes; a merge commit where the repository allows only that) through the merge API with the judged head as the expected head, deletes the branch through the refs API, and then runs the wait of `release wait --pr` on the merge commit until the release is pullable (`--release-timeout`, 60 minutes by default; `--no-release-wait` ends at the merge). A base with a merge queue is enqueued and waited for instead of merged. A merge that no release follows (a repository that does not tag merge commits, an auto-release run that tagged nothing) is exit 0. Refused before any wait: a draft, closed or conflicting pull request and one behind its base, strict or not, whose checks ran against an older base (exit 3; `--update-branch` updates it and waits for the new head); a base that moved during the wait is compared again before the merge, with the same rule, another human's pull request and a repository whose team-file entry says `agentMerge: false` (exit 5). A reviewer's `COMMENTED` or `CHANGES_REQUESTED` review or comment newer than the head that the author has not answered refuses it too (exit 5), read before the wait and again right before the merge. No protection setting is read to be changed or written: the merge is made as you, through the bypass the repository's ruleset grants its owning team and its admins. One JSON document (`pr wait`'s fields plus `mergeCommitSha`, `mergedBy`, `method`, `branchDeleted`, `enqueued`, `unansweredReviews` and `release`), exit 0, 1, 2, 3, 4, 5, 7, 8 or 13, and after a merge 6 (the release failed), 9 (the release not confirmed) or 14 (`tag_pipeline_empty`: re-trigger the tag pipeline). `--detach` starts the same merge in a process of its own and returns within seconds with a handle; `devctl pr merge status <handle>` reads its outcome later, with the merge's exit code, and `--on-done <command>` runs a command when it ended. See [docs/pr-merge.md](docs/pr-merge.md).

Rebase merges refuse commits whose subjects start with `amend!`, `fixup!` or `squash!` (exit 3), listing their SHAs and subjects. Autosquash them before merging; `--accept-red` cannot override this history guard. Squash merges are unaffected.

```bash
devctl pr merge giantswarm/devctl 2278 --timeout 45m --progress
```

For a colleague's commits carried in your own pull request, `--carry-of <original number>` uses
rebase to preserve their authorship and names their original pull request in `carryOf` in the JSON
document. Every commit must be verifiably by that colleague; mixed authorship and merge queues are
refused, and the repository must allow rebase merging. See [carrying a colleague's commits](docs/pr-merge.md#carrying-a-colleagues-commits---carry-of).

### The agent-facing commands as MCP tools (`devctl serve`)

`devctl serve` serves the agent-facing commands as MCP tools over streamable HTTP at `/mcp`: `pr_wait`, `pr_merge`, `pr_merge_status` and `release_wait` (and `release_promote` with `--release-promote`), the read-only ones with the MCP read-only annotation. A tool answers the command's JSON document as structured content, exit code included; the call is an MCP error only for `auth_required`. A wait is one call kept alive by `notifications/progress` on the caller's `progressToken`, which a gateway such as muster takes to restart its timeout; a wait without one answers within `--no-progress-timeout` (20s) with the verdict it reached, `timeout` while still pending, for the caller to call again. The server reaches GitHub through its GitHub App only and has no version gate, keychain, on-disk state, SIGHUP handling or `DEVCTL_TIME_SCALE`. It serves two kinds of caller at once, each request by the credential it proves: a person (`--grant-app`), as whom it acts with their token of the App, and an organization's verified principal (`--lane`), for which it acts as the installation's workspace GitHub App through pro's lane, with `pr_get`, `commit_wait` and `main_status` besides `pr_wait`, and its writes off. See [docs/serve.md](docs/serve.md).

### Repository set-up (`devctl repo`)

Giant Swarm repositories are declared in the team files of [giantswarm/github](https://github.com/giantswarm/github); the reconciler keeps them as declared. `devctl repo create` opens the team-file pull request the reconciler creates the repository from; `--dry-run` previews it through giantswarm-repo-manager and `--dry-run --local` validates with devctl's own engine. The other verbs are giantswarm-repo-manager's tools called through muster as you (`devctl auth login --muster-only` first): `list`, `get`, `refresh`, `status`, `sweep`, `watch`, `adopt`, `update`, `transfer`, `set-lifecycle`, `approve`, `align`, each with `--dry-run` where it writes and `-o json` for the manager's answer. See [docs/repo.md](docs/repo.md).

`devctl repo owner giantswarm/devctl` reads the declared owning team directly from those team files
with the agent App login, without muster or the repository-teams endpoint that requires Administration
read. `--output json` includes the source declaration. See [the ownership lookup](docs/repo.md#devctl-repo-owner).

```bash
devctl repo create --team bumblebee --name my-service --component-type service --flavour app --language go --description "What it does"
devctl repo watch my-service --pull-request 4711
devctl repo list --scope unassigned --inactive-days 365
devctl repo set-lifecycle old-tool archived --reason "replaced by new-tool" --dry-run
```

### GitHub Apps (`devctl app`)

The organisation's GitHub Apps are declared in [giantswarm/github](https://github.com/giantswarm/github) (`apps/<name>/manifest.json` and `installation.json`). `devctl app create <name> --vault <vault>` creates a declared App through GitHub's manifest flow, on your laptop: you click Create and Install on GitHub's pages, and devctl writes the App's credentials into the 1Password item `<name>` in one write, through your signed-in 1Password CLI, printing none. `devctl app installation <name> --vault <vault>` makes an App's installation match `installation.json`. See [docs/app.md](docs/app.md).

### Reserving an MC for a branch (`devctl reservation`)

`devctl reservation` deploys the dev builds of your branch of an app to one management cluster for a limited time, then puts the normal release back. It only commits to the GitOps repo and lets Flux apply it, so it works the same from a laptop and from CI. See [docs/reservation.md](docs/reservation.md).

```bash
devctl reservation reserve --cluster graveler --app hello-world --branch fix/crash --pull-request giantswarm/hello-world#123 --user alice
devctl reservation list --cluster graveler
devctl reservation release --pull-request giantswarm/hello-world#123 --user alice
```

### Running Tests

```bash
make test
```

For generated Makefiles and custom lint steps, see [Generating Makefiles](docs/gen.md#generating-makefiles).

The suite includes the end-to-end scenarios under `e2e/`: the built binary against in-process mocks of GitHub,
CircleCI and the registry, one directory per known incident. See [e2e/README.md](e2e/README.md) for the format
and how to add one.

### Debug Mode

Pass `--log-level debug` to see detailed output and the stack trace of an error:

```bash
devctl --log-level debug repo status my-service
```

## License

devctl is licensed under the [Apache 2.0 License](LICENSE).
