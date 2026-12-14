package circleciapp

import (
	"context"
	"fmt"
	"strconv"

	"github.com/giantswarm/microerror"
	"github.com/google/go-github/v93/github"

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
	// DeletedHooks are CircleCI's webhooks (reconcile.IsCircleCIHook) Stop
	// removed from the repository: an OAuth project builds through them.
	DeletedHooks []*github.Hook
	// DeletedKeys are CircleCI's deploy keys (reconcile.IsCircleCIDeployKey)
	// Stop removed: the OAuth pipeline's checkout.
	DeletedKeys []*github.Key
	// KeysUnremoved is why CircleCI's deploy keys could not be read or
	// removed, or were kept, empty when they were removed or there were
	// none. The webhook is what builds: without it the key builds nothing.
	KeysUnremoved string
	// KeysUnread says the deploy keys were never listed (refused, or kept
	// beside a working App pipeline): KeysUnremoved names no key that is
	// known to be there.
	KeysUnread bool
	// DeleteRefused says CircleCI refused a delete, not a read: the login
	// lacks Write access, where a refused read is the project's access.
	DeleteRefused bool
}

// Stop makes CircleCI stop building a repository it has nothing to build
// in, as the person, so a push starts no pipeline and posts no failing
// status ("No configuration was found in your project"). It is the fix of
// the reconciler's advisory circleci-pipeline-orphaned. The repository's own
// pipelines (PipelineDefinition.OwnRepository) are stopped:
//
//   - a GitHub App definition whose configuration and checkout are this
//     repository has its enabled triggers deleted on CircleCI, unless it
//     reads a configuration file other than .circleci/config.yml
//     (.circleci/build.yml, say) that the default branch carries: a working
//     pipeline, kept;
//   - the OAuth definition is stopped as CircleCI's own "Stop Building"
//     does: CircleCI's webhook (reconcile.IsCircleCIHook) is removed from
//     the repository with the person's GitHub login, and CircleCI's deploy
//     key (reconcile.IsCircleCIDeployKey) after it, unless a kept App
//     pipeline stays. The trigger CircleCI's API lists for the implicit OAuth
//     definition is synthetic: deleting it answers 404 "Trigger not found",
//     so it is never deleted.
//
// The definitions stay, and a disabled trigger is left as it is. A GitHub App
// definition that reads its configuration from, or checks out, another
// repository is a shared pipeline's and is left alone.
//
// A repository whose default branch carries .circleci/config.yml has a
// pipeline to build, and is IsHasConfig before any write, unless its
// team-file entry declares that configuration template content
// (gen.ci.templateContent). Webhooks GitHub refuses the person (they take a
// repository admin) are IsHooksRefused, before any write. Deploy keys GitHub
// refuses are noted in KeysUnremoved, not an error: the webhook is what
// builds. A project CircleCI does not know is no error, and nothing is
// written; Stop never follows a repository. A CircleCI login that granted
// Read access only is refused with circleciclient.IsForbidden on the first
// trigger delete. An error after the first write returns the result with it,
// so the caller can name what is already gone.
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
	// The webhooks are read before any write: without them an OAuth
	// project cannot be stopped, and nothing is half done.
	hooks, err := gh.CircleCIHooks(ctx, owner, repo)
	switch {
	case IsGitHubRefused(err):
		return result, microerror.Maskf(hooksRefusedError, "GitHub refused the webhooks of %s/%s (%v): stopping an OAuth follow removes CircleCI's webhook, which takes a repository admin's GitHub login; nothing was changed", owner, repo, err)
	case err != nil:
		return result, microerror.Mask(fmt.Errorf("reading the webhooks of %s/%s: %w", owner, repo, err))
	}
	// Every error from here on returns the result with it: the triggers
	// deleted before it are gone, and the caller names them.
	repoID := strconv.FormatInt(id, 10)
	for _, d := range defs {
		if !d.OwnRepository(repoID) || !d.GitHubApp() {
			continue // a shared pipeline's; the OAuth one is its webhook's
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
	for _, h := range hooks {
		err := gh.DeleteHook(ctx, owner, repo, h.GetID())
		switch {
		case IsGitHubRefused(err):
			return result, microerror.Maskf(hooksRefusedError, "GitHub refused deleting CircleCI's webhook %d of %s/%s (%v): it takes a repository admin's GitHub login with write access to webhooks; the OAuth pipeline still builds, and what was removed before is listed above", h.GetID(), owner, repo, err)
		case err != nil:
			return result, microerror.Mask(fmt.Errorf("deleting CircleCI's webhook %d of %s/%s: %w", h.GetID(), owner, repo, err))
		}
		result.DeletedHooks = append(result.DeletedHooks, h)
	}
	if len(result.Kept) > 0 {
		// A kept App pipeline checks out through the App, but the key is
		// left to it all the same: Stop removes nothing a working pipeline
		// might read.
		result.KeysUnremoved = "any is kept beside the working GitHub App pipeline"
		result.KeysUnread = true
		return result, nil
	}
	keys, err := gh.CircleCIDeployKeys(ctx, owner, repo)
	switch {
	case IsGitHubRefused(err):
		result.KeysUnremoved = "GitHub refused the deploy keys: " + err.Error()
		result.KeysUnread = true
		return result, nil
	case err != nil:
		return result, microerror.Mask(fmt.Errorf("reading the deploy keys of %s/%s: %w", owner, repo, err))
	}
	for _, k := range keys {
		err := gh.DeleteKey(ctx, owner, repo, k.GetID())
		switch {
		case IsGitHubRefused(err):
			result.KeysUnremoved = fmt.Sprintf("GitHub refused deleting the deploy key %d: %v", k.GetID(), err)
			return result, nil
		case err != nil:
			return result, microerror.Mask(fmt.Errorf("deleting CircleCI's deploy key %d of %s/%s: %w", k.GetID(), owner, repo, err))
		}
		result.DeletedKeys = append(result.DeletedKeys, k)
	}
	return result, nil
}

// Stopped says Stop removed anything.
func (r *StopResult) Stopped() bool {
	return len(r.Deleted) > 0 || len(r.DeletedHooks) > 0 || len(r.DeletedKeys) > 0
}
