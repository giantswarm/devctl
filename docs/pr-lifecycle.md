# Pull request lifecycle

The four commands emit a single JSON document with devctl's envelope. Each has an MCP tool with the same outcomes.
A person's call uses the person's GitHub token. The organization's principal is listed the tools and their arguments,
and its calls are refused with exit 5 before contacting GitHub.

| Command | MCP tool | Success |
|---|---|---|
| `devctl pr open <owner/repo> <branch> [--draft=false] [--issue <url>] [--assignee <login>]` | `pr_open` | `opened` or `listed` |
| `devctl pr ready <owner/repo> <number>` | `pr_ready` | `ready` |
| `devctl pr close <owner/repo> <number> [--keep-branch=false] [--comment <reason>]` | `pr_close` | `closed` |
| `devctl pr revert <owner/repo> <commit> --branch <branch>` | `pr_revert` | `opened` or `listed`, with `conflict: false` |

## Open and ready

`pr_open` opens a draft against the repository's default branch. Set `draft` to false to open it ready for review.
With an `issue` URL, the PR takes its title from the issue and its body links back with `Towards <issue URL>`.
Without an issue, the head commit's subject supplies the title. The optional `assignee` is added to the PR, also to
an existing one, so a retry finishes an assignment that failed. A login GitHub does not assign is `refused` (exit 5).
An existing open PR for the same repository and head branch is returned as `listed`. A missing branch is
`not_applicable` (exit 3). A branch with no commits ahead of the default branch is `refused` (exit 5).

`pr_ready` marks a draft ready for review. Calling it again also returns `ready`.
A closed or merged PR is `refused` (exit 5).

## Close

`pr_close` posts the optional `comment` before closing an open PR. The head branch is kept by default.
Set `keepBranch` to false to delete a head branch in the same repository. A retry can finish branch deletion after
the PR has closed. A fork's branch stays in its own repository. A merged PR is `refused` (exit 5).

Open, ready and close return `pullRequest` with `number`, `url`, `headSha`, `draft` and `state`.

## Revert

`pr_revert` applies the inverse of a commit relative to its first parent on top of the current default-branch head.
For a merge commit, this undoes the changes the merge introduced relative to that parent. A commit outside the
default branch's history or a commit without a parent is `refused` (exit 5).

The ready PR is titled `Revert "<commit subject>"` and names the commit and any associated merged PR.
The requested `branch` holds the revert. A retry returns the open PR for that head with verdict `listed`. A branch a
previous call left without a PR is resumed: still at the default-branch head it gets the revert; holding a previous
call's revert of the same commit it is reset to the default-branch head and gets the revert again, so the PR carries
nothing this call did not make. Any other existing branch is `refused` (exit 5) and left in place: name another branch.
Both success verdicts include `pullRequest` with `number`, `url` and `headSha`.
Squash-merging the PR keeps the temporary inverse commit's parentage out of the default branch.

When the three-way merge conflicts, devctl removes the branch it created and returns `conflict: true` with verdict
`conflict` (exit 3). The MCP call returns a normal structured result that a workflow can branch on. Only `opened`,
`listed` and `conflict` carry `conflict`; a refusal or a failed request or cleanup carries none.
