package githubapp

import (
	"context"
	"crypto/rsa"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/google/go-github/v93/github"
)

const (
	defaultAPI  = "https://api.github.com/"
	defaultWeb  = "https://github.com/"
	defaultPoll = 3 * time.Second
	// maxPreselected is the most repositories GitHub's installation page
	// preselects.
	maxPreselected = 100

	selectionAll      = "all"
	selectionSelected = "selected"
)

// Env is what the commands act with: the person's GitHub token, browser and
// 1Password vault.
type Env struct {
	// GitHub is the client with the person's token: the declaration, the
	// ids the installation page preselects, and the changes of an
	// installation's repositories.
	GitHub *github.Client
	// HTTP sends the conversion and the requests made as the App; nil is
	// http.DefaultClient.
	HTTP *http.Client
	// API and Web are GitHub's API and web site, with a trailing slash;
	// empty is https://api.github.com/ and https://github.com/.
	API, Web string
	Vault    Vault
	// Open opens a URL in the person's browser.
	Open func(url string) error
	// Progress is told each step, for the person.
	Progress io.Writer
	// Timeout bounds the wait for each of the person's clicks.
	Timeout time.Duration
	// Poll is how often an installation is read while waiting; 0 is 3s.
	Poll time.Duration
}

// Created is what Create made: the App, its item and its installation.
type Created struct {
	Slug     string
	AppID    int64
	ClientID string
	URL      string
	// Item is the 1Password item, <vault>/<title>, and Fields the labels
	// written into it.
	Item   string
	Fields []string
	// Installation is the App's installation, nil until it exists.
	Installation *Installed
}

// Text is the result for the person's terminal: ids and labels, no value.
func (c *Created) Text() string {
	s := fmt.Sprintf("App %s (id %d, client id %s): %s\n1Password item %s: %s\n", c.Slug, c.AppID, c.ClientID, c.URL, c.Item, strings.Join(c.Fields, ", "))
	if c.Installation != nil {
		s += c.Installation.Text()
	}
	return s
}

// Installed is an App's installation as Install, or Create, left it.
type Installed struct {
	App   string
	AppID int64
	ID    int64
	Org   string
	// Selection is GitHub's repository selection: all or selected.
	Selection string
	// Repositories are the selected ones' names.
	Repositories []string
	Added        []string
	Removed      []string
	// Recorded is set when the item's installation-id was written.
	Recorded string
}

// Text is the installation for the person's terminal.
func (i *Installed) Text() string {
	reach := "all repositories"
	if i.Selection == selectionSelected {
		reach = fmt.Sprintf("%d selected repositories (%s)", len(i.Repositories), strings.Join(i.Repositories, ", "))
	}
	s := fmt.Sprintf("installation %d of %s on %s: %s\n", i.ID, i.App, i.Org, reach)
	if len(i.Added) > 0 {
		s += "added " + strings.Join(i.Added, ", ") + "\n"
	}
	if len(i.Removed) > 0 {
		s += "removed " + strings.Join(i.Removed, ", ") + "\n"
	}
	if i.Recorded != "" {
		s += "recorded " + FieldInstallationID + " in " + i.Recorded + "\n"
	}
	return s
}

// Create creates the App name that giantswarm/github declares, through
// GitHub's manifest flow, writes its credentials into the vault item name
// in one write, and waits for its installation, which it records in the
// same item and makes match the declaration.
//
// Refused before any click, nothing written: an App not declared on the
// default branch, one GitHub knows by its name already, a vault item of its
// name, a declared repository the organisation lacks. Refused after the
// Create click, nothing written: a redirect whose state is not this run's,
// and no redirect within the timeout. An Install click that does not come
// leaves the credentials in the item and answers how to finish.
func (e *Env) Create(ctx context.Context, name string) (*Created, error) {
	d, err := ReadDeclaration(ctx, e.GitHub, name)
	if err != nil {
		return nil, err
	}
	slug := Slug(d.Name)
	known, _, err := e.GitHub.Apps.Get(ctx, slug)
	switch {
	case err == nil:
		return nil, refusal("GitHub knows an App %s already (id %d, owned by %s): %s; nothing written. `devctl app installation %s --vault %s` applies its installation",
			slug, known.GetID(), known.GetOwner().GetLogin(), known.GetHTMLURL(), d.Name, e.Vault.Name())
	case !isNotFound(err):
		return nil, fmt.Errorf("asking GitHub whether it knows the App %s: %w", slug, err)
	}
	item, err := e.Vault.Find(ctx, d.Name)
	if err != nil {
		return nil, fmt.Errorf("reading the 1Password vault %s: %w", e.Vault.Name(), err)
	}
	if item != nil {
		return nil, refusal("the 1Password vault %s holds an item %s already, which may hold an App's credentials: nothing written. Remove or rename it if it is stale, then run again", e.Vault.Name(), d.Name)
	}
	target, err := e.target(ctx, d)
	if err != nil {
		return nil, err
	}

	f, err := startFlow(e.web(), d)
	if err != nil {
		return nil, err
	}
	defer f.stop()
	e.say("App %s, declared in %s, to be installed on %s of %s", d.Name, d.Source, d.Selection(), d.Org)
	e.say("opening %s/ in the browser: it submits the manifest to GitHub. Click \"Create GitHub App\" there; waiting up to %s", f.local, e.Timeout)
	e.open(f.local + "/")
	code, err := f.await(ctx, e.Timeout, func() error {
		return refusal(`no redirect from GitHub within %s: the Create click did not come; nothing written. Where GitHub's page answered "Name is already taken", an App of that name exists that your token cannot see: under %sorganizations/%s/settings/apps or your own %ssettings/apps`,
			e.Timeout, e.web(), d.Org, e.web())
	})
	if err != nil {
		// a redirect after the wait ended is answered, not held
		f.finish("", err)
		return nil, err
	}

	e.say("GitHub redirected with the App's code: converting it and writing the 1Password item %s/%s", e.Vault.Name(), d.Name)
	creds, err := convert(ctx, e.httpClient(), e.api(), code)
	if err != nil {
		f.finish("", err)
		return nil, fmt.Errorf("%w: nothing written. If %sorganizations/%s/settings/apps lists the App %s, delete it there (Advanced, Delete GitHub App) and run again", err, e.web(), d.Org, slug)
	}
	if hookInactive(d.Manifest) {
		// GitHub can answer a secret for a webhook the manifest switches off
		creds.WebhookSecret = nil
	}
	fields := creds.fields()
	notes := fmt.Sprintf("The GitHub App %s (%s), created with devctl app create from %s.", creds.Slug, creds.HTMLURL, d.Source)
	if err := e.Vault.Create(ctx, d.Name, notes, fields); err != nil {
		f.finish("", err)
		return nil, fmt.Errorf("the App %s exists at %s and its credentials are stored nowhere (writing the 1Password item %s/%s: %w): delete it on %sorganizations/%s/settings/apps/%s/advanced (Delete GitHub App) and run again",
			creds.Slug, creds.HTMLURL, e.Vault.Name(), d.Name, err, e.web(), d.Org, creds.Slug)
	}
	res := &Created{Slug: creds.Slug, AppID: creds.ID, ClientID: creds.ClientID, URL: creds.HTMLURL, Item: e.Vault.Name() + "/" + d.Name}
	for _, field := range fields {
		res.Fields = append(res.Fields, field.Label)
	}
	f.finish(e.installURL(creds.Slug, target), nil)
	e.say("created the App %s (id %d, client id %s): its credentials are in %s", creds.Slug, creds.ID, creds.ClientID, res.Item)
	e.say("the browser goes on to the App's installation page with %s preselected. Click \"Install\" there; waiting up to %s", d.Selection(), e.Timeout)

	key, err := parseKey(creds.PEM)
	if err != nil {
		return res, err
	}
	asApp, err := e.appClient(creds.ID, key)
	if err != nil {
		return res, err
	}
	inst, err := e.awaitInstallation(ctx, asApp, d.Org)
	if err != nil {
		return res, fmt.Errorf("%w; %s holds the App's credentials. Once it is installed, `devctl app installation %s --vault %s` records the installation and applies %s; it opens the installation page itself while there is none",
			err, res.Item, d.Name, e.Vault.Name(), InstallationFile)
	}
	if item, err = e.Vault.Find(ctx, d.Name); err == nil && item == nil {
		err = fmt.Errorf("the vault holds no item %s after writing it", d.Name)
	}
	if err == nil {
		err = e.Vault.SetText(ctx, item, FieldInstallationID, strconv.FormatInt(inst.GetID(), 10))
	}
	if err != nil {
		return res, fmt.Errorf("%s holds the App's credentials, not its installation id %d (%w): `devctl app installation %s --vault %s` records it", res.Item, inst.GetID(), err, d.Name, e.Vault.Name())
	}
	res.Fields = append(res.Fields, FieldInstallationID)
	res.Installation, err = e.reconcile(ctx, asApp, d, creds.Slug, inst)
	return res, err
}

// Install makes the installation of the App name match its declared
// installation.json: it opens the App's installation page while there is
// none, records the installation's id in the App's vault item, has the
// person switch between all and selected repositories on the installation's
// settings page (GitHub's API cannot), and adds and removes selected
// repositories through the API with the person's token.
func (e *Env) Install(ctx context.Context, name string) (*Installed, error) {
	d, err := ReadDeclaration(ctx, e.GitHub, name)
	if err != nil {
		return nil, err
	}
	item, err := e.Vault.Find(ctx, d.Name)
	if err != nil {
		return nil, fmt.Errorf("reading the 1Password vault %s: %w", e.Vault.Name(), err)
	}
	if item == nil {
		return nil, refusal("the 1Password vault %s holds no item %s: `devctl app create %s --vault %s` creates the App and its item", e.Vault.Name(), d.Name, d.Name, e.Vault.Name())
	}
	ref := e.Vault.Name() + "/" + d.Name
	id, err := strconv.ParseInt(item.Text[FieldAppID], 10, 64)
	if err != nil || id <= 0 {
		return nil, refusal("the 1Password item %s has no text field %s with the App's id", ref, FieldAppID)
	}
	pemText, err := e.Vault.Reveal(ctx, item, FieldPrivateKey)
	if err != nil {
		return nil, fmt.Errorf("reading %s/%s: %w", ref, FieldPrivateKey, err)
	}
	key, err := parseKey(pemText)
	if err != nil {
		return nil, fmt.Errorf("%s/%s: %w", ref, FieldPrivateKey, err)
	}
	asApp, err := e.appClient(id, key)
	if err != nil {
		return nil, err
	}
	me, _, err := asApp.Apps.Get(ctx, "")
	if err != nil {
		return nil, fmt.Errorf("reading the App %d as itself, with the private key of %s: %w", id, ref, err)
	}
	if me.GetID() != id {
		return nil, fmt.Errorf("the private key of %s signs for the App %d (%s), not %d", ref, me.GetID(), me.GetSlug(), id)
	}
	inst, err := e.installation(ctx, asApp, d.Org)
	if err != nil {
		return nil, err
	}
	if inst == nil {
		target, err := e.target(ctx, d)
		if err != nil {
			return nil, err
		}
		install := e.installURL(me.GetSlug(), target)
		e.say("the App %s is not installed on %s: opening %s with %s preselected. Click \"Install\" there; waiting up to %s", me.GetSlug(), d.Org, install, d.Selection(), e.Timeout)
		e.open(install)
		if inst, err = e.awaitInstallation(ctx, asApp, d.Org); err != nil {
			return nil, err
		}
	}
	recorded := ""
	if want := strconv.FormatInt(inst.GetID(), 10); item.Text[FieldInstallationID] != want {
		if err := e.Vault.SetText(ctx, item, FieldInstallationID, want); err != nil {
			return nil, fmt.Errorf("recording the installation id %s in %s: %w", want, ref, err)
		}
		recorded = ref
	}
	res, err := e.reconcile(ctx, asApp, d, me.GetSlug(), inst)
	if res != nil {
		res.Recorded = recorded
	}
	return res, err
}

// reconcile makes the installation inst reach the repositories d declares.
func (e *Env) reconcile(ctx context.Context, asApp *github.Client, d Declaration, slug string, inst *github.Installation) (*Installed, error) {
	res := &Installed{App: slug, AppID: inst.GetAppID(), ID: inst.GetID(), Org: d.Org, Selection: inst.GetRepositorySelection()}
	settings := fmt.Sprintf("%sorganizations/%s/settings/installations/%d", e.web(), url.PathEscape(d.Org), inst.GetID())
	if inst.SuspendedAt != nil {
		return res, refusal("the installation %d of %s is suspended since %s: lift that on %s, then run again", inst.GetID(), slug, inst.GetSuspendedAt().Format(time.RFC3339), settings)
	}
	want := selectionAll
	how := `select "All repositories"`
	if !d.All() {
		want = selectionSelected
		how = fmt.Sprintf(`select "Only select repositories" with at least one of %s`, strings.Join(d.Repositories, ", "))
	}
	if inst.GetRepositorySelection() != want {
		e.say("the installation %d reaches %s repositories, %s declares %s, and GitHub's API cannot change that: opening %s. There, %s and click Save; waiting up to %s",
			inst.GetID(), inst.GetRepositorySelection(), InstallationFile, d.Selection(), settings, how, e.Timeout)
		e.open(settings)
		var err error
		inst, err = e.await(ctx, "the installation reaching "+want+" repositories", func() (*github.Installation, error) {
			got, err := e.installation(ctx, asApp, d.Org)
			if err != nil || got == nil || got.GetRepositorySelection() != want {
				return nil, err
			}
			return got, nil
		})
		if err != nil {
			return res, err
		}
		res.Selection = want
	}
	if d.All() {
		return res, nil
	}

	have, err := e.installationRepos(ctx, asApp, inst.GetID())
	if err != nil {
		return res, err
	}
	for _, r := range d.Repositories {
		if !containsFold(have, r) {
			if err := e.change(ctx, d, inst.GetID(), r, true); err != nil {
				return res, err
			}
			res.Added = append(res.Added, r)
		}
	}
	for _, r := range have {
		if !containsFold(d.Repositories, r) {
			if err := e.change(ctx, d, inst.GetID(), r, false); err != nil {
				return res, err
			}
			res.Removed = append(res.Removed, r)
		}
	}
	res.Repositories = have
	if len(res.Added)+len(res.Removed) > 0 {
		if res.Repositories, err = e.installationRepos(ctx, asApp, inst.GetID()); err != nil {
			return res, fmt.Errorf("reading the installation's repositories back: %w", err)
		}
	}
	return res, nil
}

// change adds the repository r to the installation id, or removes it, with
// the person's token: GitHub takes these from a classic token with the repo
// scope of an admin of the repository, and from no App.
func (e *Env) change(ctx context.Context, d Declaration, id int64, r string, add bool) error {
	verb := "removing"
	if add {
		verb = "adding"
	}
	repo, _, err := e.GitHub.Repositories.Get(ctx, d.Org, r)
	if isNotFound(err) && add {
		return refusal("%s declares the repository %s, which %s lacks or your token cannot see", InstallationFile, r, d.Org)
	}
	if err != nil {
		return fmt.Errorf("%s %s: reading the repository %s/%s: %w", verb, r, d.Org, r, err)
	}
	if add {
		_, _, err = e.GitHub.Apps.AddRepository(ctx, id, repo.GetID())
	} else {
		_, err = e.GitHub.Apps.RemoveRepository(ctx, id, repo.GetID())
	}
	switch s := status(err); {
	case err == nil:
		e.say("%s %s: done", verb, r)
		return nil
	case s == http.StatusUnauthorized || s == http.StatusForbidden || s == http.StatusNotFound:
		return fmt.Errorf("%s %s: %w. GitHub changes an installation's repositories only for a classic token with the repo scope of an admin of the repository, which the devctl App login is not: GITHUB_TOKEN=\"$(gh auth token)\" devctl app installation %s --vault %s",
			verb, r, err, d.Name, e.Vault.Name())
	default:
		return fmt.Errorf("%s %s: %w", verb, r, err)
	}
}

// installationRepos are the names of the repositories the installation id
// reaches, read with an installation token, which is revoked after.
func (e *Env) installationRepos(ctx context.Context, asApp *github.Client, id int64) ([]string, error) {
	tok, _, err := asApp.Apps.CreateInstallationToken(ctx, id, nil)
	if err != nil {
		return nil, fmt.Errorf("an installation token of the installation %d: %w", id, err)
	}
	asInst, err := e.client(e.transport(), tok.GetToken())
	if err != nil {
		return nil, err
	}
	defer func() {
		revoke, cancel := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
		defer cancel()
		_, _ = asInst.Apps.RevokeInstallationToken(revoke)
	}()
	var names []string
	opts := &github.ListOptions{PerPage: 100}
	for {
		page, resp, err := asInst.Apps.ListRepos(ctx, opts)
		if err != nil {
			return nil, fmt.Errorf("the installation's repositories: %w", err)
		}
		for _, r := range page.Repositories {
			names = append(names, r.GetName())
		}
		if resp.NextPage == 0 {
			return slices.Sorted(slices.Values(names)), nil
		}
		opts.Page = resp.NextPage
	}
}

// installation is the App's installation on org, read as the App; nil when
// there is none.
func (e *Env) installation(ctx context.Context, asApp *github.Client, org string) (*github.Installation, error) {
	inst, _, err := asApp.Apps.GetOrganizationInstallation(ctx, org)
	if isNotFound(err) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("reading the App's installation on %s as the App: %w", org, err)
	}
	return inst, nil
}

// awaitInstallation waits for the person's Install click.
func (e *Env) awaitInstallation(ctx context.Context, asApp *github.Client, org string) (*github.Installation, error) {
	return e.await(ctx, "an installation on "+org+" (the Install click)", func() (*github.Installation, error) {
		return e.installation(ctx, asApp, org)
	})
}

// await reads every Poll until read answers an installation, up to the
// timeout. A failed read is retried; the last one is in the timeout's words.
func (e *Env) await(ctx context.Context, what string, read func() (*github.Installation, error)) (*github.Installation, error) {
	deadline := time.Now().Add(e.Timeout)
	poll := e.Poll
	if poll <= 0 {
		poll = defaultPoll
	}
	var last error
	for {
		inst, err := read()
		if err == nil && inst != nil {
			return inst, nil
		}
		if err != nil {
			last = err
		}
		if !time.Now().Before(deadline) {
			if last != nil {
				return nil, fmt.Errorf("no %s within %s (last read: %w)", what, e.Timeout, last)
			}
			return nil, refusal("no %s within %s", what, e.Timeout)
		}
		t := time.NewTimer(poll)
		select {
		case <-ctx.Done():
			t.Stop()
			return nil, ctx.Err()
		case <-t.C:
		}
	}
}

// installTarget is what the App's installation page preselects: the
// organisation and the declared repositories, none for all.
type installTarget struct {
	orgID   int64
	repoIDs []int64
}

// target reads the ids the installation page preselects, with the person's
// token. A declared repository the organisation lacks is a refusal.
func (e *Env) target(ctx context.Context, d Declaration) (installTarget, error) {
	if len(d.Repositories) > maxPreselected {
		return installTarget{}, refusal("%s declares %d repositories: GitHub's installation page preselects at most %d", InstallationFile, len(d.Repositories), maxPreselected)
	}
	org, _, err := e.GitHub.Organizations.Get(ctx, d.Org)
	if err != nil {
		return installTarget{}, fmt.Errorf("reading the organisation %s: %w", d.Org, err)
	}
	t := installTarget{orgID: org.GetID()}
	for _, r := range d.Repositories {
		repo, _, err := e.GitHub.Repositories.Get(ctx, d.Org, r)
		if isNotFound(err) {
			return installTarget{}, refusal("%s declares the repository %s, which %s lacks or your token cannot see; nothing written", InstallationFile, r, d.Org)
		}
		if err != nil {
			return installTarget{}, fmt.Errorf("reading the repository %s/%s: %w", d.Org, r, err)
		}
		t.repoIDs = append(t.repoIDs, repo.GetID())
	}
	return t, nil
}

// installURL is the App's installation page with t preselected.
func (e *Env) installURL(slug string, t installTarget) string {
	q := url.Values{"suggested_target_id": {strconv.FormatInt(t.orgID, 10)}}
	for _, id := range t.repoIDs {
		q.Add("repository_ids[]", strconv.FormatInt(id, 10))
	}
	return e.web() + "apps/" + url.PathEscape(slug) + "/installations/new/permissions?" + q.Encode()
}

// hookInactive reports whether the manifest switches its webhook off.
func hookInactive(manifest map[string]any) bool {
	hook, ok := manifest["hook_attributes"].(map[string]any)
	return ok && hook["active"] == false
}

func containsFold(names []string, name string) bool {
	return slices.ContainsFunc(names, func(n string) bool { return strings.EqualFold(n, name) })
}

// appClient is a GitHub client acting as the App id with key.
func (e *Env) appClient(id int64, key *rsa.PrivateKey) (*github.Client, error) {
	return e.client(&appTransport{id: id, key: key, base: e.transport()}, "")
}

// client is a GitHub client of the API sending through rt, with token when
// it is not empty.
func (e *Env) client(rt http.RoundTripper, token string) (*github.Client, error) {
	api := e.api()
	opts := []github.ClientOptionsFunc{github.WithTransport(rt), github.WithURLs(&api, &api), github.WithTimeout(e.httpClient().Timeout)}
	if token != "" {
		opts = append(opts, github.WithAuthToken(token))
	}
	return github.NewClient(opts...)
}

func (e *Env) transport() http.RoundTripper {
	if t := e.httpClient().Transport; t != nil {
		return t
	}
	return http.DefaultTransport
}

func (e *Env) httpClient() *http.Client {
	if e.HTTP != nil {
		return e.HTTP
	}
	return http.DefaultClient
}

func (e *Env) api() string { return withSlash(e.API, defaultAPI) }
func (e *Env) web() string { return withSlash(e.Web, defaultWeb) }

// withSlash is u, or fallback when empty, with one trailing slash.
func withSlash(u, fallback string) string {
	if u == "" {
		return fallback
	}
	return strings.TrimRight(u, "/") + "/"
}

// say tells the person a step, one line.
func (e *Env) say(format string, a ...any) {
	if e.Progress != nil {
		_, _ = fmt.Fprintf(e.Progress, format+"\n", a...)
	}
}

// open opens url in the person's browser, saying so when it does not open.
func (e *Env) open(url string) {
	if e.Open == nil {
		e.say("open %s in your browser", url)
		return
	}
	if err := e.Open(url); err != nil {
		e.say("the browser did not open (%v): open %s yourself", err, url)
	}
}
