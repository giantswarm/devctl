# GitHub Apps with the `app` commands

The GitHub Apps of the giantswarm organisation are declared in
[giantswarm/github](https://github.com/giantswarm/github), one directory
`apps/<name>` each:

- `manifest.json` is the App's manifest, the document GitHub's
  [manifest flow](https://docs.github.com/en/apps/sharing-github-apps/registering-a-github-app-from-a-manifest)
  takes: name, permissions, events, callback URLs.
- `installation.json` is its installation on the organisation:
  `{"repositories": "all"}`, which includes repositories created later, or
  `{"repositories": ["<name>", …]}`.

A merged declaration is not an App yet. A person creates it with
`devctl app create`, on their own laptop: GitHub's pages open in their browser,
and the App's credentials go into their 1Password vault from devctl's own
process. Nobody creates a declared App by hand in GitHub's settings, and nobody
copies a credential from a web page.

No credential is printed, logged, written to a file or put on the clipboard.
The commands' output is the App's ids, its slug, the installation and the names
of the item's fields.

## Before you start

- **An owner of the giantswarm organisation,** or one of its GitHub App
  managers. GitHub asks them for both clicks: creating the App in the
  organisation's settings and installing it.
- **GitHub.** devctl reads the declaration with the devctl GitHub App login
  (`devctl auth login`). A token in `$DEVCTL_GITHUB_TOKEN`, `$GITHUB_TOKEN` or
  `$OPSCTL_GITHUB_TOKEN`, or in the variable `--github-token-envvar` names,
  overrides it.
- **1Password.** The [1Password CLI](https://developer.1password.com/docs/cli/get-started/)
  `op` is installed and signed in, through the desktop app's integration
  (Settings, Developer, *Integrate with 1Password CLI*) or `op signin`.
  `$OP_ACCOUNT` chooses among several accounts. `op whoami` says whether it is
  signed in.
- **The vault.** `--vault` names the vault that holds the Apps' items. The item
  of an App is titled with its name.

## `devctl app create`

```nohighlight
devctl app create giantswarm-example --vault Engineering
```

1. devctl reads `apps/giantswarm-example/manifest.json` and `installation.json`
   from giantswarm/github's default branch, checks that GitHub knows no App of
   that name and that the vault holds no item of it, and reads the ids of the
   organisation and of the declared repositories.
2. Your browser opens a page on a loopback listener (`http://127.0.0.1:<port>/`)
   that posts the manifest to the organisation's page for a new App. **Click
   "Create GitHub App" there.**
3. GitHub redirects back to the listener with a one-time code. devctl checks
   the redirect's state and converts the code in its own process
   (`POST /app-manifests/<code>/conversions`).
4. devctl writes the answer into the item `giantswarm-example` in one write,
   through `op` (the item goes to `op` on its stdin, never on its command line).
5. The browser goes on to the App's installation page, with the organisation
   and the declared repositories preselected. **Click "Install" there.**
6. devctl records `installation-id` in the same item and checks the
   installation against `installation.json`, as `devctl app installation`
   does.

Each click is waited for up to `--timeout` (10 minutes).

The item holds:

| Field | Kind | Value |
|-------|------|-------|
| `app-id` | text | the App's id |
| `client-id` | text | the App's client id |
| `slug` | text | the App's slug, its name in URLs |
| `client-secret` | concealed | the App's client secret |
| `private-key` | concealed | the App's private key (PEM), which signs its installation tokens |
| `webhook-secret` | concealed | only when the App has an active webhook |
| `installation-id` | text | written once the App is installed |
| `password` | concealed | repeats `client-secret`: a 1Password Password item needs one |

Its notes say where the App was declared, at which commit.

### Refusals and recovery

Refused before any click, with nothing written:

- an App not declared on the default branch, or a malformed or missing
  `installation.json`,
- an App GitHub already knows by the name,
- an item of the name in the vault,
- a declared repository the organisation lacks.

Refused after the Create click, with nothing written:

- a redirect whose state is not this run's,
- no redirect within `--timeout`. Where GitHub's page answered
  *Name is already taken*, an App of that name exists that your token cannot
  see, under the organisation's or your own settings.

If the Install click does not come within `--timeout`, the item keeps the
credentials. Finish with `devctl app installation`, which opens the
installation page again. Don't run `create` again: it would refuse the App
that now exists, and no second App is ever created.

If the vault refuses the write, the App exists without its credentials
anywhere: delete it on its settings page (*Advanced*, *Delete GitHub App*), as
the error says, and run again.

## `devctl app installation`

```nohighlight
devctl app installation giantswarm-example --vault Engineering
```

Makes the App's installation on the organisation match `installation.json`.
devctl acts as the App itself, with the private key from the item, which `op`
reads into devctl's own process.

| The installation | What happens |
|------------------|--------------|
| none yet | The App's installation page opens with the organisation and the declared repositories preselected. Click "Install". |
| its id differs from the item's `installation-id`, or the item lacks it | The item's `installation-id` is written. |
| all repositories, a list declared, or the other way around | GitHub's API cannot switch this. The installation's settings page opens. Select what devctl names, click Save, and devctl continues. |
| selected repositories, a list declared | Each missing repository is added, then each other one removed, and the selection is read back. |
| suspended | Refused: lift the suspension on its settings page first. |

GitHub changes an installation's repositories only for a classic token with
the `repo` scope of an admin of those repositories. The devctl App login is not
one, so a run that adds or removes repositories needs your `gh` login's token:

```nohighlight
GITHUB_TOKEN="$(gh auth token)" devctl app installation giantswarm-example --vault Engineering
```

## What the commands don't do

- **Put a credential into a consumer's Secret.** That stays a pipeline you run
  from the item, with the 1Password CLI piped into a SOPS-encrypted manifest,
  documented next to the App process in giantswarm/github.
- **Change an App's permissions, events or callback URLs.** GitHub has no API
  for that: the organisation owner applies a changed manifest in the App's
  settings and accepts the change on the installation.
- **Settings a manifest cannot carry,** such as *Enable Device Flow* or
  *Expire user authorization tokens*: the organisation owner switches them on
  in the App's settings.
