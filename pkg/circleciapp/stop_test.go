package circleciapp

import (
	"context"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/giantswarm/devctl/v8/pkg/circleciclient"
)

// TestStopRefusesARepositoryWithConfig: a default branch carrying
// .circleci/config.yml has a pipeline to build, and Stop writes nothing.
func TestStopRefusesARepositoryWithConfig(t *testing.T) {
	ci := newFake(oauthDef(), appDef())
	ci.triggers["oauth"] = []circleciclient.Trigger{{ID: "implicit"}}
	_, err := Stop(context.Background(), ci, &fakeGitHub{}, "giantswarm", "sample")
	require.True(t, IsHasConfig(err), "%v", err)
	require.Empty(t, ci.writes)
}

// TestStopDeletesEveryEnabledTrigger: a repository without a configuration
// has every enabled trigger deleted, App and OAuth; a disabled one stays,
// and a second run finds nothing to stop.
func TestStopDeletesEveryEnabledTrigger(t *testing.T) {
	ci := newFake(oauthDef(), appDef())
	ci.triggers["oauth"] = []circleciclient.Trigger{{ID: "implicit"}}
	ci.triggers["app"] = []circleciclient.Trigger{{ID: "all-pushes"}, {ID: "off", Disabled: true}}
	gh := &fakeGitHub{noConfig: true}

	result, err := Stop(context.Background(), ci, gh, "giantswarm", "sample")
	require.NoError(t, err)
	require.True(t, result.ProjectFound)
	require.Len(t, result.Deleted, 2)
	require.Equal(t, "implicit", result.Deleted[0].TriggerID)
	require.Equal(t, "all-pushes", result.Deleted[1].TriggerID)
	require.Equal(t, []string{"delete trigger implicit", "delete trigger all-pushes"}, ci.writes)
	require.Equal(t, []circleciclient.Trigger{{ID: "off", Disabled: true}}, ci.triggers["app"])

	ci.writes = nil
	again, err := Stop(context.Background(), ci, gh, "giantswarm", "sample")
	require.NoError(t, err)
	require.Empty(t, again.Deleted)
	require.Empty(t, ci.writes)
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
