package properties

import (
	"context"
	"fmt"
	"io"

	"github.com/giantswarm/microerror"
	"github.com/google/go-github/v94/github"
	"github.com/sirupsen/logrus"
	"github.com/spf13/cobra"

	"github.com/giantswarm/devctl/v8/cmd/repo/internal/engine"
)

type property struct {
	Name  string
	Value string
}

type runner struct {
	flag   *flag
	logger *logrus.Logger
	stdout io.Writer
	stderr io.Writer
}

func (r *runner) Run(cmd *cobra.Command, args []string) error {
	if err := r.flag.Validate(); err != nil {
		return microerror.Mask(err)
	}
	r.logger.SetOutput(r.stderr)

	owner, repo, err := engine.Slug(args[0], "")
	if err != nil {
		return microerror.Mask(err)
	}
	client, err := engine.GitHubClient(r.logger, r.flag.GithubTokenEnvVar, false, nil)
	if err != nil {
		return microerror.Mask(err)
	}
	desired, _ := parseSet(r.flag.Set)

	return microerror.Mask(reconcileProperties(cmd.Context(), client.GetUnderlyingClient(cmd.Context()), r.stdout, owner, repo, desired, r.flag.Update))
}

// reconcileProperties prints each desired property's drift and, with update,
// writes the drifted values in one request.
func reconcileProperties(ctx context.Context, gh *github.Client, w io.Writer, owner, repo string, desired []property, update bool) error {
	current, _, err := gh.Repositories.GetAllCustomPropertyValues(ctx, owner, repo)
	if err != nil {
		return microerror.Mask(err)
	}

	drifted := drift(current, desired)
	for _, p := range desired {
		if _, ok := drifted[p.Name]; ok {
			fmt.Fprintf(w, "%s/%s: %s: %q -> %q\n", owner, repo, p.Name, currentValue(current, p.Name), p.Value)
		} else {
			fmt.Fprintf(w, "%s/%s: %s: %q, in sync\n", owner, repo, p.Name, p.Value)
		}
	}
	if !update || len(drifted) == 0 {
		return nil
	}

	var values []*github.CustomPropertyValue
	for _, p := range desired {
		if _, ok := drifted[p.Name]; !ok {
			continue
		}
		v := &github.CustomPropertyValue{PropertyName: p.Name}
		if p.Value != "" {
			v.Value = p.Value
		}
		values = append(values, v)
	}
	if _, err := gh.Repositories.CreateOrUpdateCustomProperties(ctx, owner, repo, values); err != nil {
		return microerror.Mask(err)
	}
	fmt.Fprintf(w, "%s/%s: updated %d custom properties\n", owner, repo, len(values))
	return nil
}

// drift returns the names of the desired properties whose current value
// differs. A property without a value reads as the empty string.
func drift(current []*github.CustomPropertyValue, desired []property) map[string]struct{} {
	out := map[string]struct{}{}
	for _, p := range desired {
		if currentValue(current, p.Name) != p.Value {
			out[p.Name] = struct{}{}
		}
	}
	return out
}

func currentValue(current []*github.CustomPropertyValue, name string) string {
	for _, c := range current {
		if c.PropertyName != name || c.Value == nil {
			continue
		}
		switch v := c.Value.(type) {
		case string:
			return v
		default:
			return fmt.Sprint(v)
		}
	}
	return ""
}
