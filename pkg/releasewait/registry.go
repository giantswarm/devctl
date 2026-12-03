package releasewait

import (
	"context"
	"errors"
	"fmt"
	"net/http"

	"github.com/google/go-containerregistry/pkg/authn"
	"github.com/google/go-containerregistry/pkg/name"
	"github.com/google/go-containerregistry/pkg/v1/remote"
	"github.com/google/go-containerregistry/pkg/v1/remote/transport"

	"github.com/giantswarm/devctl/v8/pkg/agentcli"
)

// RegistryProber probes OCI registries with go-containerregistry: the public
// registry anonymously, so a stale docker login cannot produce a false
// UNAUTHORIZED for a public artifact; the private registry with Keychain,
// the docker keychain on a laptop.
type RegistryProber struct {
	// Endpoints name the registries and whether they speak plain HTTP.
	Endpoints agentcli.Endpoints
	// Keychain answers the private registry; nil reads it anonymously. The
	// caller hands it in: nothing here reads the docker keychain.
	Keychain authn.Keychain
	// Transport sends the requests; nil means the default.
	Transport http.RoundTripper
}

// The registry error codes that mean "not there yet": the manifest is
// unknown, or the repository does not exist because nothing was pushed to
// it yet (a first release).
var missingCodes = []transport.ErrorCode{transport.ManifestUnknownErrorCode, transport.NameUnknownErrorCode}

// Probe implements [Prober].
func (p RegistryProber) Probe(ctx context.Context, artifact Artifact) (string, bool, error) {
	var nameOpts []name.Option
	if p.Endpoints.RegistryInsecure {
		nameOpts = append(nameOpts, name.Insecure)
	}
	ref, err := name.ParseReference(artifact.Reference, nameOpts...)
	if err != nil {
		return "", false, fmt.Errorf("%q is not a registry reference: %w", artifact.Reference, err)
	}

	opts := []remote.Option{remote.WithContext(ctx)}
	if p.Transport != nil {
		opts = append(opts, remote.WithTransport(p.Transport))
	}
	if artifact.private && p.Keychain != nil {
		opts = append(opts, remote.WithAuthFromKeychain(p.Keychain))
	} else {
		opts = append(opts, remote.WithAuth(authn.Anonymous))
	}

	head, err := remote.Head(ref, opts...)
	if err == nil {
		return head.Digest.String(), true, nil
	}
	// A HEAD has no body to say what went wrong, and an edge in front of the
	// registry may answer it without a header the descriptor needs, or not
	// know a tag it serves to a pull. The GET of the manifest a pull sends
	// decides: available when it answers, missing or refused when it says so.
	got, err := remote.Get(ref, opts...)
	if err == nil {
		return got.Digest.String(), true, nil
	}
	var terr *transport.Error
	if !errors.As(err, &terr) {
		return "", false, err
	}
	for _, diagnostic := range terr.Errors {
		for _, code := range missingCodes {
			if diagnostic.Code == code {
				return "", false, nil
			}
		}
	}
	if terr.StatusCode == http.StatusNotFound && len(terr.Errors) == 0 {
		// A 404 without an error body is the manifest missing.
		return "", false, nil
	}
	answer := &RegistryAnswerError{Reference: artifact.Reference, Status: terr.StatusCode}
	if len(terr.Errors) > 0 {
		answer.Code = string(terr.Errors[0].Code)
	}
	switch {
	case (terr.StatusCode == http.StatusUnauthorized || terr.StatusCode == http.StatusForbidden) && artifact.private && p.Keychain == nil:
		answer.anonymousDenied = true
		answer.Hint = "the private registry refused an anonymous read, and no registry credentials were handed in"
	case terr.StatusCode == http.StatusUnauthorized && artifact.private:
		answer.Hint = fmt.Sprintf("the private registry refused the docker keychain's credentials; run `docker login %s`", ref.Context().RegistryStr())
	case terr.StatusCode == http.StatusUnauthorized:
		answer.Hint = "the public registry refused an anonymous read; the artifact is not public"
	case terr.StatusCode == http.StatusForbidden:
		answer.Hint = "the registry denied the read"
	}
	return "", false, answer
}
