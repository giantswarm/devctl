package mcpserver

import (
	"context"
	"fmt"
	"net/http"
	"net/textproto"
	"strings"
	"time"

	"github.com/giantswarm/devctl/v8/pkg/agentcli"
)

// GrantHeaderPrefix starts the header the gateway in front carries the
// person's token of one provider App in: muster attaches
// X-Muster-Grant-<app> for every App of the server's registration
// (spec.auth.providerApps) the person granted.
const GrantHeaderPrefix = "X-Muster-Grant-" //nolint:gosec // G101: a header name, not a credential

// UserTokenPrefix starts a GitHub App's user access token: the person's
// grant, which muster may send as the Authorization bearer itself
// (spec.auth.grantApp) instead of in X-Muster-Grant-<app>.
const UserTokenPrefix = "ghu_" //nolint:gosec // G101: a token prefix, not a credential

// gitHubTokenPrefixes start GitHub's tokens: a user's of an App, a personal
// one, an OAuth App's, an installation's and a refresh token.
var gitHubTokenPrefixes = []string{UserTokenPrefix, "ghp_", "github_pat_", "gho_", "ghs_", "ghr_"}

// isGitHubToken says whether token is one of GitHub's: never a Dex token,
// so never verified as a principal's or exchanged at an installation's Dex.
func isGitHubToken(token string) bool {
	for _, prefix := range gitHubTokenPrefixes {
		if strings.HasPrefix(token, prefix) {
			return true
		}
	}
	return false
}

// StatusGrantRequired is the structuredContent status of a result that
// needs the person's grant of the Apps it names in "apps": muster answers it
// auth_required with each App's sign-in link (authUrl).
const StatusGrantRequired = "grant_required"

// MusterGrant is the person's token of the GitHub App muster keeps as App:
// muster attaches it to every call the person granted it for, in
// X-Muster-Grant-<App> next to the person's forwarded Dex token, or as the
// Authorization bearer itself (a user access token, ghu_…). The token names
// the caller: a call without one GitHub accepts is refused. The server
// stores no token and runs no sign-in.
type MusterGrant struct {
	// App is the provider App's name in muster, the header's suffix.
	App string
	// GitHubApp is the GitHub App's slug, as a refusal names it and as a
	// grant sent as the bearer must be of; empty is App.
	GitHubApp string
	// Users answer the person the token acts as, the call's caller; nil
	// names none and accepts the token unchecked.
	Users Users
	// Installations answer the owners the App is installed on that the
	// person reaches, and the Apps of those installations. nil checks no
	// owner, and refuses every grant sent as the bearer, which it cannot
	// confirm.
	Installations Installations
}

// GitHubToken implements [Credentials]: the person's token of the App,
// with the caller it names put on the call; a grant_required auth_required
// without one or with one GitHub refuses, an auth_required for a grant sent
// as the bearer that is not of the App, and not_applicable for a repository
// whose owner the App is not installed on.
func (g MusterGrant) GitHubToken(ctx context.Context) (string, error) {
	call := callFrom(ctx)
	token := call.grants[textproto.CanonicalMIMEHeaderKey(GrantHeaderPrefix+g.App)]
	bearer := token == "" && call.userToken != ""
	if bearer {
		token = call.userToken
	}
	if token == "" {
		call.grantRequired = g.App
		return "", agentcli.NewExitError(agentcli.ExitAuthRequired, agentcli.VerdictAuthRequired,
			"the devctl server acts on GitHub as you through the GitHub App %s: grant it once in muster (core_auth_login app=%s), then call again", g.gitHubApp(), g.App)
	}
	if bearer {
		if err := g.confirmApp(ctx, token); err != nil {
			return "", err
		}
	}
	if g.Users != nil {
		caller, err := g.Users.User(ctx, token)
		if err != nil {
			if agentcli.Exit(err) == agentcli.ExitAuthRequired {
				call.grantRequired = g.App
			}
			return "", err
		}
		call.caller = caller
	}
	if call.owner == "" || g.Installations == nil {
		return token, nil
	}
	owners, err := g.Installations.Owners(ctx, token)
	if err != nil {
		return "", err
	}
	for _, owner := range owners {
		if strings.EqualFold(owner, call.owner) {
			return token, nil
		}
	}
	return "", agentcli.NewExitError(agentcli.ExitNotApplicable, agentcli.VerdictNotApplicable,
		"the GitHub App %s is not installed on %s: the devctl server acts on GitHub only through that App, so %s's repositories are for devctl on a laptop", g.gitHubApp(), call.owner, call.owner)
}

// confirmApp confirms that token, a grant sent as the bearer, is a user
// access token of the App on every call: GET /user/installations lists only
// the installations of the App a user token is of, so they must be some,
// each of the App. A token GitHub refuses is grant_required; one of another
// App is auth_required naming the App, never grant_required, whose sign-in
// would not change the token muster sends. The grant in
// X-Muster-Grant-<app> is muster's of that App and is not confirmed here.
func (g MusterGrant) confirmApp(ctx context.Context, token string) error {
	call := callFrom(ctx)
	if g.Installations == nil {
		return agentcli.NewExitError(agentcli.ExitAuthRequired, agentcli.VerdictAuthRequired,
			"the devctl server cannot confirm that the token this call carried as its bearer is your grant of the GitHub App %s", g.gitHubApp())
	}
	apps, err := g.Installations.Apps(ctx, token)
	if err != nil {
		if agentcli.Exit(err) == agentcli.ExitAuthRequired {
			call.grantRequired = g.App
		}
		return err
	}
	if len(apps) == 0 {
		return agentcli.NewExitError(agentcli.ExitAuthRequired, agentcli.VerdictAuthRequired,
			"the token this call carried as its bearer reaches no installation of a GitHub App: the devctl server acts on GitHub only with your grant of the GitHub App %s", g.gitHubApp())
	}
	for _, app := range apps {
		if !strings.EqualFold(app, g.gitHubApp()) {
			return agentcli.NewExitError(agentcli.ExitAuthRequired, agentcli.VerdictAuthRequired,
				"the token this call carried as its bearer is a user token of the GitHub App %s, not of %s: the devctl server acts on GitHub only with your grant of the GitHub App %s", app, g.gitHubApp(), g.gitHubApp())
		}
	}
	return nil
}

func (g MusterGrant) gitHubApp() string {
	if g.GitHubApp != "" {
		return g.GitHubApp
	}
	return g.App
}

// Installations answer the installations of a GitHub App that the holder
// of a user token of it reaches.
type Installations interface {
	// Owners are the accounts they are on.
	Owners(ctx context.Context, token string) ([]string, error)
	// Apps are the slugs of their Apps, one per installation.
	Apps(ctx context.Context, token string) ([]string, error)
}

// GitHubInstallations read GET /user/installations at BaseURL and keep each
// token's answer for TTL.
type GitHubInstallations struct {
	BaseURL string
	Client  *http.Client
	TTL     time.Duration
	Now     func() time.Time

	cache tokenCache[[]userInstallation]
}

// userInstallation is one installation GET /user/installations lists: its
// account and its App.
type userInstallation struct {
	owner, app string
}

// DefaultInstallationsTTL is how long a token's installations are kept.
const DefaultInstallationsTTL = 5 * time.Minute

// Owners implements [Installations].
func (g *GitHubInstallations) Owners(ctx context.Context, token string) ([]string, error) {
	return g.each(ctx, token, func(i userInstallation) string { return i.owner })
}

// Apps implements [Installations].
func (g *GitHubInstallations) Apps(ctx context.Context, token string) ([]string, error) {
	return g.each(ctx, token, func(i userInstallation) string { return i.app })
}

// each is field of every installation of token, read once per TTL.
func (g *GitHubInstallations) each(ctx context.Context, token string, field func(userInstallation) string) ([]string, error) {
	installations, err := g.cache.get(token, g.TTL, DefaultInstallationsTTL, g.Now, func() ([]userInstallation, error) { return g.read(ctx, token) })
	if err != nil {
		return nil, err
	}
	values := make([]string, 0, len(installations))
	for _, i := range installations {
		values = append(values, field(i))
	}
	return values, nil
}

func (g *GitHubInstallations) read(ctx context.Context, token string) ([]userInstallation, error) {
	var installations []userInstallation
	for page := 1; ; page++ {
		url := fmt.Sprintf("%s/user/installations?per_page=100&page=%d", strings.TrimSuffix(g.BaseURL, "/"), page)
		var body struct {
			TotalCount    int `json:"total_count"`
			Installations []struct {
				AppSlug string `json:"app_slug"`
				Account struct {
					Login string `json:"login"`
				} `json:"account"`
			} `json:"installations"`
		}
		if err := getGitHub(ctx, g.Client, url, token, "the App's installations", &body); err != nil {
			return nil, err
		}
		for _, i := range body.Installations {
			installations = append(installations, userInstallation{owner: i.Account.Login, app: i.AppSlug})
		}
		if len(body.Installations) < 100 || len(installations) >= body.TotalCount {
			return installations, nil
		}
	}
}

// call is what the server learns about one tool call on its way: the
// person's grants muster attached, the person's grant muster sent as the
// bearer instead (userToken), the person's Dex token muster forwarded
// (bearer), the repository's owner, the caller their grant names, and the
// App whose grant the call lacked.
type call struct {
	grants        map[string]string
	userToken     string
	bearer        string
	owner         string
	caller        Caller
	grantRequired string
}

type callKey struct{}

// callFrom is the call in ctx; a call of its own outside a request.
func callFrom(ctx context.Context) *call {
	if c, ok := ctx.Value(callKey{}).(*call); ok {
		return c
	}
	return &call{}
}

// bearerOf is the token r carries in Authorization: the organization's
// principal's, a person's grant (a user access token of the App), or the
// person's Dex token muster forwards (forwardToken) next to their grant.
func bearerOf(r *http.Request) string {
	scheme, token, ok := strings.Cut(r.Header.Get("Authorization"), " ")
	if !ok || !strings.EqualFold(scheme, "Bearer") {
		return ""
	}
	return strings.TrimSpace(token)
}

// grantsOf are the provider App tokens of r, by canonical header name.
func grantsOf(r *http.Request) map[string]string {
	grants := map[string]string{}
	for name, values := range r.Header {
		if strings.HasPrefix(name, textproto.CanonicalMIMEHeaderKey(GrantHeaderPrefix)) && len(values) > 0 && values[0] != "" {
			grants[name] = values[0]
		}
	}
	return grants
}
