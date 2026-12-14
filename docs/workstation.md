# Checking a laptop for post-quantum readiness: `devctl workstation check`

```nohighlight
devctl workstation check [--verbose] [--output table|json]
```

The command checks whether the tools on this machine that connect to Giant Swarm infrastructure offer hybrid post-quantum key exchange: X25519MLKEM768 for TLS and mlkem768x25519-sha256 for SSH. For each check that warns or fails, it prints the command (or the steps) that fixes it on this OS. It runs on macOS, Linux and Windows.

The client decides whether a connection can use hybrid key exchange, because the server can only accept what the client offers. Whether a client offers it depends on the Go version a CLI was built with, the TLS library a tool links against, and the OpenSSH and VPN client versions. Server logs can't see any of this.

It also checks that the environment every program started from your shell inherits holds no credentials.

## What it does and doesn't do

- It's read-only. It never installs, updates, changes or deletes anything. It only prints commands for you to run.
- It runs the tools it checks only to print their versions (`ssh -V`, `openssl version`, `tsh version --client`, and similar) and configuration (`ssh -G github.com`, and `git ls-remote --get-url` for the URL git turns a GitHub HTTPS URL into). Neither opens a connection, though `ssh -G` runs any `Match exec` commands in your ssh configuration. It reads Go binaries' versions from their build information without running them.
- It reads the kubeconfig to find the credential plugins its users run, and runs none of them. A plugin's arguments can hold a secret, such as an OIDC client secret, so they never appear in the output.
- It reads its own environment and your shell's startup files to find credentials. It names a variable and the file and line that set it, never its value.
- No results leave the machine. It makes two kinds of read-only requests, and neither carries anything about the machine:
  - A GET to the Teleport cluster's public ping endpoint (`https://teleport.giantswarm.io/webapi/ping`), to read the cluster's version and the client version it wants.
  - When an SSH key is weak, GETs of the public SSH keys of your GitHub account (`/users/<login>/keys` and `/users/<login>/ssh_signing_keys`), which GitHub publishes for every account. The keys are compared on the machine. The login comes from `devctl auth login`, or from `gh` when devctl has none; without either, the check says so and names both possible replacements.

  Like every devctl command, it also runs devctl's version check, which reads the latest devctl release from GitHub.
- devctl refuses to run while it's outdated (exit 7, `devctl version update`), so the manifest the checks follow can't go stale on a laptop.

## The checks

| Check | What it checks | Fails when |
| --- | --- | --- |
| `go-binary/<tool>` | Every copy of each CLI on `PATH`, in `PATH` order. Each copy's Go version comes from its build information (`debug/buildinfo`). | The first copy (the one that runs) was built with Go older than 1.24, or its default `GODEBUG` sets `tlsmlkem=0` (a main module whose `go` line predates 1.24). An older version than the manifest's minimum (flux 2.7), a shadowed copy without hybrid key exchange, or a first copy that isn't a Go binary is a warning. A first copy that is a script, such as a version manager's shim, gets no install, which wouldn't change what runs: install a new release with the version manager. |
| `openssh` | `ssh -V` of the `ssh` first on `PATH`. | It's older than OpenSSH 10.4. |
| `openssh-kex` | `ssh -Q kex`, and `ssh -G github.com` for a `KexAlgorithms` override. | `mlkem768x25519-sha256` isn't supported, or the configuration for github.com drops it. |
| `openssl` | `openssl version` of the copy first on `PATH`. | It's LibreSSL, or OpenSSL older than 3.5. |
| `curl` | The default TLS backend in `curl -V`. | Never fails. It warns when the backend isn't OpenSSL 3.5 or newer, BoringSSL or AWS-LC. |
| `git-https` | macOS only: the libcurl that git's `git-remote-https` links, and with `git ls-remote --get-url`, run outside any repository, whether a `url.<base>.insteadOf` rule in your or the system's git configuration rewrites all of GitHub's HTTPS URLs to SSH. | Never fails. It warns when that's the system libcurl (LibreSSL) and GitHub's HTTPS URLs aren't rewritten to SSH, and suggests the rewrite. A rewrite to `git://`, `file://` or another HTTPS host isn't SSH, and a rule for one organisation doesn't cover GitHub. With the rewrite, HTTPS remotes on other hosts still use LibreSSL; the check notes it. |
| `teleport` | `tsh`'s version against the client version the cluster names (`auto_update.tools_version` in its ping, its `server_version` when it names none). | `tsh`'s major and minor version are behind that version. Ahead of the cluster is a warning, and so is a cluster that can't be reached. The fix is `tsh update` only when the cluster updates client tools (`auto_update.tools_auto_update` in its ping); otherwise `tsh update` changes nothing, and the fix installs the client version the cluster names: Teleport's package on macOS, Teleport's install script on Linux, a download link on Windows. |
| `kubeconfig` | The credential plugins (`users[].user.exec`) of the kubeconfig: the files of `KUBECONFIG`, or `~/.kube/config`. kubectl runs a plugin to sign in to a user's clusters. `tsh kube login`, which devctl also runs for the Teleport contexts, writes the path of the tsh that ran it, so kubectl keeps running that copy after a newer tsh comes first on `PATH`. A plugin that is the first copy on `PATH` of a CLI the `go-binary` checks cover is left to that check; for `kubectl <plugin>`, the plugin is `kubectl-<plugin>` on `PATH`. | A plugin kubectl runs is built with Go older than 1.24, or its default `GODEBUG` sets `tlsmlkem=0`. A plugin that isn't there is a warning. When the kubeconfig names the plugin by a path and the copy first on `PATH` offers hybrid key exchange, the fix points the kubeconfig at that copy with `sed` (on Windows, an instruction). It changes only `command:` lines, refuses to run a second time, edits the file a symlinked kubeconfig points to, and keeps the kubeconfig as it was in `<kubeconfig>.devctl-backup`, numbered when that name is taken; `kubectl config set-credentials` would drop the plugin's arguments. Otherwise the fix updates the tool. A plugin that isn't a Go binary, such as `aws eks get-token`, is a note: the `cloud-cli` checks cover `aws` and `az`. |
| `vpn` | macOS: the Tunnelblick version, its default OpenVPN build and every connection's OpenVPN version setting. Linux: the OpenSSL in `openvpn --version`. | Tunnelblick is older than 10.0.3, or an OpenVPN build in use links OpenSSL older than 3.5. |
| `cloud-cli/<tool>` | Best effort: the OpenSSL of the Python that `aws` and `az` run, found through their wrapper script. A CLI that bundles Python in a binary is skipped. | That OpenSSL is older than 3.5. |
| `ssh-keys` | The keys in `~/.ssh/*.pub` and in the agent (`ssh-add -L`). A weak key is compared with the public keys of your GitHub account. | Never fails. RSA keys under 3072 bits and DSA keys are a warning. A key on your GitHub account is to be replaced with an Ed25519 key, because GitHub doesn't accept post-quantum keys yet; any other with a hybrid key (`mldsa44-ed25519`), or with Ed25519 when this ssh can't make one. The fix makes the key only when neither it nor its `.pub` exists. Its `gh ssh-key` commands need scopes gh's default login lacks, so the fix starts them with `gh auth refresh`. Ed25519 and ECDSA keys aren't flagged. Certificates, and a key whose certificate is in the agent (Teleport's, after `tsh login`), aren't flagged either: their issuer replaces them. |
| `environment` | The environment devctl runs with, which every program started from the same shell inherits: AI agents and every tool they run included. A variable holds a credential when its value has a known format (GitHub, GitLab, CircleCI, Slack, Anthropic, OpenAI, 1Password, Vault, npm, Docker Hub and Hugging Face tokens, Google API keys, age secret keys, private keys, JSON web tokens), or when it's named like one (`TOKEN`, `SECRET`, `PASSWORD`, `API_KEY`, …) and its value is at least 8 characters, no `op://` reference and no file's path. A few names that hold no credential of yours are ignored, such as `AWS_ACCESS_KEY_ID`. For each variable it names the line of your shell's startup files (zsh, bash, fish) that sets it. Under `op run`, which puts the secrets it resolves into the environment of what it runs, the check is skipped: run `command devctl workstation check`, past an alias that wraps devctl. | Never fails. A credential in the environment is a warning. The fix keeps each secret in 1Password: delete the line that sets it, export a reference (`op://<vault>/<item>/<field>`) where a tool needs one, and run that tool with `op run -- <tool>`. `GITHUB_TOKEN` and `GH_TOKEN` needn't be exported: devctl and gh keep their GitHub login in the system keychain. The devctl commands that still read `GITHUB_TOKEN`, `devctl repo setup`, `repo checks`, `repo reconcile` and `app installation`, get it from `gh auth token` for that run alone. Values are never printed. |

A check is `skipped` when the tool isn't installed or the check doesn't apply on this OS.

The minimums, the list of CLIs and the fix commands are in the manifest [`pkg/workstation/manifest.yaml`](../pkg/workstation/manifest.yaml). It's embedded in devctl, so a new minimum needs only a manifest change and a release.

## Exit codes

| Code | Meaning |
| --- | --- |
| 0 | No check failed. Warnings are allowed. |
| 1 | At least one check failed. |
| 7 | A wrong call, for example an unknown `--output`, or an outdated devctl. The reason says which; for the latter, run `devctl version update`. |

## Output

By default the command prints what needs to be done: each check that fails, then each that warns. A finding starts with its status, FAIL or WARN, and what it's about, then gives its path, lists its problems, and gives its fix as one block of commands to copy, run in order. One line counts the checks that are OK or skipped. `--verbose` (`-v`) lists those first, one line each with its status (`OK` or `SKIP`) and what was found; `--output json` has every check's details.

```nohighlight
FAIL  flux

  Path /usr/local/bin/flux

  - Built with go1.23.6, older than Go 1.24, so it offers no hybrid key exchange.
  - Version 2.5.1 is older than the required 2.7.0.

  Fix:

    brew install fluxcd/tap/flux
    rm /usr/local/bin/flux

FAIL  Teleport (tsh)

  Path /usr/local/bin/tsh

  - tsh 18.6.1 is older than the cluster's 18.11.13. Its major and minor version must match the cluster's.

  The cluster doesn't update client tools, so tsh update changes nothing: install tsh 18.11.13, the version the cluster names.

  Fix:

    curl -fsSLO https://cdn.teleport.dev/teleport-18.11.13.pkg
    sudo installer -pkg teleport-18.11.13.pkg -target /
    rm teleport-18.11.13.pkg

WARN  curl

  Path /usr/bin/curl

  - This version of curl is insecure, as it uses the macOS LibreSSL. Use curl with OpenSSL 3.5 or newer.

  Fix:

    brew install curl
    grep -qsF '$(brew --prefix curl)/bin' ~/.zshrc || echo 'export PATH="$(brew --prefix curl)/bin:$PATH"' >> ~/.zshrc

  Then open a new shell.

17 checks are OK, 3 were skipped. Use --verbose for more details.
```

A stale copy of a CLI is removed in the same block when the update installs the tool elsewhere: `brew install` doesn't replace `/usr/local/bin/flux` unless that is Homebrew's own link. When a newer copy is already further down `PATH`, the fix is only the removal; a shadowed copy that the update replaces in place is kept. The line that puts a newly installed openssl or curl first on `PATH` goes to the profile of the shell in `$SHELL` (zsh, bash or fish), and only once.

### JSON (`--output json`)

`--output json` prints one JSON document on stdout for every outcome, including a wrong call and an outdated devctl: then `checks` is empty and `reason` says what went wrong. It starts with the envelope that devctl's agent-facing commands share ([auth.md](auth.md#exit-codes-and-the-json-envelope)), and `schemaVersion` is the envelope's version: a breaking change to this document increases it. Fields are only added within a schema version.

```json
{
  "command": "workstation check",
  "schemaVersion": 1,
  "exitCode": 1,
  "verdict": "red",
  "reason": "2 of 25 checks failed",
  "warnings": [],
  "startedAt": "2026-12-03T10:00:00Z",
  "finishedAt": "2026-12-03T10:00:02Z",
  "devctlVersion": "8.178.0",
  "os": "darwin",
  "arch": "arm64",
  "summary": {"ok": 17, "warn": 3, "fail": 2, "skipped": 3},
  "checks": [
    {
      "id": "go-binary/flux",
      "kind": "go-binary",
      "status": "fail",
      "title": "flux",
      "path": "/usr/local/bin/flux",
      "found": "/usr/local/bin/flux: go1.23.6, version 2.5.1 (1 more on PATH)",
      "problems": ["Built with go1.23.6, older than Go 1.24, so it offers no hybrid key exchange."],
      "notes": ["/opt/homebrew/bin/flux is up to date and runs once this copy is removed."],
      "fix": {"commands": ["sudo rm /usr/local/bin/flux"]},
      "copies": [
        {"path": "/usr/local/bin/flux", "goVersion": "go1.23.6", "version": "2.5.1", "hybridKex": false, "shadowed": false},
        {"path": "/opt/homebrew/bin/flux", "target": "/opt/homebrew/Cellar/flux/2.8.0/bin/flux", "goVersion": "go1.27.1", "version": "2.8.0", "hybridKex": true, "shadowed": true}
      ]
    }
  ]
}
```

| Field | Description |
| --- | --- |
| `verdict` | `green` when no check failed (exit 0), `red` otherwise (exit 1). |
| `reason` | Empty on exit 0. Otherwise it says how many checks failed. |
| `devctlVersion` | The devctl that ran the checks, and so the manifest it followed. |
| `os`, `arch` | `GOOS` and `GOARCH`: the fix commands are for this OS. |
| `summary` | The number of checks with each status. |
| `checks[]` | One entry per check, in the order of the table above. |
| `checks[].id` | Unique in the document: the kind, followed by `/<tool>` for the checks of one tool. |
| `checks[].kind` | One of `go-binary`, `openssh`, `openssh-kex`, `openssl`, `curl`, `git-https`, `teleport`, `kubeconfig`, `vpn`, `cloud-cli`, `ssh-keys` and `environment`. |
| `checks[].status` | `ok`, `warn`, `fail` or `skipped`. |
| `checks[].title` | What the check is about, for a person: `flux`, `curl`, `SSH keys`. |
| `checks[].path` | The file the check is about, such as the copy that runs, the app or the kubeconfig. Absent when there's none, or several. |
| `checks[].found` | What was found, in one line. |
| `checks[].problems` | What's wrong, one sentence each. Always a list, empty on `ok` and `skipped`. |
| `checks[].notes` | Further information, one sentence each. Always a list, possibly empty. |
| `checks[].fix` | What to do on this OS. Absent on `ok` and `skipped`, and when nothing can be suggested. `commands` are run in order, as one block; `text` is an instruction when the fix isn't a command (a setting in an app, a URL when there's no command for this OS), or what to know about the commands. |
| `checks[].copies[]` | `go-binary` only. Each entry is one copy on `PATH`: `path`, `target` (where a symlink resolves to), `goVersion`, `version`, `hybridKex`, `shadowed` (an earlier copy runs instead), `error` (why the build information couldn't be read, for example because the copy isn't a Go binary) and `script` (the copy is a script, such as a version manager's shim). |
| `checks[].keys[]` | `ssh-keys` only. Each entry is one public key: `source` (the `.pub` file, or `agent`), `file` (the key's `.pub` file, for a key in the agent the one with its fingerprint or the path the agent names it by), `comment` (keys in the agent only: the agent's name for the key), `type`, `bits` (RSA), `fingerprint` (SHA256, of the key inside a certificate), `certificate`, `certified` (a certificate for the key is in the agent), `weak`, and `github` (`authentication`, `signing` or `both` when the key is on your GitHub account; absent when it isn't, or when the account wasn't read: it's read only when a key is weak). Comments of keys in files aren't included. |
| `checks[].plugins[]` | `kubeconfig` only. Each entry is one credential plugin of one kubeconfig file: `kubeconfig` (the file), `command` (the plugin as the file names it, without its arguments; `kubectl <plugin>` for a kubectl plugin), `users` (the kubeconfig users that run it), `path` (the file kubectl runs; absent when there's none), and `target`, `goVersion`, `hybridKex`, `error` and `script` as for `copies[]`. |
| `checks[].variables[]` | `environment` only. Each entry is one variable that holds a credential: `name`, `format` (the credential format its value has, such as `GitHub token`; absent when it's judged by its name) and `setIn` (the startup files that set it, with the line: `~/.zshrc:12`; always a list, empty when none does). Values are never included. |
