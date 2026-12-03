package workstation

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"

	"golang.org/x/crypto/ssh"

	"github.com/giantswarm/devctl/v8/pkg/authstore"
)

// gitHubAccount is the public SSH keys of the user's GitHub account, by
// fingerprint: authentication keys with their IDs, and signing keys.
type gitHubAccount struct {
	login          string
	authentication map[string]int64
	signing        map[string]int64
}

// use is how the key with fingerprint is registered: [GitHubAuthentication],
// [GitHubSigning], [GitHubBoth], or empty.
func (a gitHubAccount) use(fingerprint string) string {
	_, auth := a.authentication[fingerprint]
	_, signing := a.signing[fingerprint]
	switch {
	case auth && signing:
		return GitHubBoth
	case auth:
		return GitHubAuthentication
	case signing:
		return GitHubSigning
	}
	return ""
}

// readGitHubKeys reads the public SSH keys GitHub publishes for the user's
// account. Nothing about the machine is sent: the keys are compared here.
func (c *Checker) readGitHubKeys(ctx context.Context) (gitHubAccount, error) {
	if c.GitHubLogin == nil {
		return gitHubAccount{}, errors.New("no GitHub login")
	}
	login, token, err := c.GitHubLogin(ctx)
	if err != nil {
		return gitHubAccount{}, err
	}
	paths := c.Manifest.SSHKeys.GitHubKeys
	auth, err := c.fetchGitHubKeys(ctx, paths.Authentication, login, token)
	if err != nil {
		return gitHubAccount{}, err
	}
	signing, err := c.fetchGitHubKeys(ctx, paths.Signing, login, token)
	if err != nil {
		return gitHubAccount{}, err
	}
	return gitHubAccount{login: login, authentication: auth, signing: signing}, nil
}

func (c *Checker) fetchGitHubKeys(ctx context.Context, path, login, token string) (map[string]int64, error) {
	u := strings.TrimSuffix(c.GitHubAPIURL, "/") + strings.ReplaceAll(path, "{login}", url.PathEscape(login)) + "?per_page=100"
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Accept", "application/vnd.github+json")
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	resp, err := c.HTTP.Do(req)
	if err != nil {
		return nil, err
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("GitHub answered %s for %s", resp.Status, strings.ReplaceAll(path, "{login}", login))
	}
	var keys []struct {
		ID  int64  `json:"id"`
		Key string `json:"key"`
	}
	if err := json.NewDecoder(io.LimitReader(resp.Body, 4<<20)).Decode(&keys); err != nil {
		return nil, fmt.Errorf("reading GitHub's keys: %w", err)
	}
	byFingerprint := map[string]int64{}
	for _, k := range keys {
		if pub, _, _, _, err := ssh.ParseAuthorizedKey([]byte(k.Key)); err == nil {
			byFingerprint[ssh.FingerprintSHA256(pub)] = k.ID
		}
	}
	return byFingerprint, nil
}

// gitHubLogin is the user's GitHub login: devctl's own (devctl auth login),
// otherwise gh's. The token is devctl's, sent only to GitHub; gh keeps its
// own.
func gitHubLogin(run Runner) func(context.Context) (string, string, error) {
	return func(ctx context.Context) (string, string, error) {
		token, err := authstore.ResolveGitHub(ctx)
		if err == nil && token.Login != "" {
			return token.Login, token.Value, nil
		}
		stdout, _, ghErr := run(ctx, "gh", "api", "user", "--jq", ".login")
		if login := strings.TrimSpace(stdout); ghErr == nil && login != "" {
			return login, "", nil
		}
		return "", "", errors.New("no GitHub login: run devctl auth login or gh auth login")
	}
}
