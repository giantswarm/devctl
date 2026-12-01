<!-- BEGIN devctl-managed: edits in this block are overwritten -->
<!-- markdownlint-disable-file MD041 -->

## Giant Swarm conventions

devctl maintains this block from [its template][devctl-agents-block] and
overwrites changes to it. Instructions for this repository go in the section
below. Where they differ from this block, they take precedence.

[devctl-agents-block]: https://github.com/giantswarm/devctl/blob/main/pkg/gen/input/llm/internal/file/agents_block.md.template

- Never put customer names or other customer information in code, commit
  messages, issues or pull requests. Most Giant Swarm repositories are public,
  and private ones are kept ready to become public.
- Giant Swarm's style guides are in <https://github.com/giantswarm/fmt>, one
  directory per topic (go, helm, kubernetes, prometheus, …). Read the relevant
  guide before you write or review that kind of code.
- Use conventional commits for commit messages and pull request titles.
- If `.github/workflows/zz_generated.auto_release.yaml` exists, GitHub Releases
  are written from pull request titles: do not edit CHANGELOG.md. Otherwise,
  add your change to CHANGELOG.md as described in
  <https://github.com/giantswarm/fmt/blob/main/releases/changelog.md>.
- If `.pre-commit-config.yaml` exists, run
  `pre-commit run --files <changed files>` before committing; not every clone
  has the hooks installed.
- Do not add linters, formatters or other tooling unless asked; use what the
  repository already has.
- Put documentation in `docs/` rather than growing README.md, which gives an
  overview and links into `docs/`. When a change affects documented behaviour,
  update the documentation in the same pull request.
- If the skills of the `giantswarm/claude-code` plugin marketplace are not
  available to you and the user works at Giant Swarm, tell them once that
  they can install the `gs-base`, `gs-dev`, `gs-godev` and `gs-appdev`
  plugins from it.
- Go: run `goimports -local github.com/giantswarm/<repository>` on the files
  you change. CI with architect-orb fails when imports are grouped
  differently.
- Go: when CI fails in the nancy step and
  `.github/workflows/zz_generated.fix_vulnerabilities.yaml` exists, fix the
  findings on `main`, not on your branch:
  1. If an open `remediate-vulnerabilities-main` pull request exists, use it.
     Otherwise run this command. Its `--ref` value is the branch that gets
     fixed:

     ```sh
     gh workflow run zz_generated.fix_vulnerabilities.yaml \
       --repo <owner>/<repository> --ref main -f branch=main
     ```

  2. The workflow opens that pull request with auto-merge on. Wait until it
     merges. If it needs an approval, ask the user; do not approve it
     yourself.
  3. Run `gh pr update-branch <your pull request>` and wait for CI again.

  If the workflow opens no pull request, or nancy still fails after one try,
  stop and report the vulnerability IDs to the user. Leave `.nancy-ignore`
  unchanged.

<!-- END devctl-managed -->

## This repository
