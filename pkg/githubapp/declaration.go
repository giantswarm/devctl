// Package githubapp creates the GitHub Apps that giantswarm/github declares,
// through GitHub's manifest flow, and keeps their installations as declared.
//
// It runs as a person on their own laptop: GitHub's pages open in their
// browser, the reads go out with their GitHub token, and an App's
// credentials go into their 1Password vault in one write, from this process.
// No credential is printed, logged, written to a file or put on the
// clipboard.
package githubapp

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"path"
	"regexp"
	"slices"
	"strings"

	"github.com/google/go-github/v93/github"
)

const (
	// DeclarationsOwner is the organisation whose repository declares its
	// Apps, and which owns every App declared there.
	DeclarationsOwner = "giantswarm"
	// DeclarationsRepo is the repository of DeclarationsOwner that declares
	// the Apps, one directory apps/<name> each.
	DeclarationsRepo = "github"

	// ManifestFile is an App's manifest in its directory: the document
	// GitHub's manifest flow takes.
	ManifestFile = "manifest.json"
	// InstallationFile is an App's installation in its directory:
	// {"repositories": "all" | ["<name>", …]}.
	InstallationFile = "installation.json"

	appsDir = "apps"
)

// Declaration is an App as giantswarm/github declares it on its default
// branch: the manifest and the installation.
type Declaration struct {
	// Name is the App's name, its directory under apps/.
	Name string
	// Org is the organisation that owns the App and its installation.
	Org string
	// Manifest is the manifest document as declared, a JSON object.
	Manifest map[string]any
	// Repositories are the installation's repositories by name, sorted;
	// nil is all of the organisation's.
	Repositories []string
	// Source is where the manifest was read:
	// giantswarm/github@<commit>:apps/<name>/manifest.json.
	Source string
}

// All reports whether the installation is declared on all repositories.
func (d Declaration) All() bool { return d.Repositories == nil }

// Selection is the declared installation in words.
func (d Declaration) Selection() string {
	if d.All() {
		return "all repositories"
	}
	return fmt.Sprintf("%d repositories (%s)", len(d.Repositories), strings.Join(d.Repositories, ", "))
}

// validName is the shape of an App's directory name: no path, no dot first.
var validName = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]*$`)

// ReadDeclaration reads the App name from giantswarm/github's default
// branch: its manifest and its installation file at the same commit. A
// manifest that is missing, no JSON object, or names another App is a
// refusal, as is a missing or malformed installation file: the App is not
// declared.
func ReadDeclaration(ctx context.Context, gh *github.Client, name string) (Declaration, error) {
	if !validName.MatchString(name) {
		return Declaration{}, refusal("%q is no App name: an App is named by its directory under %s/ in %s/%s", name, appsDir, DeclarationsOwner, DeclarationsRepo)
	}
	repo := DeclarationsOwner + "/" + DeclarationsRepo
	sha, _, err := gh.Repositories.GetCommitSHA1(ctx, DeclarationsOwner, DeclarationsRepo, "HEAD", "")
	if err != nil {
		return Declaration{}, fmt.Errorf("reading the default branch of %s: %w", repo, err)
	}
	dir := path.Join(appsDir, name)
	manifestPath := path.Join(dir, ManifestFile)
	d := Declaration{Org: DeclarationsOwner, Source: fmt.Sprintf("%s@%.12s:%s", repo, sha, manifestPath)}

	raw, err := readFile(ctx, gh, manifestPath, sha)
	if isNotFound(err) {
		return Declaration{}, refusal("App %s is not declared: %s's default branch has no %s", name, repo, manifestPath)
	}
	if err != nil {
		return Declaration{}, err
	}
	if err := json.Unmarshal(raw, &d.Manifest); err != nil || d.Manifest == nil {
		return Declaration{}, refusal("App %s is not declared: %s is no JSON object", name, d.Source)
	}
	d.Name, _ = d.Manifest["name"].(string)
	if !strings.EqualFold(strings.TrimSpace(d.Name), name) {
		return Declaration{}, refusal("App %s is not declared: %s names the App %q", name, d.Source, d.Name)
	}

	installationPath := path.Join(dir, InstallationFile)
	raw, err = readFile(ctx, gh, installationPath, sha)
	if isNotFound(err) {
		return Declaration{}, refusal(`App %s declares no installation: %s's default branch has no %s ({"repositories": "all" | ["<name>", …]})`, name, repo, installationPath)
	}
	if err != nil {
		return Declaration{}, err
	}
	if d.Repositories, err = ParseInstallation(raw); err != nil {
		return Declaration{}, refusal("%s@%.12s:%s: %v", repo, sha, installationPath, err)
	}
	return d, nil
}

// readFile reads file of giantswarm/github at the commit sha.
func readFile(ctx context.Context, gh *github.Client, file, sha string) ([]byte, error) {
	content, _, _, err := gh.Repositories.GetContents(ctx, DeclarationsOwner, DeclarationsRepo, file, &github.RepositoryContentGetOptions{Ref: sha})
	if err != nil {
		return nil, err
	}
	if content == nil {
		return nil, fmt.Errorf("reading %s: it is a directory", file)
	}
	text, err := content.GetContent()
	if err != nil {
		return nil, fmt.Errorf("reading %s: %w", file, err)
	}
	return []byte(text), nil
}

// ParseInstallation reads an installation file: the repositories by name,
// sorted and each once, nil for "all".
func ParseInstallation(raw []byte) ([]string, error) {
	var f struct {
		Repositories json.RawMessage `json:"repositories"`
	}
	if err := json.Unmarshal(raw, &f); err != nil || len(f.Repositories) == 0 {
		return nil, errors.New(`the installation file is {"repositories": "all" | ["<name>", …]}`)
	}
	var all string
	if json.Unmarshal(f.Repositories, &all) == nil {
		if all != "all" {
			return nil, fmt.Errorf(`"repositories" is "all" or a list of names, not %q`, all)
		}
		return nil, nil
	}
	var names []string
	if err := json.Unmarshal(f.Repositories, &names); err != nil {
		return nil, errors.New(`"repositories" is "all" or a list of names`)
	}
	if len(names) == 0 {
		return nil, errors.New(`"repositories" lists no repository: "all", or the names`)
	}
	for _, n := range names {
		if n == "" || strings.ContainsAny(n, "/ \t\n") {
			return nil, fmt.Errorf(`"repositories" names a repository by its name alone, not %q`, n)
		}
	}
	return slices.Compact(slices.Sorted(slices.Values(names))), nil
}

// nonAlphanumeric is every run of characters GitHub replaces in a slug.
var nonAlphanumeric = regexp.MustCompile(`[^a-z0-9]+`)

// Slug is the slug GitHub gives an App's name: lower case, each run of
// characters other than letters and digits one hyphen, none at the ends.
func Slug(name string) string {
	return strings.Trim(nonAlphanumeric.ReplaceAllString(strings.ToLower(name), "-"), "-")
}

// isNotFound reports whether err is GitHub's 404.
func isNotFound(err error) bool {
	var e *github.ErrorResponse
	return errors.As(err, &e) && e.Response != nil && e.Response.StatusCode == http.StatusNotFound
}

// status is the HTTP status of GitHub's error answer, 0 for another error.
func status(err error) int {
	var e *github.ErrorResponse
	if errors.As(err, &e) && e.Response != nil {
		return e.Response.StatusCode
	}
	return 0
}
