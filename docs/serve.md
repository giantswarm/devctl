# devctl serve

```
devctl serve [--address :8080] [--progress-interval 10s] [--no-progress-timeout 20s] [--release-promote]
             [--metrics-address :9090]
             [--lane http://127.0.0.1:8081/ --app-organization <organization>
              --app-caller-issuer <dex issuer> --app-caller-clients <client>[,<client>…]
              [--app-caller-audience devctl] [--app-owner <GitHub account>] [--app-installation <name>]]
             [--grant-app <app> [--github-app <name>] [--installations <file>]]
```

Serves the agent-facing commands as MCP tools over streamable HTTP, at `/mcp` (`/healthz` answers 200). A platform runs
it behind its MCP gateway (muster). The laptop keeps the CLI; the server speaks no stdio. It reaches GitHub through its
GitHub App only and serves two kinds of [caller](#callers) at once, each request by the credential it proves:
[an organization's principal](#the-organizations-principal) (`--lane`), for which it acts as the App's installation,
and [persons](#persons) (`--grant-app`), for whom it acts with their own token of the App.

## Callers

| Caller | Its credential | The server acts on GitHub as | Flags |
|---|---|---|---|
| An organization's principal | `Authorization: Bearer` its Dex token for devctl's audience (client credentials) | the App's installation, through pro's lane | `--lane`, `--app-…` |
| A person | their grant, their user access token of the GitHub App (`ghu_…`): `Authorization: Bearer` itself, [confirmed](#persons) as the App's on every call, or `X-Muster-Grant-<app>` next to their forwarded Dex token | the person, with their token | `--grant-app`, `--github-app`, `--installations` |

`--lane` serves the principal, `--grant-app` persons, and both together serve both from one process. On a server of
both, a request goes by what it carries:

1. A bearer that is one of GitHub's tokens, a user access token (`ghu_…`, the grant) or another (`ghp_`,
   `github_pat_`, `gho_`, `ghs_`, `ghr_`, no grant), or an `X-Muster-Grant-*` header: a person's request, whatever
   else it carries, so a person's forwarded Dex token next to their grant is never taken for the principal's.
2. A bearer whose `azp`, read before verifying, is one of `--app-caller-clients`: the principal's request. Its token
   must [verify](#the-principals-token) in full, or the request is answered `401` before any lane request.
3. Anything else, no bearer included: a person's request without a grant. The session opens and lists the tools, and
   every tool call is `auth_required` with `status: grant_required`.

On a server of the principal alone, every request is the principal's: anything that does not verify is `401`. On a
server of persons alone, every request is a person's. The two never share a credential: a person's request never
reaches the lane, whose installation token stays in pro, and the principal's token is verified and goes nowhere. Each
caller gets its own session and its own [tools](#tools): the principal's are [listed below](#the-principals-tools). A
GitHub token is never taken for a Dex token, so it is never sent to an installation's Dex.

## Tools

A person is served these tools; the principal's are [listed below](#the-principals-tools).

| Tool | Command | Arguments | Read-only |
|---|---|---|---|
| `main_history` | MCP read | `repository` (owner/repo), `since`, `through` | yes |
| `pr_open` | [`devctl pr open`](pr-lifecycle.md) | `repository`, `branch`, `draft`, `issue`, `assignee` | no |
| `pr_ready` | [`devctl pr ready`](pr-lifecycle.md) | `repository`, `number` | no |
| `pr_close` | [`devctl pr close`](pr-lifecycle.md) | `repository`, `number`, `keepBranch`, `comment` | no |
| `pr_revert` | [`devctl pr revert`](pr-lifecycle.md) | `repository`, `commit`, `branch` | no |
| `pr_wait` | [`devctl pr wait`](pr-wait.md) | `repository` (owner/repo), `number`, `timeout`, `failedLog`, `failedLogLines` (1 to 500, default 50) | yes |
| `pr_merge` | [`devctl pr merge`](pr-merge.md) | `repository`, `number`, `timeout`, `releaseTimeout`, `noReleaseWait`, `method` (squash or rebase), `updateBranch`, `acceptRed`, `failedLog`, `failedLogLines` | no |
| `pr_merge_status` | [`devctl pr merge status`](pr-merge.md) | `handle` (empty lists every merge) | yes |
| `ci_rerun` | [GitHub Actions retry](ci.md#retrying-github-actions-through-mcp) | `repository`, `sha`, `fromFailed` (default true) | no |
| `ci_rerun_status` | [GitHub Actions retry status](ci.md#retrying-github-actions-through-mcp) | `repository`, `handle` | yes |
| `release_wait` | [`devctl release wait`](release-wait.md) | `repository`, `version` or `pr`, `timeout`, `catalog`, `images`, `charts` | yes |
| `rollout_wait` | [`devctl rollout wait`](rollout-wait.md) | `installation`, `repository`, `version` or `pr`, `timeout`, `images`, `charts`, `helmreleases` | yes |
| `reservation_reserve` | [`devctl reservation reserve`](reservation.md) | `cluster`, `app`, `branch`, `pullRequest`, `duration`, `exclusive`, `repository`, `dryRun` | no |
| `reservation_list` | [`devctl reservation list`](reservation.md) | `cluster`, `repository` | yes |
| `reservation_extend` | [`devctl reservation extend`](reservation.md) | `pullRequest`, `repository`, `dryRun` | no |
| `reservation_release` | [`devctl reservation release`](reservation.md) | `cluster` and `app`, or `pullRequest`; `repository`, `dryRun` | no |
| `release_promote` (`--release-promote` only) | [`devctl release promote`](release-promote.md) | `repositories` or `team`, `dryRun`, `version`, `branch`, `noFollow`, `followTimeout` | no |

`timeout` is a Go duration, 30m by default and at most 55m, below the hour a gateway keeps a progress-kept call alive.
The release and rollout share one timeout. Use `timeout: "0s"` on `pr_wait`, `commit_wait`, `release_wait` or `rollout_wait` for one
poll within `--no-progress-timeout`. An undecided poll returns `pending` (exit 2), including when a read times out. For
the principal a refused lane read returns `unavailable` (exit 15); a single poll that the busy lane defers (429) returns
`pending` (exit 2), with the lane's reason and its retry interval in `_meta["io.giantswarm.devctl/pollAfterMs"]`.
`pr_merge_status` reads the merges this server runs, `pr_merge`'s, kept in memory; a laptop's detached merges stay on
the laptop.

`ci_rerun` starts new attempts of a commit's failed GitHub Actions runs with the person's GitHub token once all of
the commit's runs finished. It returns `started` (0) with `repository`, `sha`, an opaque `handle`, `runs` and
`skipped`, `pending` (2) while a run is still going, `not_applicable` (3) when no Actions workflow failed, or
`refused` (5). A rerun from the past hour is answered, not repeated. Pass the handle and repository
to `ci_rerun_status` for one poll. Its document identifies the commit and each attempt and returns
`pending` (2), `green` (0) or `red` (1). A malformed handle or repository mismatch returns `refused` (7).

## main_history

`main_history` lists commits on the default branch in landing order, oldest first. Use the first red item's
`sha` to identify the failing merge. If any item has `landedDuringPrevious: true`, the pipelines overlapped
and the returned SHAs are candidates for a bisect.

Pass `repository` as `owner/repo`. The walk starts at `through` (inclusive, defaulting to the branch head)
and stops at `since` (exclusive). The default `last-green` stops at the first green commit encountered walking
backwards. A SHA stops the walk at that commit regardless of its verdict. One GraphQL request reads a
30-commit history page and follows first-parent links within it. A named `through` must be on the default
branch's first-parent path within the head page, or the answer is `not_applicable` (exit 3).

A successful read returns `listed` (exit 0) with `repository`, the resolved `through` SHA, `since`,
`lastGreen` (the newest green SHA encountered, or null), `truncated` (the stop was outside the walk), and
`items`. Each item has the following fields.

- `sha` and its own GitHub check rollup `verdict`, as in `main_status`: `green`, `red`, `pending` or `no_checks`.
- `pr` with the pull request's `number` and `url`, and `issue` with its first closing issue URL. An absent
  pull request or issue is null. Direct pushes are included.
- `landedAt` from the PR's merge time, or the committer date for a direct push.
- `landedDuringPrevious`, true if the first parent ran no checks, its checks are still pending, or a check
  completed after `landedAt`: the item's own pipeline was then the first to test the parent's change. The
  comparison includes the parent at the excluded boundary. A parent with more than 100 check contexts and no
  overlap among the first 100 counts as overlapping, with a warning.

A red item names the culprit only when no item has `landedDuringPrevious` and `truncated` is false; otherwise
the items are candidates for a bisect.

## pr_merge

`pr_merge` is `devctl pr merge` in one call, kept alive by progress like a wait: the wait for green, the merge with the
judged head as the expected head, the branch deletion, then the release wait on the merge commit. It refuses what the
CLI refuses, with the same document: a draft, closed or conflicting pull request (exit 3), another human's (exit 5), a
repository whose team-file entry says `agentMerge: false` (exit 5), `acceptRed` naming a required check or a security
scan (exit 3). These refusals guide an agent; GitHub's branch protection and rulesets are the boundary, for `pr_merge`
and `gh pr merge` alike.

A call on a pull request merged already answers that merge (its `mergeCommitSha` and `mergedBy`, a warning that no
merge call was made) and waits for its release, where the CLI exits 3: an agent that lost an answer calls again and
nothing merges twice. A second call while one runs waits for it. After a merge, "merged, release failed" stays exit 6
and "merged, release not confirmed" exit 9. `timeout` and `releaseTimeout` together stay within 55m; `releaseTimeout`
defaults to the rest, at most 30m. There is no `dispatch`. `failedLog` reads the failed jobs' logs of a red head, as
`pr_wait`'s does (see [CircleCI through GitHub](#circleci-through-github)).

## Answers

A tool answers the command's JSON document as structured content, and the same JSON as text: devctl's envelope
(`command`, `schemaVersion`, `exitCode`, `verdict`, `reason`, `warnings`, `startedAt`, `finishedAt`) and the command's
fields, as the CLI prints them for the same state. The exit code is a field, never an MCP error, except for
`auth_required`: then the call is an MCP error (`isError`) carrying the same document.

## One call per wait

A wait blocks until the command's own verdict, as the CLI does, with the CLI's timeout. While it waits it sends
`notifications/progress` on the caller's `progressToken`, at once and then every `--progress-interval`: a `progress` that
increases and a `message` naming what it waits for and its latest poll. Nothing is sent after the verdict. muster
restarts the server's registered `timeout` on each notification of a call that carries a `progressToken`, up to
`spec.progress.maxDuration`, so `--progress-interval` stays below that `timeout`.

## A call without a progressToken

Not every client sends a `progressToken`: a tool called through muster's `call_tool` meta-tool, or with `muster call`,
may carry none. Nothing keeps such a call alive past the gateway's registered `timeout`, so a blocking tool (`pr_wait`,
`pr_merge`, `release_wait`, `release_promote`) answers it within `--no-progress-timeout` (20s, below muster's 30 s)
instead of blocking until its verdict, and sends no progress:

- `pr_wait` and `release_wait` run their wait for at most that long, whatever `timeout` says, and answer the verdict
  they reached: `green` or `available` when it came in time, `red`, `ci_failed` or any other verdict as it fell, and
  `timeout` (exit 2), its reason naming what is still pending, while the head or the release is not done yet.
- `pr_merge` shares that time between the wait for green and the release wait. A head it has not judged green by then
  is not merged (`timeout`, exit 2). A merged one whose release is not confirmed in the time left is
  `release_unconfirmed` (exit 9); another call answers the merge made already and waits for the release again, with no
  second merge. A call while another merges the same pull request answers `timeout` at once.
- `release_promote` dispatches as with a `progressToken` and follows the runs for at most that long.

Every such answer carries a warning that the call had no `progressToken`. The caller calls the tool again until the
verdict is no longer `timeout` (or `release_unconfirmed` after a merge); a call with a `progressToken` waits for the
verdict in one call. Without a grant the call is `auth_required` as with a token.

## rollout_wait

A person's `rollout_wait` is `devctl rollout wait` in one call: the release wait, then every Flux `HelmRelease` and App CR of the
release's charts on the installation's management cluster, as the CLI judges them; a `pr` that releases nothing is
followed as its merge commit. It never asks Flux to reconcile (the CLI's `--reconcile`), so it stays read-only.

The cluster is read as the person, without a kubeconfig or a credential of the cluster. muster forwards the person's
Dex token in `Authorization` (`forwardToken`), and the server exchanges it at the installation's Dex (RFC 8693,
`connector_id` the Dex connector that trusts the hub's Dex, an ID token with the audience
`audience:server:client_id:dex-k8s-authenticator`), authenticated as the token-exchange client the hub's muster
presents there. The exchanged token goes with every request to the cluster's API, kept until 30 seconds before it
expires, so the cluster answers by the person's access:

- A person the cluster's RBAC refuses gets its refusal, exit 7 with the cluster's message, and no data.
- No forwarded token, or one the installation's Dex refuses (expired, of another Dex): `auth_required`, exit 8; the
  person signs in to muster again. A call whose grant came as its bearer carries no Dex token: `auth_required`, its
  reason saying so; muster forwards the Dex token only next to the grant in `X-Muster-Grant-<app>`.
- An installation the server has no entry for: `not_applicable`, exit 3, naming the ones it reaches. The laptop's
  Teleport context stays the laptop's.

`--installations` names the installations, a JSON file read at start:

```json
{"installations": [{
  "name": "graveler",
  "apiServer": "https://happaapi.graveler.gaws2.gigantic.io",
  "caFile": "",
  "dex": {
    "tokenEndpoint": "https://dex.graveler.gaws2.gigantic.io/token",
    "issuer": "https://dex.graveler.gaws2.gigantic.io",
    "connectorId": "giantswarm-gazelle-oidc",
    "audience": "dex-k8s-authenticator",
    "clientIdFile": "/etc/devctl/installations/graveler/client-id",
    "clientSecretFile": "/etc/devctl/installations/graveler/client-secret"
  }
}]}
```

`caFile` (PEM) is the API's certificate authority, empty for the system roots; `issuer` is what the exchanged token
must name, empty for the token endpoint without `/token`; `audience` defaults to `dex-k8s-authenticator`. Without
`clientSecretFile` the client is a public one, named in the form (kubectl-gs's, for a server run on a laptop).

## Reservations

The `reservation_*` tools are the `devctl reservation` commands as the person, on the GitOps repository `repository`
(default `giantswarm/giantswarm-management-clusters`). They take no `user`: the holder is the GitHub login of the
person's grant, and `reservation_extend` makes them the holder, as the CLI's `--user` does. `reap` stays the CI bot's.

Each call clones the repository's `main` shallowly into a directory of its own under the system's temporary directory
and removes it when it ends, whatever its outcome. The person's token of the App is the clone's git credential, in the
clone's own git configuration, never on a command line; a commit's author is the person, their login and GitHub noreply
address (`<id>+<login>@users.noreply.github.com`), and it is pushed straight to `main`, as the CLI pushes it. The push
reaches `main` only as far as the person's own rights and the repository's protection admit it. `reservation_reserve`
renders the cluster's collections before it commits, loading their remote bases: the image carries `git`, and the
server reaches the bases' host.

A call answers the command's result as the CLI's `--output json` prints it, in devctl's envelope with `repository`, `user`
and, for `dryRun`, `patch`, the commits it made and dropped. Another holder's reservation, or a push the repository did
not take, is `refused` (exit 5) naming the holder, branch and end, or git's refusal; a cluster that is not there or not
enabled, an app it does not serve, a release of what is not reserved or an extend of nothing is `not_applicable` (exit
3). A `progressToken` keeps a call alive past the gateway's timeout while it clones, renders and pushes.

## The organization's principal

`--lane` serves the organization's principal: for it the server acts on GitHub as the installation's workspace GitHub
App and holds no GitHub credential at all. pro and `devctl serve` run once per platform installation, in their own
namespace and in one pod: devctl is the second container, next to pro, which holds the App's key and owns one lane per
App installation, a loopback HTTP stand-in for `https://api.github.com` that sends every request with the installation's
token, one at a time, paced, with a conditional cache. pro's
[GitHub lane](https://github.com/giantswarm/pro/blob/main/docs/github-lane.md) document is the contract between the
two. The principal's calls take no person's token and no installations file; `--grant-app` and `--installations` serve
[persons](#persons) next to it, and `--installations` without `--grant-app` is refused.

| Flag | Default | |
|---|---|---|
| `--lane` | `$PRO_LANE_ADDRESS` | The lane, `http://` on a loopback host (`127.0.0.1:8081` reads as `http://127.0.0.1:8081/`). Serves the principal. |
| `--app-organization` | | The organization the server serves, which `--app-caller-clients` stand for. Required. |
| `--app-caller-issuer` | | The Dex issuer of the callers' tokens. Required. |
| `--app-caller-clients` | | The organization's principal clients at that Dex, comma-separated. Required. |
| `--app-caller-audience` | `devctl` | devctl's own client at that Dex. |
| `--app-owner` | `$PRO_APP_OWNER` | The GitHub account of the App's home installation: what `main_status` reads when its call names no `owner`. |
| `--app-installation` | `$DEVCTL_APP_INSTALLATION` | The local installation the principal's `rollout_wait` reads. Empty serves the principal no `rollout_wait`. |

### The lane

The GitHub REST root is the lane, GraphQL `<lane>graphql`. No request carries `Authorization` or a cookie (the lane drops
them too). Every request names its priority class in `X-Lane-Priority`, the call's `_meta["giantswarm.io/priority"]`:
`merge`, `write`, `continuing` (the default), `starting` or `metrics`; any other value is `usage` (exit 7) before any
request. A request whose path names no account (GraphQL, and REST paths outside `/repos/{owner}`, `/orgs/{org}` and
`/users/{user}`) names the repository's owner, or `main_status`'s account, in `X-Lane-Owner`, which picks the App
installation's lane. `X-Lane-Max-Wait-Ms` is the time the call has left, at most the lane's 20 s.

When a read receives `X-Lane-Refused`, the tool returns **`unavailable` (exit 15)**. A `main_status` refresh
with a previous complete listing returns `listed` with the refusal in its warnings. An `unavailable` observation's
`reason` includes the header value (for example, `not-installed`, `forbidden-path` or `no-owner`) and the lane's
message. Keep the observation open and poll again after `_meta["io.giantswarm.devctl/pollAfterMs"]`. A read must establish that no CI applies
before it can return `not_applicable`.

A 429 with a retry interval supplies `_meta["io.giantswarm.devctl/pollAfterMs"]` directly, with a minimum of 10 seconds. For other refusals,
including during a blocking wait, devctl reports the observation to the lane for its interval. If the report fails,
devctl returns the 60-second fallback and a warning. GitHub responses without the refusal header use their usual
retry handling.

### The principal's token

Every MCP request of the principal's, listings included, carries `Authorization: Bearer <token>`. muster sends the
organization's principal's ID token, renewed before it expires, on every request. The token passes when

- its signature verifies against the issuer's keys (`<issuer>/.well-known/openid-configuration` and its JWKS), RS256;
- `iss` is `--app-caller-issuer`;
- `aud` contains `--app-caller-audience` (muster sends `["devctl", "<principal client>"]`; a token for
  `pro` alone is refused);
- `exp` and `nbf` are current, with 30 s of skew;
- `azp` is one of `--app-caller-clients`, which stand for `--app-organization`;
- `sub` is Dex's subject of that client acting as itself: base64url, unpadded, of the bytes `0x0a`, the varint length of
  the client id and the client id (`Cg9vcmctYS1wcmluY2lwYWw` for `org-a-principal`). A person who signed in
  through the principal client has another subject and is refused.

A token that does not pass is answered `401` with `WWW-Authenticate: Bearer error="invalid_token"` and a JSON
`{"message"}`, before any tool runs and so before any lane request; an issuer whose discovery document does not answer
is `503`. On a server of the principal alone that is every request without such a token; on a server of both, every
request that [claims](#callers) a principal client. The calling organization comes from that token alone, never from an
argument, a header or a repository's owner. A call's log line and metrics name the principal as `client:<id>` and log
its `organization`.

### The principal's tools

| Tool | Arguments | Read-only |
|---|---|---|
| `pr_get` | `repository`, `branch` or `number` | yes |
| `pr_wait` | `repository`, `number`, `timeout`, `failedLog`, `failedLogLines` | yes |
| `commit_wait` | `repository`, `ref` (default the default branch), `sha`, `timeout` | yes |
| [`main_history`](#main_history) | `repository`, `since`, `through` | yes |
| `main_status` | `owner` (default `--app-owner`), `limit` (default 100), `cursor` | yes |
| `release_wait` | `repository`, `version` or `pr`, `timeout`, `images`, `charts` | yes |
| `rollout_wait` (with `--app-installation`) | `installation`, `repository`, `version` or `pr`, `timeout`, `images`, `charts`, `helmreleases` | yes |
| `ci_rerun` | `repository`, `sha`, `fromFailed` (default true) | no |
| `ci_rerun_status` | `repository`, `handle` | yes |
| `pr_open`, `pr_ready`, `pr_close`, `pr_revert` | as above | no |
| `pr_merge`, `reservation_reserve`, `reservation_extend`, `reservation_release`, and `release_promote` with `--release-promote` | as above | no |

The principal's writes are off: the write tools are listed with their write annotations, so a caller can tell them from
the reads, and a call is an MCP error (`isError`) with devctl's document, `refused` (exit 5), its reason starting with
`Writes are off`, before any GitHub request. A person's writes go with their grant.

- `release_wait` reads GitHub through the lane and CircleCI through its GitHub statuses. It probes registries
  anonymously. A private registry denying the read sets the artifact state to `inaccessible` with a `lastProbeError`. Setting
  `catalog: true` returns `usage`. An available release names its `tag` and each `artifacts[].kind`.
- `rollout_wait` reads only the configured installation using the server's ServiceAccount. Another name returns
  `not_applicable`. A PR without a release returns `no_release`. For a chart release it checks the App or
  HelmRelease and its workloads. For a HelmRelease with a chart reference it takes the chart name from the latest
  Helm history entry. A HelmRelease that has not reported its chart yet keeps the poll pending only when it is named in
  `helmreleases` or its chart reference or own name is the chart's. A chart reference's version selector
  and external Helm values are outside the ServiceAccount's read permissions. Readiness comes from the reported
  deployed version, current generation, conditions, and workload status.

- `pr_get` reads a pull request without waiting: of `branch` the newest pull request whose head is that branch of the
  repository's owner, whatever its state (`not_applicable`, exit 3, without one). Verdict `listed`, with `number`,
  `title`, `url`, `author`, `state`, `merged`, `mergedAt`, `draft`, `headSha`, `headRef`, `baseRef`, `mergeableState`,
  `reviewDecision` (GitHub's, of an open one), `approvedBy` and `changesRequested` (each reviewer's latest review),
  `comments`, `createdAt`, `updatedAt` and `claim`. The claim is the standing marker comment
  `<!-- pro-claim {"installation":…,"organization":"…","runner":"…","host":"…","key":"…"} -->` an App (a bot user)
  wrote, the lowest comment id winning: `{ours, installation, organization, runner, host, by, commentId, commentUrl,
  createdAt, claims}`, `ours` when it names `--app-organization`, `claims` the standing markers; `null` without one. A
  person's comment that copies a marker is ignored.
- `pr_wait` is the one above; with `timeout` `0s` it is an observation.
- `commit_wait` is `pr_wait`'s verdict for a commit without a pull request: the head of `ref`, or `sha` on `ref`. No
  context is required of a commit already on its branch, so every check run, status, Actions run and CircleCI job of it
  finishes without failing; CircleCI's jobs are the ones its configuration runs on `ref`. A commit younger than the
  registration grace (a minute after its committer date) without a run of its own is still pending. Its document is
  `commit wait`'s: `repository`, `ref`, `headSha` and `pr_wait`'s checks, without `number` and `baseRef`. With `timeout`
  `0s` it is an observation.
- `main_status` reads GitHub's check rollup for each default branch's head. Each repository's verdict is `green`
  (`SUCCESS`), `red` (`FAILURE`, `ERROR`), `pending` (`PENDING`, `EXPECTED`) or `no_checks`. A sweep reads up to
  3,000 repositories in GraphQL pages of 25, skipping archived, disabled and empty repositories. Each page has a
  one-minute deadline and retries HTTP 5xx after one second and then two seconds.
- Callers share one sweep per owner in this server. The call that starts a sweep sets its lane priority and waits up
  to 20 seconds, within muster's 30-second tool timeout. Calls that join the first sweep also wait up to 20 seconds.
  If the first sweep is still running when a call's budget expires, the call returns `pending` (exit 2) with
  `_meta["io.giantswarm.devctl/pollAfterMs"]` of 10,000. The sweep continues with its own ten-minute deadline.
- A complete sweep answers `listed`. `sweptAt` is when the server finished reading the account. Once the lane's poll
  interval has elapsed, the next call starts a refresh. If the refresh exceeds that call's budget, the call returns
  the previous listing. A call that joins a running refresh returns the previous listing immediately. In both cases,
  the listing keeps its `sweptAt`, sets `sweeping: true` and asks the caller to poll again in 10 seconds.
  A failed refresh keeps the previous listing and adds a warning naming the failure.
  Without a complete listing, a refused read answers `unavailable` (exit 15) with the lane's refusal code and message.
  A refusal's retry interval sets the next poll, with a ten-second minimum.
- `repositories` contains up to `limit` rows (default 100, range 1–1,000), sorted by `repository`
  (`owner/repo`). Each row also has `branch`, `sha`, `committedAt`, `verdict` and `state`. Pass `nextCursor` as
  `cursor` to read names strictly after it. The last page omits `nextCursor`. Both `total` and `counts` by verdict cover
  the whole listing on every page.
  `commit_wait` gives devctl's own verdict for one repository.

### Observations

The server reports one observation per `main_status` sweep, per `pr_get`, `main_history`, or `ci_rerun_status` call, and per `pr_wait`, `commit_wait`, `release_wait`, or `rollout_wait`
call with `timeout` `0s`. After each poll it reports the cost to the lane, `GET
/_lane?owner=<account>&observation=<key>&restPoints=<n>&graphqlPoints=<n>` (a REST GET 1 point, any other method
5, a GraphQL query 1, a mutation 5, every request the lane sent upstream, a `304` included), and maps the lane's
`nextPollMs` to the result's `_meta["io.giantswarm.devctl/pollAfterMs"]`, at least 10,000. The key is `devctl.<tool>:<subject>`:
`devctl.pr_wait:giantswarm/devctl#7`, `devctl.pr_get:giantswarm/devctl:<branch>`,
`devctl.commit_wait:giantswarm/devctl@<ref or sha>` (without `@` for the default branch),
`devctl.main_status:giantswarm`, `devctl.main_history:org-a/repo-a`, `devctl.release_wait:org-a/repo-a#42`, `devctl.release_wait:org-a/repo-a@v1.2.3`,
and `devctl.rollout_wait:inst-a/org-a/repo-a@v1.2.3`. A lane that does not answer the report leaves a warning and a polling delay of 60,000 ms.
For a fresh `main_status` listing, `_meta["io.giantswarm.devctl/pollAfterMs"]` is the remaining interval, at least 10,000. The
`_meta["io.giantswarm.devctl/githubPoints"]` of every result of the principal's is `{rest, graphql}`, the points the call cost. The call that starts a sweep reports its
points if it finishes within the budget. A call that joins a sweep or serves a listing from memory costs zero.

An unchanged pull request or commit costs no primary budget, as the lane answers GitHub's `304` with its cached `200`
(`X-Lane-Cache: hit`); GraphQL has no conditional request, so `main_status`'s queries and `pr_get`'s review decision
cost points each time they reach GitHub.

## What only a laptop has

The server has no version gate (its deployment pins the version), reads no keychain, docker keychain or kubeconfig,
keeps nothing under `$XDG_STATE_HOME`, does not ignore SIGHUP (SIGTERM drains the running calls for 30s) and runs its
waits at scale 1 whatever `DEVCTL_TIME_SCALE` says.

## Persons

`--grant-app` serves persons: the server acts on GitHub with the token of the person a call is made for, never through
the lane; with no token for them a call is `auth_required`. That token is the person's grant, their user access token
of the GitHub App muster keeps as `--grant-app` (muster's `aggregator.providerApps`; on a Giant Swarm installation the
`<installation>-agents` App, the identity coding agents use for git). muster sends it once the person granted the App,
in either of two ways the server takes alike:

- as `Authorization: Bearer ghu_…` itself, when the server's `MCPServer` names the App in `spec.auth.grantApp`;
- in `X-Muster-Grant-<app>` on every call, when the `MCPServer` names the App in `spec.auth.providerApps`, next to the
  person's forwarded Dex token in `Authorization` (`forwardToken`).

The header wins when a request carries both. The server stores no token and runs no sign-in.

A grant sent as the bearer is confirmed at GitHub on every call, whether or not the call names a repository, before
any other request: it must be a user access token of the App `--github-app` names by its slug (empty is
`--grant-app`). `GET /user/installations` with it, kept five minutes, lists only the installations of the App the
token is of; the list must not be empty and every entry's `app_slug` must be that slug, case aside. Anything else is
`auth_required`, exit 8, its reason naming the App, without `status: grant_required`: the person may hold a grant, of
another App, and signing in again would not change the token muster sends. The grant in `X-Muster-Grant-<app>` is the
one muster keeps for that App and is not confirmed this way.

- The grant names the caller: GitHub's user for the token (`GET /user`, kept five minutes), its login and id.
- No grant, or one GitHub refuses: every tool call, `pr_merge_status` included, is `auth_required` with
  `status: grant_required` and `apps: [<app>]` in the structured content, which muster answers with the App's sign-in
  link (`authUrl`); after the person signed in, the same call acts as them. Opening a session and listing the tools
  need no grant, so the person sees the tools before granting the App.
- A repository whose owner the App is not installed on (`GET /user/installations` with the person's token, kept five
  minutes): `not_applicable`, exit 3, naming the owner and the App (`--github-app`). Such a repository is for devctl on
  a laptop.

The forwarded ID token is not read for GitHub: it is what `rollout_wait` exchanges at an installation's Dex. A call
whose grant came as its bearer has none.

A promotion's document names the identity source `platform`. The private registry is read anonymously.

## CircleCI through GitHub

The server holds no CircleCI credential; the laptop keeps its own. `pr_wait`, `pr_merge` and `release_wait` read
CircleCI only through the commit statuses it posts to GitHub (`ci/circleci: <job>`). A job behind `requires:` posts
nothing until the jobs it requires have finished, so the waits read the jobs CircleCI runs from the revision's
`.circleci/config.yml` through GitHub: devctl's static generated setup workflow continues with `.circleci/workflows.yml`
deep-merged with `.circleci/custom.yml`, any other configuration is its own; a job runs when its `filters` take the
pull request's branch (`pull/<n>` for a fork) or the tag and at least one job it requires runs (or it requires none), an approval posts nothing,
and a workflow runs when its `when`/`unless` holds for a push (pipeline parameters at their defaults, `trigger_source`
`webhook`), a scheduled one never. Every such job that has posted no status yet keeps a wait pending, named
`ci/circleci: <job> (not posted yet)`. What the configuration cannot tell before the pipeline runs (a matrix job, a
condition on another pipeline value, a runtime continuation such as multi-image setup, or another setup workflow) is a warning, and those jobs count once
they post.

For images and charts, `release_wait` judges the tag's CI by those statuses on the tag's commit: green
once every tag job posted, no job is pending and the newest status of no context failed; the document's
`pipeline` lists the jobs, with no CircleCI id,
number or url. A job the branch's pipeline runs too may have posted from that pipeline; the tag-only jobs require it,
so they post only once it ran in the tag pipeline.

For a CircleCI repository that ships release assets without images or charts, commit statuses cannot
distinguish a stable tag's pipeline from its candidate's on the same commit. `release_wait` times
out naming the missing tag-pipeline verification. Use `devctl release wait` with the laptop's
CircleCI login to verify that pipeline and its release assets.

With `failedLog`, a red `pr_wait` or `pr_merge` answers `failedJobs[{name, source, url, logTail, logError}]`, as
`devctl pr wait --failed-log` does, and `failedLogLines` is `--failed-log-lines`: 1 to 500, default 50. A green or
pending head reads no log. The server keeps each line up to 4 KiB and, of a CircleCI job, the last MiB of its failed
steps' output; a marker names the bytes cut. The full log stays the CLI's (`--failed-log-lines 0`). The logs are read
within the call's time, so a call without a `progressToken` still answers within `--no-progress-timeout`; a log not read
by then carries a `logError`. A GitHub Actions job's log is read with the call's GitHub token. A CircleCI job is the one a
failed `ci/circleci: <job>` status links (`https://circleci.com/gh/<owner>/<repo>/<job>`), named by that context; the
output of its failed steps is read from CircleCI's API without a token. CircleCI answers that for a public project
alone, so a private project's job carries a `logError` instead of its tail. So does a job of a project CircleCI set up
through its GitHub App, whose slug is `circleci/<org id>/<project id>` rather than `gh/<owner>/<repo>`: the server
cannot tell it belongs to the repository, and CircleCI's job output API names jobs by `github/<owner>/<repo>`.

The CircleCI operations behind `devctl pr rerun`, `devctl ci jobs`, `devctl release rerun` and the failed-log tails of
private projects require the CLI's CircleCI login. The MCP tool `ci_rerun` retries GitHub Actions only. For a failed
CircleCI check, use `devctl ci rerun` with its workflow ID.

## Tracing

Each call logs one JSON line on stderr — `tool`, the caller's GitHub `login` and `userId`, `repository`, `verdict`,
`exitCode`, `duration` — and, with `--metrics-address`, counts it at `/metrics`:
`devctl_mcp_tool_calls_total` and `devctl_mcp_tool_call_duration_seconds` by `tool`, `login`, `user_id`, `repository`
and `verdict`. A call refused before its grant named the caller (no grant, a usage error) is `login` `anonymous` with
an empty id; the organization's principal's is `client:<id>` with an empty id, its log line naming its `organization`.
A metric's `repository` is a GitHub `owner/repo` of a call past its usage checks, else empty.

## Deployment

The chart `helm/devctl` runs the server from the image CircleCI pushes on every tag, so the server and the binary share
a version (its MCP `serverInfo.version`). One values change registers it with muster: `muster.mcpServer.enabled` with
`github.grantApp` renders one
`MCPServer` with `toolPrefix: devctl` — tools `x_devctl_<tool>` — unpinned, `forwardToken: true`,
`providerApps: [<grantApp>]`, `timeout` 30 s and `progress.maxDuration` 3600 s. It runs one replica: a merge lives in
the memory of the replica that runs it.

To serve the organization's principal, set `appInstallation` to the local installation name and configure the lane and
caller flags using `extraArgs` or their supported environment variables. This value enables the ServiceAccount token
mount and binds the chart's ServiceAccount to a read-only ClusterRole for HelmReleases, Apps, Deployments, StatefulSets
and DaemonSets. When the Cilium policy is enabled it also permits egress to the Kubernetes API. `github.grantApp`
(`--grant-app`) serves persons next to the principal.

For persons, `installations`, by name, are what their `rollout_wait` reaches: `baseDomain` derives the API (`https://happaapi.<baseDomain>`)
and the Dex (`https://dex.<baseDomain>`), and the exchange client is the hub muster's Secret
`<name>-token-exchange-credentials` in the release namespace, mounted into the pod. With installations, the
`MCPServer`'s `requiredAudiences` carry `dex-k8s-authenticator`, the audience the installations' Dex connectors accept.

On Cilium clusters, `networkPolicy.enabled: true` renders the server's egress policy: DNS through Cilium's DNS
proxy, HTTPS to GitHub, the public and private registries and the catalog host, and each installation's Dex token
endpoint and management API. The installation endpoints come from the same helper as the installations file,
including `apiServer` and `dex.tokenEndpoint` overrides and their ports; IP endpoints use CIDR rules. Adding an
installation then updates both the server and its egress in one values change. The policy selects only this
release's pods and controls egress; ingress remains the deployment's responsibility. It covers the server's default
GitHub, registry and catalog endpoints; deployments overriding those with `extraEnv` need matching egress rules.

An installation's muster configuration adds the toolset presets `devctl` (`server: devctl`, every tool, the write
tools included) and `devctl-read-only` (`pr_wait`, `release_wait`, `rollout_wait`, `pr_merge_status` and
`reservation_list` by name), which resolves to the same devctl tools as muster's built-in `read-only`. A preset names
`reservation_list` ahead of the server: a name no tool in the [list above](#tools) answers matches nothing until a
release serves it.
