package updater

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/giantswarm/go-selfupdate"
)

// githubAPI is a GitHub API double serving one release of giantswarm/devctl
// carrying this platform's binary, and recording the Authorization header of
// every request.
type githubAPI struct {
	url   string
	auths []string
}

func newGitHubAPI(t *testing.T, tag string) *githubAPI {
	t.Helper()
	api := &githubAPI{}
	mux := http.NewServeMux()
	mux.HandleFunc("GET /repos/giantswarm/devctl/releases", func(w http.ResponseWriter, r *http.Request) {
		api.auths = append(api.auths, r.Header.Get("Authorization"))
		_ = json.NewEncoder(w).Encode([]map[string]any{{
			"id": 1, "tag_name": tag, "name": tag, "html_url": repositoryURL + "/releases/tag/" + tag,
			"assets": []map[string]any{{"id": binaryAssetID, "name": binaryAsset(), "size": 3, "state": "uploaded", "browser_download_url": "https://example.test/" + binaryAsset()}},
		}})
	})
	mux.HandleFunc("GET /repos/giantswarm/devctl/releases/assets/{id}", func(w http.ResponseWriter, r *http.Request) {
		api.auths = append(api.auths, r.Header.Get("Authorization"))
		w.Header().Set("Content-Type", "application/octet-stream")
		_, _ = io.WriteString(w, "bin")
	})
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	api.url = srv.URL
	return api
}

// newGitHubUpdater is an Updater for currentVersion reading api with token.
func newGitHubUpdater(t *testing.T, api *githubAPI, cacheDir string, token func(context.Context) (string, error)) *Updater {
	t.Helper()
	u, err := New(Config{
		GithubToken:    token,
		GitHubAPIURL:   api.url,
		CurrentVersion: currentVersion,
		RepositoryURL:  repositoryURL,
		CacheDir:       cacheDir,
	})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	return u
}

func TestGitHubIsReadWithTheTokenAskedForOnce(t *testing.T) {
	t.Setenv("GITHUB_TOKEN", "ghp_environment")
	api := newGitHubAPI(t, "v"+newerVersion)
	asked := 0
	u := newGitHubUpdater(t, api, "", func(context.Context) (string, error) {
		asked++
		return "ghu_app", nil
	})

	for range 2 {
		version, err := u.GetLatestFromSource()
		if !IsHasNewVersion(err) || version != newerVersion {
			t.Fatalf("GetLatestFromSource = %q, %v; want %s reported as new", version, err, newerVersion)
		}
	}
	if asked != 1 {
		t.Errorf("the token was asked for %d times, want once", asked)
	}
	if want := []string{"Bearer ghu_app", "Bearer ghu_app"}; !slices.Equal(api.auths, want) {
		t.Errorf("Authorization headers %q, want %q", api.auths, want)
	}
}

func TestGitHubWithoutATokenIsReadAnonymously(t *testing.T) {
	// The library's own GitHub source would pick this up; the empty token
	// the caller returns must win.
	t.Setenv("GITHUB_TOKEN", "ghp_environment")

	for name, token := range map[string]func(context.Context) (string, error){
		"no token func": nil,
		"empty token":   func(context.Context) (string, error) { return "", nil },
	} {
		t.Run(name, func(t *testing.T) {
			api := newGitHubAPI(t, "v"+newerVersion)
			u := newGitHubUpdater(t, api, "", token)

			if _, err := u.GetLatestFromSource(); !IsHasNewVersion(err) {
				t.Fatalf("GetLatestFromSource: %v", err)
			}
			if want := []string{""}; !slices.Equal(api.auths, want) {
				t.Errorf("Authorization headers %q, want none", api.auths)
			}
		})
	}
}

func TestGitHubTokenErrorIsReturnedWithoutARequest(t *testing.T) {
	api := newGitHubAPI(t, "v"+newerVersion)
	u := newGitHubUpdater(t, api, "", func(context.Context) (string, error) {
		return "", errors.New("the keychain is locked")
	})

	_, err := u.GetLatestFromSource()
	if err == nil || !strings.Contains(err.Error(), "the keychain is locked") {
		t.Fatalf("GetLatestFromSource: %v, want the token's error", err)
	}
	if len(api.auths) != 0 {
		t.Errorf("%d request(s) went to GitHub without the token", len(api.auths))
	}
}

func TestGetLatestWithAFreshCacheDoesNotAskForTheToken(t *testing.T) {
	dir := t.TempDir()
	writeCache(t, dir, cache{LastUpdate: time.Now().UTC(), LatestVersion: cachedVersion})
	api := newGitHubAPI(t, "v"+newerVersion)
	u := newGitHubUpdater(t, api, dir, func(context.Context) (string, error) {
		t.Error("the token was asked for although the cache is fresh")
		return "", nil
	})

	version, err := u.GetLatest()
	if !IsHasNewVersion(err) || version != cachedVersion {
		t.Fatalf("GetLatest = %q, %v; want the cached %s", version, err, cachedVersion)
	}
	if len(api.auths) != 0 {
		t.Errorf("%d request(s) went to GitHub although the cache is fresh", len(api.auths))
	}
}

func TestGitHubSourceDownloadsWithTheSameToken(t *testing.T) {
	api := newGitHubAPI(t, "v"+newerVersion)
	asked := 0
	s, err := newGitHubSource(selfupdate.ParseSlug("giantswarm/devctl"), api.url, func(context.Context) (string, error) {
		asked++
		return "ghu_app", nil
	})
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()

	if _, err := s.ListReleases(ctx, selfupdate.ParseSlug("giantswarm/devctl")); err != nil {
		t.Fatalf("ListReleases: %v", err)
	}
	rc, err := s.DownloadReleaseAsset(ctx, nil, binaryAssetID)
	if err != nil {
		t.Fatalf("DownloadReleaseAsset: %v", err)
	}
	defer func() { _ = rc.Close() }()
	if got, _ := io.ReadAll(rc); string(got) != "bin" {
		t.Errorf("downloaded %q, want the asset", got)
	}
	if asked != 1 {
		t.Errorf("the token was asked for %d times, want once", asked)
	}
	if want := []string{"Bearer ghu_app", "Bearer ghu_app"}; !slices.Equal(api.auths, want) {
		t.Errorf("Authorization headers %q, want %q", api.auths, want)
	}
}

func TestNewRejectsAWrongGitHubAPIURL(t *testing.T) {
	_, err := New(Config{CurrentVersion: currentVersion, RepositoryURL: repositoryURL, GitHubAPIURL: "://no-scheme"})
	if !IsInvalidConfig(err) {
		t.Errorf("New: %v, want an invalid config", err)
	}
}

// releaseJSON is a release of giantswarm/devctl carrying this platform's
// binary, or none when complete is false.
func releaseJSON(id int64, tag string, complete bool) map[string]any {
	rel := map[string]any{"id": id, "tag_name": tag, "html_url": repositoryURL + "/releases/tag/" + tag, "assets": []map[string]any{}}
	if complete {
		rel["assets"] = []map[string]any{{"id": id * 10, "name": binaryAsset(), "state": "uploaded", "browser_download_url": "https://example.test/" + binaryAsset()}}
	}
	return rel
}

// flakyGitHub serves giantswarm/devctl's release lists, one per request and
// the last one from then on, and its latest release with latestStatus.
// listed counts the list requests.
type flakyGitHub struct {
	lists        [][]map[string]any
	latestStatus int
	latest       map[string]any
	listed       int
}

func (g *flakyGitHub) source(t *testing.T) *githubSource {
	t.Helper()
	prev := listRetryDelay
	listRetryDelay = 0
	t.Cleanup(func() { listRetryDelay = prev })

	mux := http.NewServeMux()
	mux.HandleFunc("GET /repos/giantswarm/devctl/releases", func(w http.ResponseWriter, _ *http.Request) {
		g.listed++
		_ = json.NewEncoder(w).Encode(g.lists[min(g.listed, len(g.lists))-1])
	})
	mux.HandleFunc("GET /repos/giantswarm/devctl/releases/latest", func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(g.latestStatus)
		_ = json.NewEncoder(w).Encode(g.latest)
	})
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	s, err := newGitHubSource(selfupdate.ParseSlug("giantswarm/devctl"), srv.URL, nil)
	if err != nil {
		t.Fatal(err)
	}
	return s
}

func (g *flakyGitHub) detectLatest(t *testing.T) (*selfupdate.Release, bool) {
	t.Helper()
	up, err := selfupdate.NewUpdater(selfupdate.Config{Source: g.source(t)})
	if err != nil {
		t.Fatal(err)
	}
	rel, found, err := up.DetectLatest(context.Background(), selfupdate.ParseSlug("giantswarm/devctl"))
	if err != nil {
		t.Fatalf("DetectLatest: %v", err)
	}
	return rel, found
}

// GitHub intermittently lists no release.
func TestAnEmptyListIsAskedForAgain(t *testing.T) {
	g := &flakyGitHub{
		lists:        [][]map[string]any{{}, {releaseJSON(2, "v2.0.0", true), releaseJSON(1, "v1.0.0", true)}},
		latestStatus: http.StatusOK,
		latest:       releaseJSON(1, "v1.0.0", true),
	}
	rel, found := g.detectLatest(t)
	if !found || rel.Version() != newerVersion {
		t.Fatalf("DetectLatest = %v, %v; want %s", rel, found, newerVersion)
	}
	if g.listed != 2 {
		t.Errorf("the list was asked for %d times, want 2", g.listed)
	}
}

func TestTheLatestReleaseIsFoundWhenTheListStaysEmpty(t *testing.T) {
	g := &flakyGitHub{lists: [][]map[string]any{{}}, latestStatus: http.StatusOK, latest: releaseJSON(2, "v2.0.0", true)}
	rel, found := g.detectLatest(t)
	if !found || rel.Version() != newerVersion {
		t.Fatalf("DetectLatest = %v, %v; want %s", rel, found, newerVersion)
	}
	if g.listed != 1+listRetries {
		t.Errorf("the list was asked for %d times, want %d", g.listed, 1+listRetries)
	}
}

// A release's binaries upload minutes after it is published, and the next
// patch release may be published meanwhile: the most recent release with
// this platform's binary is found, pre-releases skipped.
func TestReleasesStillUploadingFallBackToTheNewestWithBinaries(t *testing.T) {
	rc := releaseJSON(4, "v2.0.0-rc.1", true)
	rc["prerelease"] = true
	g := &flakyGitHub{
		lists:        [][]map[string]any{{releaseJSON(3, "v2.0.1", false), releaseJSON(2, "v2.0.0", false), rc, releaseJSON(1, "v1.0.0", true)}},
		latestStatus: http.StatusInternalServerError,
	}
	rel, found := g.detectLatest(t)
	if !found || rel.Version() != currentVersion {
		t.Fatalf("DetectLatest = %v, %v; want %s", rel, found, currentVersion)
	}
}

func TestListReleasesFallsBackToTheLatestRelease(t *testing.T) {
	for _, tc := range []struct {
		name         string
		list         []map[string]any
		latestStatus int
		want         []string
		wantErr      bool
	}{
		{"listed, latest not asked for", []map[string]any{releaseJSON(1, "v1.0.0", true)}, http.StatusInternalServerError, []string{"v1.0.0"}, false},
		{"empty list, latest", []map[string]any{}, http.StatusOK, []string{"v2.0.0"}, false},
		{"no release yet", []map[string]any{}, http.StatusNotFound, []string{}, false},
		{"empty list, latest fails", []map[string]any{}, http.StatusBadGateway, nil, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			g := &flakyGitHub{lists: [][]map[string]any{tc.list}, latestStatus: tc.latestStatus, latest: releaseJSON(2, "v2.0.0", true)}
			rels, err := g.source(t).ListReleases(context.Background(), selfupdate.ParseSlug("giantswarm/devctl"))
			if tc.wantErr {
				if err == nil {
					t.Fatal("ListReleases answered, want an error")
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			tags := []string{}
			for _, rel := range rels {
				tags = append(tags, rel.GetTagName())
			}
			if !slices.Equal(tags, tc.want) {
				t.Errorf("listed %v, want %v", tags, tc.want)
			}
		})
	}
}

// The recent releases are read in one request, however many there are.
func TestOneRequestReadsTheRecentReleases(t *testing.T) {
	var queries []string
	mux := http.NewServeMux()
	mux.HandleFunc("GET /repos/giantswarm/devctl/releases", func(w http.ResponseWriter, r *http.Request) {
		queries = append(queries, r.URL.RawQuery)
		w.Header().Set("Link", "<http://"+r.Host+"/repos/giantswarm/devctl/releases?page=2>; rel=\"next\"")
		_ = json.NewEncoder(w).Encode([]map[string]any{releaseJSON(2, "v2.0.0", true)})
	})
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	u := newGitHubUpdater(t, &githubAPI{url: srv.URL}, "", nil)

	version, err := u.GetLatestFromSource()
	if !IsHasNewVersion(err) || version != newerVersion {
		t.Fatalf("GetLatestFromSource = %q, %v; want %s", version, err, newerVersion)
	}
	if !slices.Equal(queries, []string{"per_page=10"}) {
		t.Errorf("release requests %q, want one for the 10 most recent", queries)
	}
}

func TestTheLookupHasADeadline(t *testing.T) {
	previous := releaseLookupTimeout
	releaseLookupTimeout = 20 * time.Millisecond
	t.Cleanup(func() { releaseLookupTimeout = previous })
	srv := httptest.NewServer(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		<-r.Context().Done()
	}))
	t.Cleanup(srv.Close)
	u := newGitHubUpdater(t, &githubAPI{url: srv.URL}, "", nil)

	version, err := u.GetLatestFromSource()
	if !errors.Is(err, context.DeadlineExceeded) || version != "" {
		t.Fatalf("GetLatestFromSource = %q, %v; want the lookup deadline", version, err)
	}
}

func TestTheRetryEndsWithTheContext(t *testing.T) {
	g := &flakyGitHub{lists: [][]map[string]any{{}}, latestStatus: http.StatusOK, latest: releaseJSON(2, "v2.0.0", true)}
	s := g.source(t)
	listRetryDelay = time.Hour
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Millisecond)
	defer cancel()
	if _, err := s.ListReleases(ctx, selfupdate.ParseSlug("giantswarm/devctl")); !errors.Is(err, context.DeadlineExceeded) {
		t.Errorf("ListReleases: %v, want the context's deadline", err)
	}
}

// A fix of an older line published after the newest release does not hide
// the newest one.
func TestTheHighestInstallableVersionIsFound(t *testing.T) {
	g := &flakyGitHub{
		lists:        [][]map[string]any{{releaseJSON(3, "v1.0.1", true), releaseJSON(2, "v2.0.0", true), releaseJSON(1, "v1.0.0", true)}},
		latestStatus: http.StatusInternalServerError,
	}
	rel, found := g.detectLatest(t)
	if !found || rel.Version() != newerVersion {
		t.Fatalf("DetectLatest = %v, %v; want %s", rel, found, newerVersion)
	}
}

// GitHub lists an asset as soon as its upload starts.
func TestABinaryStillUploadingIsNotInstallable(t *testing.T) {
	uploading := releaseJSON(2, "v2.0.0", true)
	uploading["assets"].([]map[string]any)[0]["state"] = "open"
	g := &flakyGitHub{
		lists:        [][]map[string]any{{uploading, releaseJSON(1, "v1.0.0", true)}},
		latestStatus: http.StatusInternalServerError,
	}
	rel, found := g.detectLatest(t)
	if !found || rel.Version() != currentVersion {
		t.Fatalf("DetectLatest = %v, %v; want %s", rel, found, currentVersion)
	}
}

// A later page is read only while no installable release is found.
func TestLaterPagesAreReadUntilAnInstallableRelease(t *testing.T) {
	for _, tc := range []struct {
		name      string
		page2     []map[string]any
		wantPages []string
		want      string
	}{
		{"found on the second page", []map[string]any{releaseJSON(2, "v2.0.0", true)}, []string{"", "2"}, newerVersion},
		{"none on any page", []map[string]any{releaseJSON(2, "v2.0.0", false)}, []string{"", "2"}, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var pages []string
			mux := http.NewServeMux()
			mux.HandleFunc("GET /repos/giantswarm/devctl/releases", func(w http.ResponseWriter, r *http.Request) {
				page := r.URL.Query().Get("page")
				pages = append(pages, page)
				if page == "2" {
					_ = json.NewEncoder(w).Encode(tc.page2)
					return
				}
				w.Header().Set("Link", "<http://"+r.Host+"/repos/giantswarm/devctl/releases?per_page=10&page=2>; rel=\"next\"")
				_ = json.NewEncoder(w).Encode([]map[string]any{releaseJSON(3, "v3.0.0", false)})
			})
			srv := httptest.NewServer(mux)
			t.Cleanup(srv.Close)
			u := newGitHubUpdater(t, &githubAPI{url: srv.URL}, "", nil)

			version, err := u.GetLatestFromSource()
			if tc.want == "" {
				if !IsVersionNotFound(err) {
					t.Errorf("GetLatestFromSource = %q, %v; want no version found", version, err)
				}
			} else if !IsHasNewVersion(err) || version != tc.want {
				t.Errorf("GetLatestFromSource = %q, %v; want %s", version, err, tc.want)
			}
			if !slices.Equal(pages, tc.wantPages) {
				t.Errorf("pages %q, want %q", pages, tc.wantPages)
			}
		})
	}
}
