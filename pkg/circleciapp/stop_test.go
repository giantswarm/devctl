package circleciapp

import (
	"context"
	"testing"

	"github.com/google/go-github/v93/github"
	"github.com/stretchr/testify/require"

	"github.com/giantswarm/devctl/v8/pkg/circleciclient"
)

// oauthFollowed is giantswarm/github as it was found: an OAuth project,
// CircleCI's webhook and deploy key on the repository, beside an unrelated
// webhook and deploy key.
func oauthFollowed() (*fakeCircleCI, *fakeGitHub) {
	ci := newFake(oauthDef())
	ci.triggers["oauth"] = []circleciclient.Trigger{{ID: "63747ac6-daf2-5dbb-8432-45171178790f"}}
	gh := &fakeGitHub{
		noConfig: true,
		hooks:    []*github.Hook{{ID: new(int64(260787640)), Config: &github.HookConfig{URL: new("https://webhook.zenhub.com/webhook/github/v2")}}, circleCIHook()},
		keys:     []*github.Key{{ID: new(int64(1)), Title: new("deploy")}, circleCIKey()},
	}
	return ci, gh
}

// TestStopRefusesARepositoryWithConfig: a default branch carrying
// .circleci/config.yml has a pipeline to build, and Stop writes nothing.
func TestStopRefusesARepositoryWithConfig(t *testing.T) {
	ci, gh := oauthFollowed()
	gh.noConfig = false
	_, err := Stop(context.Background(), ci, gh, "giantswarm", "sample")
	require.True(t, IsHasConfig(err), "%v", err)
	require.Empty(t, ci.writes)
	require.Empty(t, gh.deleted)
}

// TestStopAnOAuthFollow: an OAuth project is stopped on GitHub, as
// CircleCI's "Stop Building" does: CircleCI's webhook, then its deploy key.
// Its synthetic trigger is never deleted (CircleCI answers 404), the other
// webhook and key stay, and a second run finds nothing to stop.
func TestStopAnOAuthFollow(t *testing.T) {
	ci, gh := oauthFollowed()
	result, err := Stop(context.Background(), ci, gh, "giantswarm", "sample")
	require.NoError(t, err)
	require.True(t, result.Stopped())
	require.Empty(t, result.Deleted)
	require.Empty(t, ci.writes, "no trigger is deleted on CircleCI")
	require.Equal(t, []string{"hook 720499358", "key 172066078"}, gh.deleted)
	require.Len(t, gh.hooks, 1)
	require.Len(t, gh.keys, 1)

	gh.deleted = nil
	again, err := Stop(context.Background(), ci, gh, "giantswarm", "sample")
	require.NoError(t, err)
	require.False(t, again.Stopped())
	require.Empty(t, gh.deleted)
	require.Empty(t, ci.writes)
}

// TestStopRefusedWebhooks: webhooks GitHub refuses the person refuse the
// stop before any write, App triggers included.
func TestStopRefusedWebhooks(t *testing.T) {
	ci, gh := oauthFollowed()
	ci.defs = append(ci.defs, appDef())
	ci.triggers["app"] = []circleciclient.Trigger{{ID: "all-pushes"}}
	gh.hooksRefused = true
	_, err := Stop(context.Background(), ci, gh, "giantswarm", "sample")
	require.True(t, IsHooksRefused(err), "%v", err)
	require.Empty(t, ci.writes)
	require.Empty(t, gh.deleted)
}

// TestStopRefusedWebhookDelete: webhooks GitHub lets the person read but
// not delete fail the stop with what it takes, the App trigger deleted
// before named in the result.
func TestStopRefusedWebhookDelete(t *testing.T) {
	ci, gh := oauthFollowed()
	ci.defs = append(ci.defs, appDef())
	ci.triggers["app"] = []circleciclient.Trigger{{ID: "all-pushes"}}
	gh.deleteHookRefused = true
	result, err := Stop(context.Background(), ci, gh, "giantswarm", "sample")
	require.True(t, IsHooksRefused(err), "%v", err)
	require.Contains(t, err.Error(), "write access to webhooks")
	require.Len(t, result.Deleted, 1)
	require.Empty(t, gh.deleted)
}

// TestStopRefusedDeployKeys: deploy keys GitHub refuses leave the webhook
// removed and the key noted: without its webhook it builds nothing.
func TestStopRefusedDeployKeys(t *testing.T) {
	for name, refuse := range map[string]func(*fakeGitHub){
		"list":   func(g *fakeGitHub) { g.keysRefused = true },
		"delete": func(g *fakeGitHub) { g.deleteKeyRefused = true },
	} {
		t.Run(name, func(t *testing.T) {
			ci, gh := oauthFollowed()
			refuse(gh)
			result, err := Stop(context.Background(), ci, gh, "giantswarm", "sample")
			require.NoError(t, err)
			require.Equal(t, []string{"hook 720499358"}, gh.deleted)
			require.Contains(t, result.KeysUnremoved, "GitHub refused")
			require.Equal(t, name == "list", result.KeysUnread)
		})
	}
}

// TestStopAppAndOAuth: the repository's own App triggers are deleted on
// CircleCI, the OAuth pipeline stopped on GitHub; a disabled trigger stays.
func TestStopAppAndOAuth(t *testing.T) {
	ci, gh := oauthFollowed()
	ci.defs = append(ci.defs, appDef())
	ci.triggers["app"] = []circleciclient.Trigger{{ID: "all-pushes"}, {ID: "off", Disabled: true}}
	result, err := Stop(context.Background(), ci, gh, "giantswarm", "sample")
	require.NoError(t, err)
	require.Len(t, result.Deleted, 1)
	require.Equal(t, []string{"delete trigger all-pushes"}, ci.writes)
	require.Equal(t, []circleciclient.Trigger{{ID: "off", Disabled: true}}, ci.triggers["app"])
	require.Equal(t, []string{"hook 720499358", "key 172066078"}, gh.deleted)
}

// TestStopTemplateContent: a configuration the entry declares template
// content is no pipeline, and Stop deletes its triggers.
func TestStopTemplateContent(t *testing.T) {
	ci := newFake(appDef())
	ci.triggers["app"] = []circleciclient.Trigger{{ID: "all-pushes"}}
	result, err := Stop(context.Background(), ci, &fakeGitHub{templateContent: true}, "giantswarm", "sample")
	require.NoError(t, err)
	require.Len(t, result.Deleted, 1)
	require.Equal(t, []string{"delete trigger all-pushes"}, ci.writes)
}

// TestStopWithoutProject: a project CircleCI does not know is no error, and
// is not followed.
func TestStopWithoutProject(t *testing.T) {
	ci := newFake()
	ci.noProject = true
	result, err := Stop(context.Background(), ci, &fakeGitHub{noConfig: true}, "giantswarm", "sample")
	require.NoError(t, err)
	require.False(t, result.ProjectFound)
	require.Empty(t, result.Deleted)
	require.Empty(t, ci.writes)
}

// TestStopLeavesSharedPipelines: a GitHub App definition reading its
// configuration from another repository, or checking another one out, is a
// shared pipeline's and keeps its trigger; the repository's own App trigger
// is deleted.
func TestStopLeavesSharedPipelines(t *testing.T) {
	shared := circleciclient.AppDefinition("shared", "", "42")
	shared.ID = "shared"
	shared.ConfigSource.Repo.ExternalID = "7"
	other := circleciclient.AppDefinition("other", "", "7")
	other.ID = "other"
	ci := newFake(oauthDef(), appDef(), shared, other)
	ci.triggers["oauth"] = []circleciclient.Trigger{{ID: "implicit"}}
	ci.triggers["app"] = []circleciclient.Trigger{{ID: "all-pushes"}}
	ci.triggers["shared"] = []circleciclient.Trigger{{ID: "shared-pushes"}}
	ci.triggers["other"] = []circleciclient.Trigger{{ID: "other-pushes"}}

	result, err := Stop(context.Background(), ci, &fakeGitHub{noConfig: true}, "giantswarm", "sample")
	require.NoError(t, err)
	require.Len(t, result.Deleted, 1)
	require.Equal(t, []string{"delete trigger all-pushes"}, ci.writes)
	require.Len(t, ci.triggers["shared"], 1)
	require.Len(t, ci.triggers["other"], 1)
}

// TestStopDeleteRefused: CircleCI refusing the delete marks the result, so
// the caller asks for a login granting Write.
func TestStopDeleteRefused(t *testing.T) {
	ci := newFake(appDef())
	ci.triggers["app"] = []circleciclient.Trigger{{ID: "all-pushes"}}
	ci.forbidden = true
	result, err := Stop(context.Background(), ci, &fakeGitHub{noConfig: true}, "giantswarm", "sample")
	require.True(t, circleciclient.IsForbidden(err), "%v", err)
	require.True(t, result.DeleteRefused)
}

// customApp is the repository's own GitHub App definition reading path.
func customApp(id, path string) circleciclient.PipelineDefinition {
	d := circleciclient.AppDefinition(id, "", "42")
	d.ID = id
	d.ConfigSource.FilePath = path
	return d
}

// TestStopKeepsAWorkingCustomConfigPipeline: an App definition reading
// .circleci/build.yml, which the branch carries, is a working pipeline
// without .circleci/config.yml and keeps its trigger, and CircleCI's deploy
// key stays beside it; once the file is gone it is stopped.
func TestStopKeepsAWorkingCustomConfigPipeline(t *testing.T) {
	ci := newFake(customApp("build", ".circleci/build.yml"))
	ci.triggers["build"] = []circleciclient.Trigger{{ID: "build-pushes"}}
	gh := &fakeGitHub{noConfig: true, files: map[string]bool{".circleci/build.yml": true}, keys: []*github.Key{circleCIKey()}}

	result, err := Stop(context.Background(), ci, gh, "giantswarm", "sample")
	require.NoError(t, err)
	require.Empty(t, result.Deleted)
	require.Len(t, result.Kept, 1)
	require.Empty(t, ci.writes)
	require.Empty(t, gh.deleted, "the deploy key stays beside the working pipeline")
	require.True(t, result.KeysUnread, "a kept no-op warns of no key it never listed")

	gh.files = nil
	result, err = Stop(context.Background(), ci, gh, "giantswarm", "sample")
	require.NoError(t, err)
	require.Len(t, result.Deleted, 1)
	require.Equal(t, []string{"delete trigger build-pushes"}, ci.writes)
	require.Equal(t, []string{"key 172066078"}, gh.deleted)
}

// TestStopReturnsWhatItDeletedOnAFailure: a trigger read failing after a
// delete returns the result with the error, the deleted trigger in it.
func TestStopReturnsWhatItDeletedOnAFailure(t *testing.T) {
	ci := newFake(appDef(), customApp("build", ".circleci/build.yml"))
	ci.triggers["app"] = []circleciclient.Trigger{{ID: "all-pushes"}}
	ci.triggers["build"] = []circleciclient.Trigger{{ID: "build-pushes"}}
	ci.failTriggers = "build"
	result, err := Stop(context.Background(), ci, &fakeGitHub{noConfig: true}, "giantswarm", "sample")
	require.Error(t, err)
	require.NotNil(t, result)
	require.Len(t, result.Deleted, 1)
	require.Equal(t, "all-pushes", result.Deleted[0].TriggerID)
}
