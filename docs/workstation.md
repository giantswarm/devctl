# Checking a laptop for post-quantum readiness: `devctl workstation check`

```nohighlight
devctl workstation check [--output table|json]
```

The command checks whether the tools on this machine that connect to Giant Swarm infrastructure offer hybrid post-quantum key exchange: X25519MLKEM768 for TLS and mlkem768x25519-sha256 for SSH. For each check that warns or fails, it prints the command (or the steps) that fixes it on this OS. It runs on macOS, Linux and Windows.

The client decides whether a connection can use hybrid key exchange, because the server can only accept what the client offers. Whether a client offers it depends on the Go version a CLI was built with, the TLS library a tool links against, and the OpenSSH and VPN client versions. Server logs can't see any of this.

## What it does and doesn't do

- It's read-only. It never installs, updates, changes or deletes anything. It only prints commands for you to run.
- It runs the tools it checks only to print their versions (`ssh -V`, `openssl version`, `tsh version --client`, and similar). It reads Go binaries' versions from their build information without running them.
- No results leave the machine. The only network request it makes is a GET to the Teleport cluster's public ping endpoint (`https://teleport.giantswarm.io/webapi/ping`) to read the cluster's version. The request carries nothing about the machine. Like every devctl command, it also runs devctl's version check, which reads the latest devctl release from GitHub.
- devctl refuses to run while it's outdated (exit 7, `devctl version update`), so the manifest the checks follow can't go stale on a laptop.

## The checks

| Check | What it checks | Fails when |
| --- | --- | --- |
| `go-binary/<tool>` | Every copy of each CLI on `PATH`, in `PATH` order. Each copy's Go version comes from its build information (`debug/buildinfo`). | The first copy (the one that runs) was built with Go older than 1.24, or its default `GODEBUG` sets `tlsmlkem=0` (a main module whose `go` line predates 1.24). An older version than the manifest's minimum (flux 2.7), a shadowed copy without hybrid key exchange, or a first copy that isn't a Go binary is a warning. |
| `openssh` | `ssh -V` of the `ssh` first on `PATH`. | It's older than OpenSSH 10.4. |
| `openssh-kex` | `ssh -Q kex`, and `ssh -G github.com` for a `KexAlgorithms` override. | `mlkem768x25519-sha256` isn't supported, or the configuration for github.com drops it. |
| `openssl` | `openssl version` of the copy first on `PATH`. | It's LibreSSL, or OpenSSL older than 3.5. |
| `curl` | The default TLS backend in `curl -V`. | Never fails. It warns when the backend isn't OpenSSL 3.5 or newer, BoringSSL or AWS-LC. |
| `git-https` | macOS only: the libcurl that git's `git-remote-https` links. | Never fails. It warns when that's the system libcurl (LibreSSL) and suggests SSH remotes. |
| `teleport` | `tsh`'s version against the cluster's `server_version`. | `tsh`'s major and minor version are behind the cluster's. Ahead of the cluster is a warning, and so is a cluster that can't be reached. |
| `vpn` | macOS: the Tunnelblick version, its default OpenVPN build and every connection's OpenVPN version setting. Linux: the OpenSSL in `openvpn --version`. | Tunnelblick is older than 10.0.3, or an OpenVPN build in use links OpenSSL older than 3.5. |
| `cloud-cli/<tool>` | Best effort: the OpenSSL of the Python that `aws` and `az` run, found through their wrapper script. A CLI that bundles Python in a binary is skipped. | That OpenSSL is older than 3.5. |
| `ssh-keys` | For information only: the key types in `~/.ssh/*.pub` and in the agent (`ssh-add -L`). | Never fails. RSA keys under 3072 bits and DSA keys are a warning. Ed25519 and ECDSA keys are reported but not flagged, because GitHub doesn't accept post-quantum keys yet. Certificates, such as Teleport's, are reported but not flagged. |

A check is `skipped` when the tool isn't installed or the check doesn't apply on this OS.

The minimums, the list of CLIs and the fix commands are in the manifest [`pkg/workstation/manifest.yaml`](../pkg/workstation/manifest.yaml). It's embedded in devctl, so a new minimum needs only a manifest change and a release.

## Exit codes

| Code | Meaning |
| --- | --- |
| 0 | No check failed. Warnings are allowed. |
| 1 | At least one check failed. |
| 7 | A wrong call, for example an unknown `--output`, or an outdated devctl. The reason says which; for the latter, run `devctl version update`. |

## Output

By default the command prints a table with one row per check (check, status, what was found). Below it, each check that warns or fails gets its notes and the fix, and the last line gives the counts:

```nohighlight
CHECK                     STATUS   FOUND
go-binary/flux            fail     /usr/local/bin/flux: go1.23.6, version 2.5.1 (1 more on PATH)
teleport                  fail     /usr/local/bin/tsh: tsh 18.6.1, cluster 18.11.13
…

go-binary/flux (fail)
  /usr/local/bin/flux: built with go1.23.6, older than Go 1.24, so it offers no hybrid key exchange
  /usr/local/bin/flux: version 2.5.1 is older than the required 2.7.0
  /opt/homebrew/bin/flux is newer and runs once /usr/local/bin/flux is removed
  fix: sudo rm /usr/local/bin/flux

teleport (fail)
  tsh is behind the cluster: its major and minor version must match the cluster's
  fix: tsh update

17 ok, 3 warn, 2 fail, 3 skipped
```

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
      "found": "/usr/local/bin/flux: go1.23.6, version 2.5.1 (1 more on PATH)",
      "notes": ["/usr/local/bin/flux: built with go1.23.6, older than Go 1.24, so it offers no hybrid key exchange"],
      "fix": "sudo rm /usr/local/bin/flux",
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
| `checks[].kind` | One of `go-binary`, `openssh`, `openssh-kex`, `openssl`, `curl`, `git-https`, `teleport`, `vpn`, `cloud-cli` and `ssh-keys`. |
| `checks[].status` | `ok`, `warn`, `fail` or `skipped`. |
| `checks[].found` | What was found, in one line. |
| `checks[].notes` | Further findings, one sentence each. Always a list, possibly empty. |
| `checks[].fix` | The command, or the steps, for this OS. Empty when the status is `ok` or `skipped`. When there's no command for this OS, it starts with `see ` and gives a URL. |
| `checks[].copies[]` | `go-binary` only. Each entry is one copy on `PATH`: `path`, `target` (where a symlink resolves to), `goVersion`, `version`, `hybridKex`, `shadowed` (an earlier copy runs instead) and `error` (why the build information couldn't be read, for example because the copy isn't a Go binary). |
| `checks[].keys[]` | `ssh-keys` only. Each entry is one public key: `source` (the `.pub` file, or `agent`), `type`, `bits` (RSA), `fingerprint` (SHA256), `certificate` and `weak`. Key comments aren't included. |
