package circleciapp

import "github.com/giantswarm/microerror"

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

var noConfigError = &microerror.Error{
	Kind: "noConfigError",
}

// IsNoConfig asserts noConfigError: the repository's default branch carries
// no CircleCI configuration.
func IsNoConfig(err error) bool {
	return microerror.Cause(err) == noConfigError
}
