package githubapp

import (
	"context"
	"crypto"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"html"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/go-github/v93/github"
)

// The fake GitHub's fixed values.
const (
	fakeSHA       = "0123456789abcdef0123456789abcdef01234567"
	fakeOrgID     = 4242
	personToken   = "person-token"
	clientSecret  = "client-secret-value-never-printed"
	webhookSecret = "webhook-secret-value-never-printed"
	fakeCode      = "one-time-code-never-printed"
)

var (
	testKeyOnce sync.Once
	testKey     *rsa.PrivateKey
	testPEM     string
)

// appKey is the private key every fake App gets, generated once.
func appKey(t *testing.T) (*rsa.PrivateKey, string) {
	t.Helper()
	testKeyOnce.Do(func() {
		k, err := rsa.GenerateKey(rand.Reader, 2048)
		if err != nil {
			panic(err)
		}
		testKey = k
		testPEM = string(pem.EncodeToMemory(&pem.Block{Type: "RSA PRIVATE KEY", Bytes: x509.MarshalPKCS1PrivateKey(k)}))
	})
	return testKey, testPEM
}

type fakeApp struct {
	ID       int64
	Slug     string
	Name     string
	Manifest map[string]any
}

type fakeInstall struct {
	ID        int64
	Selection string
	Repos     []string
	Suspended bool
}

// fakeGitHub is GitHub's API and web site for one organisation: the
// declarations repository, the Apps the manifest flow creates, and their
// installations. Its browser is the person's, clicking what the test lets
// it click.
type fakeGitHub struct {
	t   *testing.T
	api *httptest.Server
	web *httptest.Server

	mu    sync.Mutex
	files map[string]string
	repos map[string]int64
	// known are the Apps GitHub knows by slug, created ones included.
	known map[string]*fakeApp
	// codes are the conversions pending, by code.
	codes   map[string]*fakeApp
	nextID  int64
	install map[int64]*fakeInstall
	// The person's clicks: Create on the new-App page, Install on the
	// installation page, Save on the settings page (to the selection).
	clickCreate  bool
	clickInstall bool
	saveTo       string
	// redirectState replaces the state GitHub redirects with.
	redirectState string
	// userChanges are refused with 403 when false: an App login token.
	userChanges bool

	conversions  int
	revoked      int
	installQuery url.Values
	opened       []string
	browsing     sync.WaitGroup
	browseErrs   []error
}

func newFakeGitHub(t *testing.T) *fakeGitHub {
	t.Helper()
	f := &fakeGitHub{
		t:            t,
		files:        map[string]string{},
		repos:        map[string]int64{"github": 1, "repo-a": 11, "repo-b": 12, "repo-c": 13},
		known:        map[string]*fakeApp{},
		codes:        map[string]*fakeApp{},
		nextID:       900,
		install:      map[int64]*fakeInstall{},
		clickCreate:  true,
		clickInstall: true,
		userChanges:  true,
	}
	f.api = httptest.NewServer(f.apiMux())
	f.web = httptest.NewServer(f.webMux())
	t.Cleanup(func() {
		f.browsing.Wait()
		f.api.Close()
		f.web.Close()
		for _, err := range f.browseErrs {
			t.Errorf("browser: %v", err)
		}
	})
	return f
}

// declare puts the App name's manifest and installation into the
// declarations repository; an empty installation leaves the file out.
func (f *fakeGitHub) declare(name string, manifest map[string]any, installation string) {
	raw, err := json.Marshal(manifest)
	if err != nil {
		f.t.Fatal(err)
	}
	f.files["apps/"+name+"/"+ManifestFile] = string(raw)
	if installation != "" {
		f.files["apps/"+name+"/"+InstallationFile] = installation
	}
}

// env is the engine against this GitHub, with vault and the browser.
func (f *fakeGitHub) env(vault Vault, progress io.Writer) *Env {
	gh, err := github.NewClient(github.WithAuthToken(personToken), github.WithURLs(&f.api.URL, &f.api.URL))
	if err != nil {
		f.t.Fatal(err)
	}
	return &Env{
		GitHub:   gh,
		API:      f.api.URL,
		Web:      f.web.URL,
		Vault:    vault,
		Open:     f.open,
		Progress: progress,
		Timeout:  5 * time.Second,
		Poll:     10 * time.Millisecond,
	}
}

// open is the person's browser: it loads the page and makes the clicks
// the test allows, in its own goroutine, as a browser does.
func (f *fakeGitHub) open(u string) error {
	f.mu.Lock()
	f.opened = append(f.opened, u)
	f.mu.Unlock()
	f.browsing.Add(1)
	go func() {
		defer f.browsing.Done()
		if err := f.browse(u); err != nil {
			f.mu.Lock()
			f.browseErrs = append(f.browseErrs, err)
			f.mu.Unlock()
		}
	}()
	return nil
}

var (
	formAction = regexp.MustCompile(`<form method="post" action="([^"]+)">`)
	textarea   = regexp.MustCompile(`(?s)<textarea name="manifest"[^>]*>(.*)</textarea>`)
)

func (f *fakeGitHub) browse(u string) error {
	resp, err := http.Get(u) //nolint:gosec // the test's own servers
	if err != nil {
		return err
	}
	body, _ := io.ReadAll(resp.Body)
	_ = resp.Body.Close()
	if strings.HasPrefix(u, f.web.URL) {
		return nil
	}
	// devctl's loopback page: submit its form, as its script does
	action := formAction.FindSubmatch(body)
	manifest := textarea.FindSubmatch(body)
	if action == nil || manifest == nil {
		return fmt.Errorf("the loopback page has no manifest form: %s", body)
	}
	form := url.Values{"manifest": {html.UnescapeString(string(manifest[1]))}}
	resp, err = http.PostForm(html.UnescapeString(string(action[1])), form) //nolint:gosec // the test's own servers
	if err != nil {
		return err
	}
	_, _ = io.Copy(io.Discard, resp.Body)
	return resp.Body.Close()
}

func (f *fakeGitHub) webMux() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("POST /organizations/giantswarm/settings/apps/new", func(w http.ResponseWriter, r *http.Request) {
		f.mu.Lock()
		defer f.mu.Unlock()
		if !f.clickCreate {
			_, _ = io.WriteString(w, "Create GitHub App")
			return
		}
		var m map[string]any
		if err := json.Unmarshal([]byte(r.FormValue("manifest")), &m); err != nil {
			http.Error(w, "no manifest", http.StatusUnprocessableEntity)
			return
		}
		name, _ := m["name"].(string)
		redirect, _ := m["redirect_url"].(string)
		if redirect == "" {
			http.Error(w, "no redirect_url", http.StatusUnprocessableEntity)
			return
		}
		f.nextID++
		a := &fakeApp{ID: f.nextID, Slug: Slug(name), Name: name, Manifest: m}
		f.known[a.Slug] = a
		f.codes[fakeCode] = a
		state := r.URL.Query().Get("state")
		if f.redirectState != "" {
			state = f.redirectState
		}
		http.Redirect(w, r, redirect+"?"+url.Values{"code": {fakeCode}, "state": {state}}.Encode(), http.StatusFound)
	})
	mux.HandleFunc("GET /apps/{slug}/installations/new/permissions", func(w http.ResponseWriter, r *http.Request) {
		f.mu.Lock()
		defer f.mu.Unlock()
		f.installQuery = r.URL.Query()
		a := f.known[r.PathValue("slug")]
		if a == nil || !f.clickInstall {
			_, _ = io.WriteString(w, "Install")
			return
		}
		in := &fakeInstall{ID: a.ID * 10, Selection: selectionAll}
		if ids := r.URL.Query()["repository_ids[]"]; len(ids) > 0 {
			in.Selection = selectionSelected
			for name, id := range f.repos {
				if slices.Contains(ids, strconv.FormatInt(id, 10)) {
					in.Repos = append(in.Repos, name)
				}
			}
		}
		f.install[a.ID] = in
		_, _ = io.WriteString(w, "installed")
	})
	mux.HandleFunc("GET /organizations/giantswarm/settings/installations/{id}", func(w http.ResponseWriter, r *http.Request) {
		f.mu.Lock()
		defer f.mu.Unlock()
		for _, in := range f.install {
			if strconv.FormatInt(in.ID, 10) == r.PathValue("id") && f.saveTo != "" {
				in.Selection = f.saveTo
				in.Repos = nil
				if f.saveTo == selectionSelected {
					in.Repos = []string{"repo-a"}
				}
			}
		}
		_, _ = io.WriteString(w, "Save")
	})
	return mux
}

func (f *fakeGitHub) apiMux() http.Handler {
	mux := http.NewServeMux()
	writeJSON := func(w http.ResponseWriter, status int, v any) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(status)
		_ = json.NewEncoder(w).Encode(v)
	}
	notFound := func(w http.ResponseWriter) {
		writeJSON(w, http.StatusNotFound, map[string]string{"message": "Not Found"})
	}
	person := func(w http.ResponseWriter, r *http.Request) bool {
		if r.Header.Get("Authorization") != "Bearer "+personToken {
			writeJSON(w, http.StatusUnauthorized, map[string]string{"message": "Bad credentials"})
			return false
		}
		return true
	}

	mux.HandleFunc("GET /repos/giantswarm/github/commits/HEAD", func(w http.ResponseWriter, r *http.Request) {
		if person(w, r) {
			_, _ = io.WriteString(w, fakeSHA)
		}
	})
	mux.HandleFunc("GET /repos/giantswarm/github/contents/{path...}", func(w http.ResponseWriter, r *http.Request) {
		if !person(w, r) {
			return
		}
		f.mu.Lock()
		content, ok := f.files[r.PathValue("path")]
		f.mu.Unlock()
		if !ok || r.URL.Query().Get("ref") != fakeSHA {
			notFound(w)
			return
		}
		writeJSON(w, http.StatusOK, map[string]string{"type": "file", "encoding": "base64", "content": base64.StdEncoding.EncodeToString([]byte(content))})
	})
	mux.HandleFunc("GET /repos/giantswarm/{repo}", func(w http.ResponseWriter, r *http.Request) {
		if !person(w, r) {
			return
		}
		id, ok := f.repos[r.PathValue("repo")]
		if !ok {
			notFound(w)
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"id": id, "name": r.PathValue("repo")})
	})
	mux.HandleFunc("GET /orgs/giantswarm", func(w http.ResponseWriter, r *http.Request) {
		if person(w, r) {
			writeJSON(w, http.StatusOK, map[string]any{"id": fakeOrgID, "login": DeclarationsOwner})
		}
	})
	mux.HandleFunc("GET /apps/{slug}", func(w http.ResponseWriter, r *http.Request) {
		if !person(w, r) {
			return
		}
		f.mu.Lock()
		a := f.known[r.PathValue("slug")]
		f.mu.Unlock()
		if a == nil {
			notFound(w)
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"id": a.ID, "slug": a.Slug, "html_url": f.web.URL + "/apps/" + a.Slug, "owner": map[string]string{"login": DeclarationsOwner}})
	})
	mux.HandleFunc("POST /app-manifests/{code}/conversions", func(w http.ResponseWriter, r *http.Request) {
		f.mu.Lock()
		defer f.mu.Unlock()
		if r.Header.Get("Authorization") != "" {
			f.t.Errorf("the conversion carries a token")
		}
		a := f.codes[r.PathValue("code")]
		if a == nil {
			writeJSON(w, http.StatusNotFound, map[string]string{"message": "Not Found"})
			return
		}
		delete(f.codes, r.PathValue("code"))
		f.conversions++
		_, pemText := appKey(f.t)
		answer := map[string]any{"id": a.ID, "slug": a.Slug, "name": a.Name, "client_id": "Iv1." + a.Slug, "client_secret": clientSecret,
			"webhook_secret": nil, "pem": pemText, "html_url": f.web.URL + "/apps/" + a.Slug}
		if _, ok := a.Manifest["hook_attributes"]; ok {
			answer["webhook_secret"] = webhookSecret
		}
		writeJSON(w, http.StatusCreated, answer)
	})
	mux.HandleFunc("GET /app", func(w http.ResponseWriter, r *http.Request) {
		if a := f.asApp(w, r); a != nil {
			writeJSON(w, http.StatusOK, map[string]any{"id": a.ID, "slug": a.Slug})
		}
	})
	mux.HandleFunc("GET /orgs/giantswarm/installation", func(w http.ResponseWriter, r *http.Request) {
		a := f.asApp(w, r)
		if a == nil {
			return
		}
		f.mu.Lock()
		defer f.mu.Unlock()
		in := f.install[a.ID]
		if in == nil {
			notFound(w)
			return
		}
		v := map[string]any{"id": in.ID, "app_id": a.ID, "repository_selection": in.Selection, "account": map[string]string{"login": DeclarationsOwner}}
		if in.Suspended {
			v["suspended_at"] = "2026-11-01T00:00:00Z"
		}
		writeJSON(w, http.StatusOK, v)
	})
	mux.HandleFunc("POST /app/installations/{id}/access_tokens", func(w http.ResponseWriter, r *http.Request) {
		a := f.asApp(w, r)
		if a == nil {
			return
		}
		f.mu.Lock()
		in := f.install[a.ID]
		f.mu.Unlock()
		if in == nil || strconv.FormatInt(in.ID, 10) != r.PathValue("id") {
			notFound(w)
			return
		}
		writeJSON(w, http.StatusCreated, map[string]any{"token": fmt.Sprintf("inst-%d", in.ID)})
	})
	mux.HandleFunc("GET /installation/repositories", func(w http.ResponseWriter, r *http.Request) {
		in := f.asInstallation(w, r)
		if in == nil {
			return
		}
		f.mu.Lock()
		defer f.mu.Unlock()
		var repos []map[string]any
		names := in.Repos
		if in.Selection == selectionAll {
			names = nil
			for n := range f.repos {
				names = append(names, n)
			}
		}
		for _, n := range names {
			repos = append(repos, map[string]any{"id": f.repos[n], "name": n})
		}
		writeJSON(w, http.StatusOK, map[string]any{"total_count": len(repos), "repositories": repos})
	})
	mux.HandleFunc("DELETE /installation/token", func(w http.ResponseWriter, r *http.Request) {
		if f.asInstallation(w, r) != nil {
			f.mu.Lock()
			f.revoked++
			f.mu.Unlock()
			w.WriteHeader(http.StatusNoContent)
		}
	})
	change := func(add bool) http.HandlerFunc {
		return func(w http.ResponseWriter, r *http.Request) {
			if !person(w, r) {
				return
			}
			f.mu.Lock()
			defer f.mu.Unlock()
			if !f.userChanges {
				w.Header().Set("X-Accepted-GitHub-Permissions", "installation_repositories=write")
				writeJSON(w, http.StatusForbidden, map[string]string{"message": "Resource not accessible by integration"})
				return
			}
			var in *fakeInstall
			for _, x := range f.install {
				if strconv.FormatInt(x.ID, 10) == r.PathValue("id") {
					in = x
				}
			}
			var name string
			for n, id := range f.repos {
				if strconv.FormatInt(id, 10) == r.PathValue("repo") {
					name = n
				}
			}
			if in == nil || name == "" || in.Selection != selectionSelected {
				notFound(w)
				return
			}
			in.Repos = slices.DeleteFunc(in.Repos, func(n string) bool { return n == name })
			if add {
				in.Repos = append(in.Repos, name)
			}
			w.WriteHeader(http.StatusNoContent)
		}
	}
	mux.HandleFunc("PUT /user/installations/{id}/repositories/{repo}", change(true))
	mux.HandleFunc("DELETE /user/installations/{id}/repositories/{repo}", change(false))
	mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		f.t.Errorf("unexpected API call %s %s", r.Method, r.URL)
		notFound(w)
	})
	return mux
}

// asApp is the App a request's JWT is signed for, verified with the key
// every fake App has; nil after answering 401.
func (f *fakeGitHub) asApp(w http.ResponseWriter, r *http.Request) *fakeApp {
	id, err := verifyJWT(f.t, strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer "))
	f.mu.Lock()
	defer f.mu.Unlock()
	for _, a := range f.known {
		if err == nil && a.ID == id {
			return a
		}
	}
	w.WriteHeader(http.StatusUnauthorized)
	_, _ = io.WriteString(w, `{"message":"A JSON web token could not be decoded"}`)
	return nil
}

// asInstallation is the installation a request's installation token is of.
func (f *fakeGitHub) asInstallation(w http.ResponseWriter, r *http.Request) *fakeInstall {
	tok := strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer ")
	f.mu.Lock()
	defer f.mu.Unlock()
	for _, in := range f.install {
		if tok == fmt.Sprintf("inst-%d", in.ID) {
			return in
		}
	}
	w.WriteHeader(http.StatusUnauthorized)
	return nil
}

// verifyJWT checks an App's JWT as GitHub does: RS256 with the App's key,
// issued and valid now. It answers the App's id.
func verifyJWT(t *testing.T, token string) (int64, error) {
	key, _ := appKey(t)
	parts := strings.Split(token, ".")
	if len(parts) != 3 {
		return 0, errors.New("no JWT")
	}
	sig, err := base64.RawURLEncoding.DecodeString(parts[2])
	if err != nil {
		return 0, err
	}
	sum := sha256.Sum256([]byte(parts[0] + "." + parts[1]))
	if err := rsa.VerifyPKCS1v15(&key.PublicKey, crypto.SHA256, sum[:], sig); err != nil {
		return 0, err
	}
	raw, err := base64.RawURLEncoding.DecodeString(parts[1])
	if err != nil {
		return 0, err
	}
	var claims struct {
		Iat int64  `json:"iat"`
		Exp int64  `json:"exp"`
		Iss string `json:"iss"`
	}
	if err := json.Unmarshal(raw, &claims); err != nil {
		return 0, err
	}
	now := time.Now().Unix()
	if claims.Iat > now || claims.Exp <= now || claims.Exp-claims.Iat > 600 {
		return 0, errors.New("JWT not valid now")
	}
	return strconv.ParseInt(claims.Iss, 10, 64)
}

// fakeVault is a 1Password vault in memory.
type fakeVault struct {
	mu        sync.Mutex
	items     map[string]*fakeItem
	createErr error
	creates   int
}

type fakeItem struct {
	id     string
	notes  string
	fields map[string]Field
}

func newFakeVault() *fakeVault { return &fakeVault{items: map[string]*fakeItem{}} }

func (v *fakeVault) Name() string { return "Engineering" }

func (v *fakeVault) Find(_ context.Context, title string) (*Item, error) {
	v.mu.Lock()
	defer v.mu.Unlock()
	it := v.items[title]
	if it == nil {
		return nil, nil
	}
	item := &Item{ID: it.id, VaultID: "vault-id", Title: title, Text: map[string]string{}}
	for l, f := range it.fields {
		if !f.Secret {
			item.Text[l] = f.Value
		}
	}
	return item, nil
}

func (v *fakeVault) Create(_ context.Context, title, notes string, fields []Field) error {
	v.mu.Lock()
	defer v.mu.Unlock()
	v.creates++
	if v.createErr != nil {
		return v.createErr
	}
	if v.items[title] != nil {
		return errors.New("exists")
	}
	it := &fakeItem{id: "item-" + title, notes: notes, fields: map[string]Field{}}
	for _, f := range fields {
		it.fields[f.Label] = f
	}
	v.items[title] = it
	return nil
}

func (v *fakeVault) SetText(_ context.Context, item *Item, label, value string) error {
	v.mu.Lock()
	defer v.mu.Unlock()
	for _, it := range v.items {
		if it.id == item.ID {
			it.fields[label] = Field{Label: label, Value: value}
			return nil
		}
	}
	return errors.New("no item")
}

func (v *fakeVault) Reveal(_ context.Context, item *Item, label string) (string, error) {
	v.mu.Lock()
	defer v.mu.Unlock()
	for _, it := range v.items {
		if f, ok := it.fields[label]; it.id == item.ID && ok && f.Secret {
			return f.Value, nil
		}
	}
	return "", errors.New("no such field")
}

// field is the value of the item title's field label, "" when absent.
func (v *fakeVault) field(title, label string) string {
	v.mu.Lock()
	defer v.mu.Unlock()
	if it := v.items[title]; it != nil {
		return it.fields[label].Value
	}
	return ""
}
