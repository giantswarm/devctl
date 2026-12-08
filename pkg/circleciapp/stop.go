package circleciapp

import (
	"context"
	"fmt"
	"strconv"

	"github.com/giantswarm/microerror"

	"github.com/giantswarm/devctl/v8/pkg/circleciclient"
)

// StoppedTrigger is a trigger Stop deleted, with the pipeline definition it
// belonged to.
type StoppedTrigger struct {
	Definition circleciclient.PipelineDefinition
	TriggerID  string
}

// StopResult is what Stop found and did.
type StopResult struct {
	// Branch is the repository's default branch, read for its CircleCI
	// configuration.
	Branch string
	// ProjectFound says CircleCI knows a project for the repository;
	// ProjectID is its id.
	ProjectFound bool
	ProjectID    string
	// Deleted are the enabled triggers Stop deleted, empty when the project
	// had none: nothing built the repository.
	Deleted []StoppedTrigger
	// Kept are the repository's GitHub App definitions whose configuration
	// file, another than .circleci/config.yml, is on the default branch:
	// working pipelines, whose triggers Stop leaves alone.
	Kept []circleciclient.PipelineDefinition
	// DeleteRefused says CircleCI refused a delete, not a read: the login
	// lacks Write access, where a refused read is the project's access.
	DeleteRefused bool
}

// Stop makes CircleCI stop building a repository it has nothing to build
// in, as the person: every enabled trigger of the repository's own
// pipelines is deleted (PipelineDefinition.OwnRepository: the OAuth
// definition, and GitHub App definitions whose configuration and checkout
// are this repository), so a push
// starts no pipeline and posts no failing status ("No configuration was
// found in your project"). It is the fix of the reconciler's advisory
// circleci-pipeline-orphaned. The definitions stay, and a disabled trigger
// is left as it is: neither builds anything. A GitHub App definition that
// reads its configuration from, or checks out, another repository is a
// shared pipeline's and is left alone: the repository carries no
// configuration of its own and is built all the same. So is the
// repository's own GitHub App definition reading a configuration file other
// than .circleci/config.yml (.circleci/build.yml, say) that the default
// branch carries: a working pipeline. One whose file is missing too is
// stopped. An error after the first delete returns the result with it, so
// the caller can name the triggers already gone.
//
// A repository whose default branch carries .circleci/config.yml has a
// pipeline to build, and is IsHasConfig before any write, unless its
// team-file entry declares that configuration template content
// (gen.ci.templateContent). A project CircleCI does not know, or one
// without an enabled trigger, is no error: nothing builds the repository,
// and nothing is written. Stop never follows a repository: unlike Ensure, a
// project CircleCI does not know stays unknown. A login that granted Read
// access only is refused with circleciclient.IsForbidden on the first
// delete.
func Stop(ctx context.Context, ci CircleCI, gh GitHub, owner, repo string) (*StopResult, error) {
	id, branch, err := gh.Repository(ctx, owner, repo)
	if err != nil {
		return nil, microerror.Mask(fmt.Errorf("reading %s/%s on GitHub: %w", owner, repo, err))
	}
	config, err := gh.HasConfig(ctx, owner, repo, branch)
	if err != nil {
		return nil, microerror.Mask(fmt.Errorf("reading %s of %s/%s: %w", circleciclient.ConfigFile, owner, repo, err))
	}
	if config {
		template, err := gh.TemplateContent(ctx, owner, repo)
		if err != nil {
			return nil, microerror.Mask(fmt.Errorf("reading the team-file entry of %s/%s: %w", owner, repo, err))
		}
		if !template {
			return nil, microerror.Maskf(hasConfigError, "%s/%s carries %s on %s and its entry does not declare it template content (gen.ci.templateContent): CircleCI has a pipeline to build, nothing is stopped", owner, repo, circleciclient.ConfigFile, branch)
		}
	}
	result := &StopResult{Branch: branch}
	project, err := ci.GetProject(ctx, owner, repo)
	switch {
	case circleciclient.IsNotFound(err):
		return result, nil
	case err != nil:
		return result, microerror.Mask(err)
	}
	result.ProjectFound, result.ProjectID = true, project.ID
	defs, err := ci.ListPipelineDefinitions(ctx, project.ID)
	if err != nil {
		return result, microerror.Mask(err)
	}
	// Every error from here on returns the result with it: the triggers
	// deleted before it are gone, and the caller names them.
	repoID := strconv.FormatInt(id, 10)
	for _, d := range defs {
		if !d.OwnRepository(repoID) {
			continue
		}
		if path := d.ConfigPath(); path != circleciclient.ConfigFile {
			// A configuration of its own path: the pipeline works while the
			// branch carries it, whatever .circleci/config.yml says.
			found, err := gh.HasFile(ctx, owner, repo, branch, path)
			if err != nil {
				return result, microerror.Mask(fmt.Errorf("reading %s of %s/%s: %w", path, owner, repo, err))
			}
			if found {
				result.Kept = append(result.Kept, d)
				continue
			}
		}
		triggers, err := ci.ListTriggers(ctx, project.ID, d.ID)
		if err != nil {
			return result, microerror.Mask(err)
		}
		for _, t := range triggers {
			if t.Disabled {
				continue
			}
			if err := ci.DeleteTrigger(ctx, project.ID, t.ID); err != nil {
				result.DeleteRefused = circleciclient.IsForbidden(err)
				return result, microerror.Mask(err)
			}
			result.Deleted = append(result.Deleted, StoppedTrigger{Definition: d, TriggerID: t.ID})
		}
	}
	return result, nil
}
