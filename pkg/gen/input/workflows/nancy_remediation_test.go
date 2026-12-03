package workflows

import (
	"testing"

	"github.com/stretchr/testify/require"
	"gopkg.in/yaml.v3"
)

func TestNancyRemediationWorkflow(t *testing.T) {
	var workflow struct {
		On          map[string]interface{} `yaml:"on"`
		Permissions map[string]string      `yaml:"permissions"`
		Jobs        map[string]struct {
			Uses        string            `yaml:"uses"`
			Permissions map[string]string `yaml:"permissions"`
			Secrets     map[string]string `yaml:"secrets"`
		} `yaml:"jobs"`
	}
	w, err := New(Config{NancyRemediation: true})
	require.NoError(t, err)
	require.NoError(t, yaml.Unmarshal([]byte(renderInput(t, w.NancyRemediation())), &workflow))
	require.Contains(t, workflow.On, "status")
	require.Contains(t, workflow.On, "workflow_run", "Actions completion wakes the merge guard")
	require.NotContains(t, workflow.On, "schedule", "idle repositories need no recurring controller")
	require.NotContains(t, workflow.On, "pull_request_target")
	require.Empty(t, workflow.Permissions)
	require.Equal(t, "read", workflow.Jobs["remediate"].Permissions["actions"])
	require.Equal(t, "read", workflow.Jobs["remediate"].Permissions["contents"])
	require.Contains(t, workflow.Jobs["remediate"].Secrets, "CIRCLECI_TOKEN")
	require.Contains(t, renderInput(t, w.FixVulnerabilities()), "guarded_merge: true")
	require.NotContains(t, renderInput(t, newWorkflows(t).FixVulnerabilities()), "guarded_merge: true")
	require.Contains(t, renderInput(t, w.FixVulnerabilities()), "types: [nancy-remediation]")
	require.NotContains(t, renderInput(t, newWorkflows(t).FixVulnerabilities()), "repository_dispatch")
}
