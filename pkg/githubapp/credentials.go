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
	"io"
	"net/http"
	"net/url"
	"strconv"
	"time"
)

// Credentials are what GitHub's manifest conversion answers: the App and
// its credentials, which stay in this process until the vault holds them.
type Credentials struct {
	ID            int64   `json:"id"`
	Slug          string  `json:"slug"`
	Name          string  `json:"name"`
	ClientID      string  `json:"client_id"`
	ClientSecret  string  `json:"client_secret"`
	WebhookSecret *string `json:"webhook_secret"`
	PEM           string  `json:"pem"`
	HTMLURL       string  `json:"html_url"`
}

// fields are the vault item's fields of the App: the configuration as text,
// the credentials concealed, the webhook secret only when the App has one.
func (c *Credentials) fields() []Field {
	fields := []Field{
		{Label: FieldAppID, Value: strconv.FormatInt(c.ID, 10)},
		{Label: FieldClientID, Value: c.ClientID},
		{Label: FieldSlug, Value: c.Slug},
		{Label: FieldClientSecret, Value: c.ClientSecret, Secret: true},
		{Label: FieldPrivateKey, Value: c.PEM, Secret: true},
	}
	if c.WebhookSecret != nil && *c.WebhookSecret != "" {
		fields = append(fields, Field{Label: FieldWebhookSecret, Value: *c.WebhookSecret, Secret: true})
	}
	return fields
}

// convert turns the redirect's one-time code into the App and its
// credentials with GitHub's conversion, which takes no token: the code is
// the credential. No error carries the code or any part of the answer.
func convert(ctx context.Context, client *http.Client, api, code string) (*Credentials, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, api+"app-manifests/"+url.PathEscape(code)+"/conversions", nil)
	if err != nil {
		return nil, errors.New("the conversion: no request")
	}
	req.Header.Set("Accept", "application/vnd.github+json")
	req.Header.Set("X-GitHub-Api-Version", "2022-11-28")
	resp, err := client.Do(req)
	if err != nil {
		// the request's URL carries the code: only the cause travels
		var uerr *url.Error
		if errors.As(err, &uerr) {
			err = uerr.Err
		}
		return nil, fmt.Errorf("the conversion: %w", err)
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusCreated {
		return nil, fmt.Errorf("the conversion: GitHub answered HTTP %d: %s", resp.StatusCode, githubMessage(resp.Body))
	}
	var c Credentials
	if err := json.NewDecoder(io.LimitReader(resp.Body, 1<<20)).Decode(&c); err != nil {
		return nil, errors.New("the conversion: GitHub's answer is no App")
	}
	if c.ID == 0 || c.Slug == "" || c.ClientID == "" || c.ClientSecret == "" || c.PEM == "" {
		return nil, errors.New("the conversion: GitHub's answer lacks the App's id, slug, client id, client secret or private key")
	}
	return &c, nil
}

// githubMessage is the message of GitHub's error answer, bounded; never the
// body itself, which could carry a value.
func githubMessage(body io.Reader) string {
	var e struct {
		Message string `json:"message"`
	}
	if json.NewDecoder(io.LimitReader(body, 4096)).Decode(&e) != nil || e.Message == "" {
		return "no message"
	}
	if len(e.Message) > 200 {
		return e.Message[:200] + "…"
	}
	return e.Message
}

// parseKey reads an App's private key, as GitHub answers it (PKCS #1) or as
// PKCS #8.
func parseKey(text string) (*rsa.PrivateKey, error) {
	block, _ := pem.Decode([]byte(text))
	if block == nil {
		return nil, errors.New("the App's private key is no PEM block")
	}
	if key, err := x509.ParsePKCS1PrivateKey(block.Bytes); err == nil {
		return key, nil
	}
	k, err := x509.ParsePKCS8PrivateKey(block.Bytes)
	if err != nil {
		return nil, errors.New("the App's private key is no RSA key")
	}
	key, ok := k.(*rsa.PrivateKey)
	if !ok {
		return nil, errors.New("the App's private key is no RSA key")
	}
	return key, nil
}

// appJWT is the App's own token: RS256, issued a minute ago against clock
// drift, good for nine minutes.
func appJWT(appID int64, key *rsa.PrivateKey, now time.Time) (string, error) {
	header := base64.RawURLEncoding.EncodeToString([]byte(`{"alg":"RS256","typ":"JWT"}`))
	claims, err := json.Marshal(map[string]any{"iat": now.Add(-time.Minute).Unix(), "exp": now.Add(9 * time.Minute).Unix(), "iss": strconv.FormatInt(appID, 10)})
	if err != nil {
		return "", err
	}
	signing := header + "." + base64.RawURLEncoding.EncodeToString(claims)
	sum := sha256.Sum256([]byte(signing))
	sig, err := rsa.SignPKCS1v15(rand.Reader, key, crypto.SHA256, sum[:])
	if err != nil {
		return "", err
	}
	return signing + "." + base64.RawURLEncoding.EncodeToString(sig), nil
}

// appTransport authenticates every request as the App, with a JWT signed
// for it, so that a long wait never outlives its token.
type appTransport struct {
	id   int64
	key  *rsa.PrivateKey
	base http.RoundTripper
}

func (t *appTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	token, err := appJWT(t.id, t.key, time.Now())
	if err != nil {
		return nil, err
	}
	r := req.Clone(req.Context())
	r.Header.Set("Authorization", "Bearer "+token)
	return t.base.RoundTrip(r)
}
