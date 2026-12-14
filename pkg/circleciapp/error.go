package circleciapp

import (
	"errors"
	"net/http"

	"github.com/giantswarm/microerror"
	"github.com/google/go-github/v93/github"
)

var projectNotFoundError = &microerror.Error{
	Kind: "projectNotFoundError",
}

// IsProjectNotFound asserts projectNotFoundError: CircleCI knows no project
// for the repository.
func IsProjectNotFound(err error) bool {
	return microerror.Cause(err) == projectNotFoundError
}

var hasConfigError = &microerror.Error{
	Kind: "hasConfigError",
}

// IsHasConfig asserts hasConfigError: Stop refused a repository whose
// default branch carries a CircleCI configuration that is not declared
// template content.
func IsHasConfig(err error) bool {
	return microerror.Cause(err) == hasConfigError
}

var hooksRefusedError = &microerror.Error{
	Kind: "hooksRefusedError",
}

// IsHooksRefused asserts hooksRefusedError: GitHub refused Stop the
// repository's webhooks (their read, before any write, or the delete of
// CircleCI's), and the OAuth pipeline still builds.
func IsHooksRefused(err error) bool {
	return microerror.Cause(err) == hooksRefusedError
}

// IsGitHubRefused says GitHub refused the request (403, or 404 for what the
// identity may not see: a repository's webhooks and deploy keys take a
// repository admin).
func IsGitHubRefused(err error) bool {
	var e *github.ErrorResponse
	return errors.As(err, &e) && e.Response != nil && (e.Response.StatusCode == http.StatusForbidden || e.Response.StatusCode == http.StatusNotFound)
}

var noConfigError = &microerror.Error{
	Kind: "noConfigError",
}

// IsNoConfig asserts noConfigError: the repository's default branch carries
// no CircleCI configuration.
func IsNoConfig(err error) bool {
	return microerror.Cause(err) == noConfigError
}
