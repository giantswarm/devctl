package mcpserver

import (
	"context"
	"encoding/base64"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/coreos/go-oidc/v3/oidc"
)

// DefaultCallerAudience is devctl's own client at the issuer, the audience
// a caller's token must name.
const DefaultCallerAudience = "devctl"

// DefaultCallerSkew is how far a token's exp and nbf may be off the
// server's clock.
const DefaultCallerSkew = 30 * time.Second

// Principal is the caller a verified token names: an organization's
// principal client acting as itself.
type Principal struct {
	// Organization is the App's organization, which the client stands for.
	Organization string
	// Client is the principal client, the token's azp.
	Client string
}

// CallerTokens verify the bearer token of the organization's principal's
// every MCP request: an ID token of the Dex at Issuer that an organization's
// principal client got as itself (client credentials) for devctl's
// audience. The calling organization comes from this token alone, never
// from an argument, a header or a repository's owner.
//
// A token passes when its signature verifies against the issuer's keys
// (OIDC discovery and its JWKS), iss is Issuer, aud contains Audience, exp
// and nbf are current within Skew, azp is one of Clients, and sub is Dex's
// subject of that client acting as itself ([DexClientSubject]), so a person
// who signed in through the client is refused.
type CallerTokens struct {
	// Issuer is the Dex's issuer URL. Required.
	Issuer string
	// Audience is devctl's client at the issuer; empty is
	// DefaultCallerAudience.
	Audience string
	// Clients are the organization's principal clients. Required.
	Clients []string
	// Organization is the App's organization, which Clients stand for.
	// Required.
	Organization string
	// Algorithms are the signing algorithms accepted; empty is RS256.
	Algorithms []string
	// Skew is the tolerance of exp and nbf; zero is DefaultCallerSkew.
	Skew time.Duration
	// Client reads the issuer's discovery document and keys; nil is a
	// client with a 10 s timeout.
	Client *http.Client
	// Now is the clock; nil is time.Now.
	Now func() time.Time

	mu       sync.Mutex
	verifier *oidc.IDTokenVerifier
}

// Check says whether the configuration is complete.
func (c *CallerTokens) Check() error {
	var missing []string
	if c.Issuer == "" {
		missing = append(missing, "the issuer")
	}
	if len(c.Clients) == 0 || slices.Contains(c.Clients, "") {
		missing = append(missing, "the organization's principal clients")
	}
	if c.Organization == "" {
		missing = append(missing, "the organization")
	}
	if len(missing) > 0 {
		return fmt.Errorf("serving the organization's principal needs %s to verify every caller's token", strings.Join(missing, ", "))
	}
	return nil
}

// claimed says whether raw, unverified, names one of Clients as its azp:
// the token claims to be the principal's, so it must verify as one. It
// only picks the proof a request owes: a token that claims and does not
// verify is refused, and one that does not claim is no principal's.
func (c *CallerTokens) claimed(raw string) bool {
	parts := strings.Split(raw, ".")
	if len(parts) != 3 {
		return false
	}
	payload, err := base64.RawURLEncoding.DecodeString(strings.TrimRight(parts[1], "="))
	if err != nil {
		return false
	}
	var claims struct {
		AZP string `json:"azp"`
	}
	if json.Unmarshal(payload, &claims) != nil || claims.AZP == "" {
		return false
	}
	return slices.Contains(c.Clients, claims.AZP)
}

// DexClientSubject is the sub Dex gives a client's own token (client
// credentials): base64url, unpadded, of the protobuf message
// IDTokenSubject{user_id: client} with no conn_id, its bytes 0x0a, the
// varint length of client, and client.
func DexClientSubject(client string) string {
	b := []byte{0x0a}
	b = binary.AppendUvarint(b, uint64(len(client)))
	b = append(b, client...)
	return base64.RawURLEncoding.EncodeToString(b)
}

// callerError is a token refused, or one the issuer could not be asked
// about, with the HTTP status of the answer.
type callerError struct {
	status int
	reason string
}

func (e *callerError) Error() string { return e.reason }

func unverified(format string, args ...any) error {
	return &callerError{status: http.StatusUnauthorized, reason: fmt.Sprintf(format, args...)}
}

// Verify verifies raw and returns the principal it names.
func (c *CallerTokens) Verify(ctx context.Context, raw string) (Principal, error) {
	verifier, err := c.verifierOf(ctx)
	if err != nil {
		return Principal{}, err
	}
	token, err := verifier.Verify(ctx, raw)
	if err != nil {
		return Principal{}, unverified("the token does not verify: %v", err)
	}
	var claims struct {
		AZP string   `json:"azp"`
		NBF *float64 `json:"nbf"`
	}
	if err := token.Claims(&claims); err != nil {
		return Principal{}, unverified("the token's claims do not decode: %v", err)
	}
	now, skew := c.now(), c.skew()
	switch {
	case token.Expiry.IsZero():
		return Principal{}, unverified("the token has no exp")
	case !now.Before(token.Expiry.Add(skew)):
		return Principal{}, unverified("the token expired at %s", token.Expiry.UTC().Format(time.RFC3339))
	case claims.NBF != nil && now.Add(skew).Before(time.Unix(int64(*claims.NBF), 0)):
		return Principal{}, unverified("the token is not valid before %s", time.Unix(int64(*claims.NBF), 0).UTC().Format(time.RFC3339))
	case !slices.Contains(c.Clients, claims.AZP):
		return Principal{}, unverified("the token's azp %q is none of the principal clients of the organization %s", claims.AZP, c.Organization)
	case token.Subject != DexClientSubject(claims.AZP):
		return Principal{}, unverified("the token's sub is not the client %s acting as itself: a person signed in through it is refused", claims.AZP)
	}
	return Principal{Organization: c.Organization, Client: claims.AZP}, nil
}

// verifierOf is the verifier of the issuer, its discovery read once it
// answers; until then every request asks again.
func (c *CallerTokens) verifierOf(ctx context.Context) (*oidc.IDTokenVerifier, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.verifier != nil {
		return c.verifier, nil
	}
	client := c.Client
	if client == nil {
		client = &http.Client{Timeout: 10 * time.Second}
	}
	provider, err := oidc.NewProvider(oidc.ClientContext(ctx, client), c.Issuer)
	if err != nil {
		var mismatch *oidc.IssuerMismatchError
		if errors.As(err, &mismatch) {
			return nil, unverified("the issuer %s names itself %s in its discovery document", c.Issuer, mismatch.Discovered)
		}
		return nil, &callerError{status: http.StatusServiceUnavailable, reason: fmt.Sprintf("reading the discovery document of %s: %v", c.Issuer, err)}
	}
	algorithms := c.Algorithms
	if len(algorithms) == 0 {
		algorithms = []string{oidc.RS256}
	}
	c.verifier = provider.Verifier(&oidc.Config{
		ClientID:             c.audience(),
		SupportedSigningAlgs: algorithms,
		// exp and nbf are checked with the skew: the verifier allows none
		// on exp and five minutes on nbf.
		SkipExpiryCheck: true,
		Now:             c.Now,
	})
	return c.verifier, nil
}

func (c *CallerTokens) now() time.Time {
	if c.Now == nil {
		return time.Now()
	}
	return c.Now()
}

func (c *CallerTokens) skew() time.Duration {
	if c.Skew <= 0 {
		return DefaultCallerSkew
	}
	return c.Skew
}

type principalKey struct{}

// principalFrom is the principal the request's token named, if any.
func principalFrom(ctx context.Context) (Principal, bool) {
	p, ok := ctx.Value(principalKey{}).(Principal)
	return p, ok
}

// verifyCallers answers every request whose bearer token does not verify
// 401, and 503 while the issuer does not answer, before any tool runs; a
// request that verifies goes on to next with its principal.
func (s *Server) verifyCallers(callers *CallerTokens, next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw := bearerOf(r)
		var principal Principal
		err := unverified("no bearer token: this devctl server answers an organization's principal only, with its token for %s", callers.audience())
		if raw != "" {
			principal, err = callers.Verify(r.Context(), raw)
		}
		if err != nil {
			status := http.StatusUnauthorized
			var refused *callerError
			if errors.As(err, &refused) {
				status = refused.status
			}
			s.logger.LogAttrs(r.Context(), slog.LevelWarn, "caller refused", slog.Int("status", status), slog.String("reason", err.Error()))
			if status == http.StatusUnauthorized {
				w.Header().Set("WWW-Authenticate", `Bearer error="invalid_token"`)
			}
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(status)
			_ = json.NewEncoder(w).Encode(map[string]string{"message": err.Error()})
			return
		}
		next.ServeHTTP(w, r.WithContext(context.WithValue(r.Context(), principalKey{}, principal)))
	})
}

func (c *CallerTokens) audience() string {
	if c.Audience == "" {
		return DefaultCallerAudience
	}
	return c.Audience
}
