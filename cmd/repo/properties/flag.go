package properties

import (
	"strings"

	"github.com/giantswarm/microerror"
	"github.com/spf13/cobra"

	"github.com/giantswarm/devctl/v8/cmd/repo/internal/engine"
)

type flag struct {
	GithubTokenEnvVar string
	Update            bool
	Set               []string
}

func (f *flag) Init(cmd *cobra.Command) {
	cmd.PersistentFlags().StringVar(&f.GithubTokenEnvVar, "github-token-envvar", engine.DefaultGitHubEnvVar, "Environment variable name for Github token.")
	cmd.Flags().BoolVar(&f.Update, "update", false, "Write the values that differ; without it the drift is printed and nothing changes.")
	cmd.Flags().StringArrayVar(&f.Set, "set", nil, "Custom property value as NAME=VALUE. Repeatable.")
}

func (f *flag) Validate() error {
	if len(f.Set) == 0 {
		return microerror.Maskf(invalidFlagError, "--set must be given at least once")
	}
	_, err := parseSet(f.Set)
	return microerror.Mask(err)
}

// parseSet turns NAME=VALUE pairs into properties, in the order given.
func parseSet(set []string) ([]property, error) {
	var props []property
	seen := map[string]bool{}
	for _, s := range set {
		name, value, ok := strings.Cut(s, "=")
		name = strings.TrimSpace(name)
		if !ok || name == "" {
			return nil, microerror.Maskf(invalidFlagError, "--set %q: want NAME=VALUE", s)
		}
		if seen[name] {
			return nil, microerror.Maskf(invalidFlagError, "--set names %q more than once", name)
		}
		seen[name] = true
		props = append(props, property{Name: name, Value: value})
	}
	return props, nil
}
