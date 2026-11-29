package githubclient

import (
	"errors"

	"github.com/giantswarm/microerror"
)

var executionError = &microerror.Error{
	Kind: "executionError",
}

// graphQLServerError is an HTTP 5xx from a GraphQL operation. A read
// can repeat the same query and variables after a backoff.
var graphQLServerError = &microerror.Error{Kind: "graphQLServerError"}

// IsExecution reports whether GitHub failed to execute an operation.
func IsExecution(err error) bool {
	return errors.Is(err, executionError) || errors.Is(err, graphQLServerError)
}

var notFoundError = &microerror.Error{
	Kind: "notFoundError",
}

// IsNotFound asserts notFoundError.
func IsNotFound(err error) bool {
	return microerror.Cause(err) == notFoundError
}

// NotFound is the error of a read GitHub answers 404, what IsNotFound
// asserts: for a GitHub of its own, a test double, to answer as the client.
func NotFound(format string, args ...any) error {
	return microerror.Maskf(notFoundError, format, args...)
}

var invalidConfigError = &microerror.Error{
	Kind: "invalidConfigError",
}

// IsInvalidConfig asserts invalidConfigError.
func IsInvalidConfig(err error) bool {
	return microerror.Cause(err) == invalidConfigError
}

var installationNotFoundError = &microerror.Error{
	Kind: "installationNotFoundError",
}

// IsInstallationNotFound asserts installationNotFoundError.
func IsInstallationNotFound(err error) bool {
	return microerror.Cause(err) == installationNotFoundError
}

var prMergeTimeoutError = &microerror.Error{
	Kind: "prMergeTimeoutError",
}

// IsPRMergeTimeout asserts prMergeTimeoutError.
func IsPRMergeTimeout(err error) bool {
	return microerror.Cause(err) == prMergeTimeoutError
}
