package githubapp

import (
	"bytes"
	"context"
	"errors"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"
)

const appName = "giantswarm-example"

func manifest(extra map[string]any) map[string]any {
	m := map[string]any{
		"name":                appName,
		"url":                 "https://github.com/giantswarm/example",
		"public":              false,
		"default_permissions": map[string]any{"metadata": "read", "contents": "read"},
	}
	for k, v := range extra {
		m[k] = v
	}
	return m
}

// assertNoSecret fails when any output carries a credential or the code.
func assertNoSecret(t *testing.T, outputs ...string) {
	t.Helper()
	_, pemText := appKey(t)
	pemLine := strings.Split(pemText, "\n")[1]
	for _, out := range outputs {
		for _, secret := range []string{clientSecret, webhookSecret, fakeCode, pemLine} {
			if strings.Contains(out, secret) {
				t.Errorf("output carries a secret %q:\n%s", secret[:8], out)
			}
		}
	}
}

func TestCreate(t *testing.T) {
	gh := newFakeGitHub(t)
	gh.declare(appName, manifest(map[string]any{"hook_attributes": map[string]any{"url": "https://example.com/hook"}}), `{"repositories": ["repo-b", "repo-a"]}`)
	vault := newFakeVault()
	var progress bytes.Buffer

	res, err := gh.env(vault, &progress).Create(context.Background(), appName)
	if err != nil {
		t.Fatalf("Create: %v\n%s", err, progress.String())
	}

	a := gh.known[appName]
	if a == nil {
		t.Fatal("no App was created")
	}
	if got := a.Manifest["redirect_url"].(string); !strings.HasPrefix(got, "http://127.0.0.1:") || !strings.HasSuffix(got, callbackPath) {
		t.Errorf("the manifest's redirect_url is %q, want the loopback callback", got)
	}
	if a.Manifest["url"] != "https://github.com/giantswarm/example" {
		t.Errorf("the manifest lost its declared fields: %v", a.Manifest)
	}
	_, pemText := appKey(t)
	want := map[string]string{
		FieldAppID:          strconv.FormatInt(a.ID, 10),
		FieldClientID:       "Iv1." + appName,
		FieldSlug:           appName,
		FieldClientSecret:   clientSecret,
		FieldPrivateKey:     pemText,
		FieldWebhookSecret:  webhookSecret,
		FieldInstallationID: strconv.FormatInt(a.ID*10, 10),
	}
	for label, value := range want {
		if got := vault.field(appName, label); got != value {
			t.Errorf("item field %s = %q, want %q", label, got, value)
		}
	}
	for _, label := range []string{FieldClientSecret, FieldPrivateKey, FieldWebhookSecret} {
		if !vault.items[appName].fields[label].Secret {
			t.Errorf("item field %s is not concealed", label)
		}
	}
	if vault.creates != 1 {
		t.Errorf("the vault was written with %d creates, want one write", vault.creates)
	}
	if !strings.Contains(vault.items[appName].notes, "giantswarm/github@0123456789ab:apps/giantswarm-example/manifest.json") {
		t.Errorf("the item's note does not say where the App was declared: %q", vault.items[appName].notes)
	}
	if got := gh.installQuery.Get("suggested_target_id"); got != strconv.Itoa(fakeOrgID) {
		t.Errorf("the installation page preselects the target %q, want the organisation", got)
	}
	if got := gh.installQuery["repository_ids[]"]; !slices.Equal(got, []string{"11", "12"}) {
		t.Errorf("the installation page preselects the repositories %v, want repo-a's and repo-b's", got)
	}
	if res.Installation == nil || res.Installation.Selection != selectionSelected || !slices.Equal(res.Installation.Repositories, []string{"repo-a", "repo-b"}) {
		t.Errorf("the installation is %+v, want repo-a and repo-b", res.Installation)
	}
	if len(res.Installation.Added)+len(res.Installation.Removed) != 0 {
		t.Errorf("the installation was changed after the Install click: %+v", res.Installation)
	}
	if gh.revoked == 0 {
		t.Error("the installation token was not revoked")
	}
	text := res.Text()
	for _, s := range []string{"App giantswarm-example (id 901", "1Password item Engineering/giantswarm-example: app-id, client-id, slug, client-secret, private-key, webhook-secret, installation-id", "2 selected repositories (repo-a, repo-b)"} {
		if !strings.Contains(text, s) {
			t.Errorf("the result lacks %q:\n%s", s, text)
		}
	}
	assertNoSecret(t, text, progress.String())
}

func TestCreateWithoutWebhook(t *testing.T) {
	gh := newFakeGitHub(t)
	gh.declare(appName, manifest(map[string]any{"hook_attributes": map[string]any{"url": "https://example.com", "active": false}}), `{"repositories": "all"}`)
	vault := newFakeVault()

	res, err := gh.env(vault, nil).Create(context.Background(), appName)
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := vault.items[appName].fields[FieldWebhookSecret]; ok {
		t.Error("the item holds a webhook secret for a webhook the manifest switches off")
	}
	if gh.installQuery.Has("repository_ids[]") {
		t.Errorf("an installation on all repositories preselects some: %v", gh.installQuery)
	}
	if res.Installation.Selection != selectionAll {
		t.Errorf("the installation is %+v, want all repositories", res.Installation)
	}
}

// TestCreateRefusals are the refusals before any click: nothing opened,
// nothing created, nothing written.
func TestCreateRefusals(t *testing.T) {
	tests := []struct {
		name  string
		setup func(gh *fakeGitHub, vault *fakeVault)
		want  string
	}{
		{
			name:  "undeclared",
			setup: func(*fakeGitHub, *fakeVault) {},
			want:  "App giantswarm-example is not declared",
		},
		{
			name: "another name in the manifest",
			setup: func(gh *fakeGitHub, _ *fakeVault) {
				gh.declare(appName, manifest(map[string]any{"name": "giantswarm-other"}), `{"repositories": "all"}`)
			},
			want: `names the App "giantswarm-other"`,
		},
		{
			name: "no installation file",
			setup: func(gh *fakeGitHub, _ *fakeVault) {
				gh.declare(appName, manifest(nil), "")
			},
			want: "declares no installation",
		},
		{
			name: "malformed installation file",
			setup: func(gh *fakeGitHub, _ *fakeVault) {
				gh.declare(appName, manifest(nil), `{"repositories": "some"}`)
			},
			want: `"repositories" is "all" or a list of names`,
		},
		{
			name: "known to GitHub",
			setup: func(gh *fakeGitHub, _ *fakeVault) {
				gh.declare(appName, manifest(nil), `{"repositories": "all"}`)
				gh.known[appName] = &fakeApp{ID: 7, Slug: appName}
			},
			want: "GitHub knows an App giantswarm-example already (id 7",
		},
		{
			name: "an item in the vault",
			setup: func(gh *fakeGitHub, vault *fakeVault) {
				gh.declare(appName, manifest(nil), `{"repositories": "all"}`)
				vault.items[appName] = &fakeItem{id: "old", fields: map[string]Field{}}
			},
			want: "holds an item giantswarm-example already",
		},
		{
			name: "a repository the organisation lacks",
			setup: func(gh *fakeGitHub, _ *fakeVault) {
				gh.declare(appName, manifest(nil), `{"repositories": ["repo-a", "repo-z"]}`)
			},
			want: "declares the repository repo-z, which giantswarm lacks",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			gh := newFakeGitHub(t)
			vault := newFakeVault()
			tt.setup(gh, vault)

			res, err := gh.env(vault, nil).Create(context.Background(), appName)
			if !IsRefused(err) || !strings.Contains(err.Error(), tt.want) {
				t.Fatalf("Create = %v, want a refusal with %q", err, tt.want)
			}
			if res != nil || len(gh.opened) != 0 || vault.creates != 0 || gh.conversions != 0 {
				t.Errorf("a refusal acted: result %v, opened %v, %d vault writes, %d conversions", res, gh.opened, vault.creates, gh.conversions)
			}
		})
	}
}

func TestCreateRefusesAnotherState(t *testing.T) {
	gh := newFakeGitHub(t)
	gh.declare(appName, manifest(nil), `{"repositories": "all"}`)
	gh.redirectState = "not-this-run"
	vault := newFakeVault()

	_, err := gh.env(vault, nil).Create(context.Background(), appName)
	if !IsRefused(err) || !strings.Contains(err.Error(), "another state than this run's") {
		t.Fatalf("Create = %v, want the state refused", err)
	}
	if vault.creates != 0 || gh.conversions != 0 {
		t.Errorf("a refused redirect was converted (%d) or written (%d)", gh.conversions, vault.creates)
	}
}

func TestCreateWithoutCreateClick(t *testing.T) {
	gh := newFakeGitHub(t)
	gh.declare(appName, manifest(nil), `{"repositories": "all"}`)
	gh.clickCreate = false
	vault := newFakeVault()
	env := gh.env(vault, nil)
	env.Timeout = 100 * time.Millisecond

	_, err := env.Create(context.Background(), appName)
	if !IsRefused(err) || !strings.Contains(err.Error(), "the Create click did not come; nothing written") || !strings.Contains(err.Error(), "Name is already taken") {
		t.Fatalf("Create = %v, want the Create timeout", err)
	}
	if vault.creates != 0 {
		t.Error("the vault was written without a Create click")
	}
}

// TestCreateWithoutInstallClick is the recovery: the credentials stay in
// the item, and app installation finishes the installation with the same
// App.
func TestCreateWithoutInstallClick(t *testing.T) {
	gh := newFakeGitHub(t)
	gh.declare(appName, manifest(nil), `{"repositories": ["repo-a"]}`)
	gh.clickInstall = false
	vault := newFakeVault()
	env := gh.env(vault, nil)
	env.Timeout = 200 * time.Millisecond

	res, err := env.Create(context.Background(), appName)
	if err == nil || !strings.Contains(err.Error(), "devctl app installation giantswarm-example --vault Engineering") {
		t.Fatalf("Create = %v, want the Install timeout naming app installation", err)
	}
	if res == nil || res.AppID == 0 || vault.field(appName, FieldClientSecret) != clientSecret {
		t.Fatalf("the credentials are not kept after the Install timeout: %+v", res)
	}
	if vault.field(appName, FieldInstallationID) != "" {
		t.Error("an installation id was recorded without an installation")
	}

	gh.clickInstall = true
	env.Timeout = 5 * time.Second
	var progress bytes.Buffer
	env.Progress = &progress
	inst, err := env.Install(context.Background(), appName)
	if err != nil {
		t.Fatalf("Install: %v", err)
	}
	if len(gh.known) != 1 || gh.conversions != 1 {
		t.Errorf("the recovery created another App: %d known, %d conversions", len(gh.known), gh.conversions)
	}
	if got := vault.field(appName, FieldInstallationID); got != strconv.FormatInt(inst.ID, 10) || inst.Recorded != "Engineering/"+appName {
		t.Errorf("installation-id = %q, recorded %q; want %d", got, inst.Recorded, inst.ID)
	}
	if !slices.Equal(inst.Repositories, []string{"repo-a"}) {
		t.Errorf("the installation reaches %v, want repo-a", inst.Repositories)
	}
	assertNoSecret(t, progress.String(), inst.Text())
}

func TestCreateVaultWriteFails(t *testing.T) {
	gh := newFakeGitHub(t)
	gh.declare(appName, manifest(nil), `{"repositories": "all"}`)
	vault := newFakeVault()
	vault.createErr = errors.New("op item create: vault is read-only")

	_, err := gh.env(vault, nil).Create(context.Background(), appName)
	if err == nil || !strings.Contains(err.Error(), "its credentials are stored nowhere") || !strings.Contains(err.Error(), "/organizations/giantswarm/settings/apps/giantswarm-example/advanced") {
		t.Fatalf("Create = %v, want the App named for deletion", err)
	}
	if len(gh.installQuery) != 0 {
		t.Error("the browser went on to the installation page without stored credentials")
	}
	assertNoSecret(t, err.Error())
}

// installed is an App created and installed before the test: on GitHub,
// with its item in the vault.
func installed(t *testing.T, gh *fakeGitHub, vault *fakeVault, in *fakeInstall) *fakeApp {
	t.Helper()
	_, pemText := appKey(t)
	a := &fakeApp{ID: 500, Slug: appName, Name: appName}
	gh.known[appName] = a
	if in != nil {
		gh.install[a.ID] = in
	}
	vault.items[appName] = &fakeItem{id: "item-1", fields: map[string]Field{
		FieldAppID:      {Label: FieldAppID, Value: "500"},
		FieldPrivateKey: {Label: FieldPrivateKey, Value: pemText, Secret: true},
	}}
	return a
}

func TestInstallAddsAndRemoves(t *testing.T) {
	gh := newFakeGitHub(t)
	gh.declare(appName, manifest(nil), `{"repositories": ["repo-a", "repo-b"]}`)
	vault := newFakeVault()
	installed(t, gh, vault, &fakeInstall{ID: 77, Selection: selectionSelected, Repos: []string{"repo-a", "repo-c"}})

	res, err := gh.env(vault, nil).Install(context.Background(), appName)
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(res.Added, []string{"repo-b"}) || !slices.Equal(res.Removed, []string{"repo-c"}) || !slices.Equal(res.Repositories, []string{"repo-a", "repo-b"}) {
		t.Errorf("Install = %+v, want repo-b added, repo-c removed", res)
	}
	if vault.field(appName, FieldInstallationID) != "77" || res.Recorded == "" {
		t.Errorf("installation-id is %q, want 77 recorded", vault.field(appName, FieldInstallationID))
	}
	if len(gh.opened) != 0 {
		t.Errorf("a page opened for changes the API makes: %v", gh.opened)
	}

	// a second run finds it as declared and writes nothing
	res, err = gh.env(vault, nil).Install(context.Background(), appName)
	if err != nil || len(res.Added)+len(res.Removed) != 0 || res.Recorded != "" {
		t.Errorf("a second Install = %+v, %v; want nothing changed", res, err)
	}
}

func TestInstallSwitchesSelection(t *testing.T) {
	tests := []struct {
		name     string
		declared string
		have     *fakeInstall
		saveTo   string
		want     []string
	}{
		{name: "to a list", declared: `{"repositories": ["repo-a", "repo-b"]}`, have: &fakeInstall{ID: 77, Selection: selectionAll}, saveTo: selectionSelected, want: []string{"repo-a", "repo-b"}},
		{name: "to all", declared: `{"repositories": "all"}`, have: &fakeInstall{ID: 77, Selection: selectionSelected, Repos: []string{"repo-a"}}, saveTo: selectionAll},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			gh := newFakeGitHub(t)
			gh.declare(appName, manifest(nil), tt.declared)
			gh.saveTo = tt.saveTo
			vault := newFakeVault()
			installed(t, gh, vault, tt.have)

			res, err := gh.env(vault, nil).Install(context.Background(), appName)
			if err != nil {
				t.Fatal(err)
			}
			if len(gh.opened) != 1 || !strings.HasSuffix(gh.opened[0], "/organizations/giantswarm/settings/installations/77") {
				t.Errorf("opened %v, want the installation's settings page", gh.opened)
			}
			if res.Selection != tt.saveTo || !slices.Equal(res.Repositories, tt.want) {
				t.Errorf("Install = %+v, want %s %v", res, tt.saveTo, tt.want)
			}
		})
	}
}

func TestInstallRefusals(t *testing.T) {
	tests := []struct {
		name  string
		setup func(gh *fakeGitHub, vault *fakeVault)
		want  string
	}{
		{
			name:  "no item",
			setup: func(*fakeGitHub, *fakeVault) {},
			want:  "holds no item giantswarm-example: `devctl app create giantswarm-example --vault Engineering`",
		},
		{
			name: "suspended",
			setup: func(gh *fakeGitHub, vault *fakeVault) {
				installed(t, gh, vault, &fakeInstall{ID: 77, Selection: selectionAll, Suspended: true})
			},
			want: "is suspended since 2026-11-01T00:00:00Z",
		},
		{
			name: "an item without its app-id",
			setup: func(gh *fakeGitHub, vault *fakeVault) {
				installed(t, gh, vault, nil)
				delete(vault.items[appName].fields, FieldAppID)
			},
			want: "has no text field app-id",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			gh := newFakeGitHub(t)
			gh.declare(appName, manifest(nil), `{"repositories": "all"}`)
			vault := newFakeVault()
			tt.setup(gh, vault)

			_, err := gh.env(vault, nil).Install(context.Background(), appName)
			if !IsRefused(err) || !strings.Contains(err.Error(), tt.want) {
				t.Fatalf("Install = %v, want a refusal with %q", err, tt.want)
			}
		})
	}
}

func TestInstallNamesTheTokenGitHubTakes(t *testing.T) {
	gh := newFakeGitHub(t)
	gh.declare(appName, manifest(nil), `{"repositories": ["repo-a", "repo-b"]}`)
	gh.userChanges = false
	vault := newFakeVault()
	installed(t, gh, vault, &fakeInstall{ID: 77, Selection: selectionSelected, Repos: []string{"repo-a"}})

	_, err := gh.env(vault, nil).Install(context.Background(), appName)
	if err == nil || !strings.Contains(err.Error(), `GITHUB_TOKEN="$(gh auth token)" devctl app installation giantswarm-example --vault Engineering`) {
		t.Fatalf("Install = %v, want the token GitHub takes named", err)
	}
}

func TestInstallOpensTheInstallationPage(t *testing.T) {
	gh := newFakeGitHub(t)
	gh.declare(appName, manifest(nil), `{"repositories": ["repo-c"]}`)
	vault := newFakeVault()
	installed(t, gh, vault, nil)

	res, err := gh.env(vault, nil).Install(context.Background(), appName)
	if err != nil {
		t.Fatal(err)
	}
	if len(gh.opened) != 1 || !strings.Contains(gh.opened[0], "/apps/giantswarm-example/installations/new/permissions?") {
		t.Errorf("opened %v, want the App's installation page", gh.opened)
	}
	if res.ID != 5000 || !slices.Equal(res.Repositories, []string{"repo-c"}) || vault.field(appName, FieldInstallationID) != "5000" {
		t.Errorf("Install = %+v, want installation 5000 on repo-c recorded", res)
	}
}
