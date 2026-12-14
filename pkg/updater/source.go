package updater

import (
	"context"
	"io"
	"net/http"
	"runtime"
	"slices"
	"sync"
	"time"

	"github.com/blang/semver"
	"github.com/giantswarm/go-selfupdate"
	"github.com/giantswarm/microerror"
	"github.com/google/go-github/v93/github"
)

// recentReleases is how many releases a lookup reads per request: enough to
// reach an installable release in one request while patch releases follow
// each other faster than their binaries upload.
const recentReleases = 10

// GitHub intermittently answers the release list with 200 and no releases at
// all: an empty list is asked for again this many times, waiting
// listRetryDelay times the attempt in between.
var (
	listRetries    = 2
	listRetryDelay = 500 * time.Millisecond
)

// Bound the lookup, pages and retries included, even when the caller
// supplies no deadline.
var releaseLookupTimeout = 30 * time.Second

// githubSource is the releases of one GitHub repository, read with the token
// that Config.GithubToken returns when the first request is made: never when
// the version cache answers, once for a lookup and its download together. An
// empty token reads anonymously. Unlike selfupdate.NewGitHubSource it never
// reads $GITHUB_TOKEN itself, so the caller's token is the only one.
type githubSource struct {
	// repository is the one the downloads come from: a selfupdate.Release
	// does not name its repository to a source.
	repository selfupdate.Repository
	// apiURL is the GitHub REST API; empty is https://api.github.com.
	apiURL string
	token  func(context.Context) (string, error)

	once   sync.Once
	client *github.Client
	err    error
}

func newGitHubSource(repository selfupdate.Repository, apiURL string, token func(context.Context) (string, error)) (*githubSource, error) {
	s := &githubSource{repository: repository, apiURL: apiURL, token: token}
	// A wrong API URL is a wrong Config, told before any request.
	if _, err := s.newClient(""); err != nil {
		return nil, microerror.Maskf(invalidConfigError, "%T.GitHubAPIURL %q: %v", Config{}, apiURL, err)
	}
	return s, nil
}

// api is the client, built with the token on the first request.
func (s *githubSource) api(ctx context.Context) (*github.Client, error) {
	s.once.Do(func() {
		var token string
		if s.token != nil {
			token, s.err = s.token(ctx)
			if s.err != nil {
				return
			}
		}
		s.client, s.err = s.newClient(token)
	})
	return s.client, s.err
}

// newClient is a client for apiURL, anonymous when token is empty.
func (s *githubSource) newClient(token string) (*github.Client, error) {
	var options []github.ClientOptionsFunc
	if s.apiURL != "" {
		options = append(options, github.WithURLs(&s.apiURL, nil))
	}
	if token != "" {
		options = append(options, github.WithAuthToken(token))
	}
	return github.NewClient(options...)
}

// ListReleases implements selfupdate.Source with
// [githubSource.latestInstallableRelease] alone, or none.
func (s *githubSource) ListReleases(ctx context.Context, repository selfupdate.Repository) ([]selfupdate.SourceRelease, error) {
	latest, err := s.latestInstallableRelease(ctx, repository)
	if err != nil || latest == nil {
		return nil, err
	}
	return []selfupdate.SourceRelease{githubRelease{latest}}, nil
}

// latestInstallableRelease is the highest version among the repository's
// releases that are neither drafts nor pre-releases and carry this
// platform's uploaded binary, or nil. A release publishes minutes before its
// binaries upload, and the next patch release may follow within that time.
// Releases are read [recentReleases] at a time, newest first; a later page
// is read only while no installable release is found. GitHub intermittently
// lists no release at all: an empty list is asked for again, and then the
// latest release stands in.
func (s *githubSource) latestInstallableRelease(ctx context.Context, repository selfupdate.Repository) (*github.RepositoryRelease, error) {
	ctx, cancel := context.WithTimeout(ctx, releaseLookupTimeout)
	defer cancel()

	owner, repo, err := repository.GetSlug()
	if err != nil {
		return nil, err
	}
	client, err := s.api(ctx)
	if err != nil {
		return nil, err
	}
	binary := platformBinary(repo)
	opts := &github.ListOptions{PerPage: recentReleases}
	for {
		rels, res, err := client.Repositories.ListReleases(ctx, owner, repo, opts)
		for retry := 1; opts.Page == 0 && err == nil && len(rels) == 0 && retry <= listRetries; retry++ {
			select {
			case <-ctx.Done():
				return nil, ctx.Err()
			case <-time.After(time.Duration(retry) * listRetryDelay):
			}
			rels, res, err = client.Repositories.ListReleases(ctx, owner, repo, opts)
		}
		if res != nil && res.StatusCode == http.StatusNotFound && opts.Page == 0 {
			// No such repository, or not for this token: no release, which
			// the updater reports as such.
			return nil, nil
		}
		if err != nil {
			return nil, err
		}
		if len(rels) == 0 && opts.Page == 0 {
			latest, res, err := client.Repositories.GetLatestRelease(ctx, owner, repo)
			if res != nil && res.StatusCode == http.StatusNotFound {
				// No release yet.
				return nil, nil
			}
			if err != nil {
				return nil, err
			}
			rels = []*github.RepositoryRelease{latest}
		}
		if best := highestInstallable(rels, binary); best != nil {
			return best, nil
		}
		if res == nil || res.NextPage == 0 {
			return nil, nil
		}
		opts.Page = res.NextPage
	}
}

// highestInstallable is the highest version of rels that is neither a draft
// nor a pre-release and carries binary uploaded, or nil.
func highestInstallable(rels []*github.RepositoryRelease, binary string) *github.RepositoryRelease {
	var best *github.RepositoryRelease
	var bestVersion semver.Version
	for _, rel := range rels {
		if rel.GetDraft() || rel.GetPrerelease() || !hasUploadedAsset(rel, binary) {
			continue
		}
		version, err := semver.ParseTolerant(rel.GetTagName())
		if err != nil {
			continue
		}
		if best == nil || version.GT(bestVersion) {
			best, bestVersion = rel, version
		}
	}
	return best
}

// platformBinary is the name of the release asset holding cmd's binary for
// this platform, devctl-darwin-arm64 for one. The source supports only
// releases whose binaries are named so, uncompressed, as devctl publishes
// them.
func platformBinary(cmd string) string {
	name := cmd + "-" + runtime.GOOS + "-" + runtime.GOARCH
	if runtime.GOOS == "windows" {
		name += ".exe"
	}
	return name
}

// hasUploadedAsset reports whether rel carries an asset named name whose
// upload completed. GitHub lists an asset as soon as its upload starts. The
// binary's signature bundle is not required: it uploads seconds after the
// binary, and an update refuses a release without one.
func hasUploadedAsset(rel *github.RepositoryRelease, name string) bool {
	return slices.ContainsFunc(rel.Assets, func(a *github.ReleaseAsset) bool {
		return a.GetName() == name && a.GetState() == "uploaded"
	})
}

// DownloadReleaseAsset implements selfupdate.Source.
func (s *githubSource) DownloadReleaseAsset(ctx context.Context, _ *selfupdate.Release, assetID int64) (io.ReadCloser, error) {
	owner, repo, err := s.repository.GetSlug()
	if err != nil {
		return nil, err
	}
	client, err := s.api(ctx)
	if err != nil {
		return nil, err
	}
	rc, _, err := client.Repositories.DownloadReleaseAsset(ctx, owner, repo, assetID, http.DefaultClient)
	if err != nil {
		return nil, err
	}
	return rc, nil
}

// githubRelease is a GitHub release as the selfupdate library reads it; its
// assets are go-github's, which read the same.
type githubRelease struct{ *github.RepositoryRelease }

func (r githubRelease) GetPublishedAt() time.Time { return r.RepositoryRelease.GetPublishedAt().Time }
func (r githubRelease) GetReleaseNotes() string   { return r.GetBody() }
func (r githubRelease) GetURL() string            { return r.GetHTMLURL() }

func (r githubRelease) GetAssets() []selfupdate.SourceAsset {
	assets := make([]selfupdate.SourceAsset, len(r.Assets))
	for i, asset := range r.Assets {
		assets[i] = asset
	}
	return assets
}

var (
	_ selfupdate.Source        = (*githubSource)(nil)
	_ selfupdate.SourceRelease = githubRelease{}
)
