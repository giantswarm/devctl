package circleci

import (
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"gopkg.in/yaml.v3"

	"github.com/giantswarm/devctl/v8/pkg/gen"
)

const (
	goldenSkipTestedTreesSetupPath = "testdata/setup.skip-tested-trees.config.yml"
	goldenSkipTestedTreesGoPath    = "testdata/muster.skip-tested-trees.workflows.yml"
	goldenSkipTestedTreesNodePath  = "testdata/node-yarn-berry.skip-tested-trees.workflows.yml"

	testedTreeRecord   = "/tmp/tested-tree"
	pipelineParameters = "/tmp/pipeline-parameters.json"
)

// skipTestedTreesGo is the giantswarm/muster shape: go-build has post-steps of
// its own, which the record joins.
func skipTestedTreesGo() Config {
	return Config{
		RepoName:        "muster",
		Language:        gen.LanguageGo,
		Flavours:        gen.FlavourSlice{gen.FlavourGeneric, gen.FlavourApp, gen.FlavourCLI},
		HasDockerfile:   true,
		GoTestArtifacts: "test-reports",
		SkipTestedTrees: true,
	}
}

// skipTestedTreesNode is the giantswarm/backstage shape.
func skipTestedTreesNode() Config {
	return Config{
		RepoName:        repoBackstage,
		Language:        gen.LanguageNode,
		Flavours:        gen.FlavourSlice{gen.FlavourApp},
		PackageManager:  PackageManagerYarn,
		NodeBuildTarget: nodeBuildTarget,
		NodeBuildOutput: backstageBuildOutput,
		ImageDockerfile: backstageDockerfile,
		SkipTestedTrees: true,
	}
}

func Test_GoldenSkipTestedTrees(t *testing.T) {
	assertGolden(t, goldenSkipTestedTreesSetupPath, renderInput(t, newCircleCI(t, skipTestedTreesGo()).SetupConfig()))
	assertGolden(t, goldenSkipTestedTreesGoPath, render(t, skipTestedTreesGo()))
	assertGolden(t, goldenSkipTestedTreesNodePath, render(t, skipTestedTreesNode()))
}

// Test_SkipTestedTreesRejects covers the pipelines without a job to skip, and
// the Node job whose build output only the Verify step can write.
func Test_SkipTestedTreesRejects(t *testing.T) {
	nodeTest := skipTestedTreesNode()
	nodeTest.NodeBuildOutput = ""
	noBuildStep := skipTestedTreesNode()
	noBuildStep.NodeBuildTarget = ""
	multiImage := multiImageConfig()
	multiImage.SkipTestedTrees = true

	for name, c := range map[string]Config{
		"chart only":               {RepoName: repoAPStandalone, Flavours: gen.FlavourSlice{gen.FlavourApp}, SkipTestedTrees: true},
		"node-test job":            nodeTest,
		"node without build step":  noBuildStep,
		"multi-image repository":   multiImage,
		"image without a test job": {RepoName: repoSitesearch, HasDockerfile: true, SkipTestedTrees: true},
	} {
		t.Run(name, func(t *testing.T) {
			if _, err := New(c); !IsInvalidConfig(err) {
				t.Fatalf("expected invalidConfigError, got %v", err)
			}
		})
	}
}

// runStep is a run step of a rendered configuration.
type runStep struct {
	Name    string `yaml:"name"`
	Command string `yaml:"command"`
}

// stepCommand is the script of the step called name among steps.
func stepCommand(t *testing.T, steps []yaml.Node, name string) string {
	t.Helper()
	for _, node := range steps {
		var step struct {
			Run runStep `yaml:"run"`
		}
		if err := node.Decode(&step); err == nil && step.Run.Name == name {
			return step.Run.Command
		}
	}
	t.Fatalf("no run step %q", name)
	return ""
}

type stepList struct {
	Steps []yaml.Node `yaml:"steps"`
}

type renderedConfig struct {
	Commands map[string]stepList `yaml:"commands"`
	Jobs     map[string]stepList `yaml:"jobs"`
}

// Test_SkipTestedTreesRecordsGoBuildLast verifies that go-build saves its record
// as its last post-step, with and without post-steps of its own: a record saved
// any earlier exists for a job that then fails.
func Test_SkipTestedTreesRecordsGoBuildLast(t *testing.T) {
	plain := skipTestedTreesGo()
	plain.GoTestArtifacts = ""

	for name, c := range map[string]Config{"with test artifacts": skipTestedTreesGo(), "without test artifacts": plain} {
		t.Run(name, func(t *testing.T) {
			for _, job := range buildWorkflowJobs(t, render(t, c)) {
				if job.job != jobGoBuild {
					continue
				}
				pre, _ := job.params["pre-steps"].([]any)
				post, _ := job.params["post-steps"].([]any)
				if len(pre) != 1 || len(post) == 0 {
					t.Fatalf("pre-steps %v, post-steps %v", pre, post)
				}
				if last, _ := post[len(post)-1].(map[string]any); last["record-tested-tree"] == nil {
					t.Errorf("the last post-step is %v, want record-tested-tree", last)
				}
				return
			}
			t.Fatal("no go-build job")
		})
	}
}

func parseConfig(t *testing.T, doc string) renderedConfig {
	t.Helper()
	var c renderedConfig
	if err := yaml.Unmarshal([]byte(doc), &c); err != nil {
		t.Fatalf("not valid YAML: %v\n%s", err, doc)
	}
	return c
}

// runScript runs a step's script as CircleCI does (bash -eo pipefail), with
// BASH_ENV carrying what an earlier step exported.
func runScript(t *testing.T, dir, script string, env ...string) string {
	t.Helper()
	cmd := exec.CommandContext(t.Context(), "bash", "-eo", "pipefail", "-c", script) // #nosec G204 -- the generated script under test, test-only
	cmd.Dir = dir
	cmd.Env = append([]string{"PATH=" + dir + string(os.PathListSeparator) + os.Getenv("PATH"), "BASH_ENV=" + filepath.Join(dir, "bash_env")}, env...)
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("script failed: %v\n%s\n--- script ---\n%s", err, out, script)
	}
	return string(out)
}

// Test_SkipTestedTreesSkips runs the generated scripts as one container of a job
// does: skip-tested-tree, then, when the job goes on, the Verify step. The
// record is what record-tested-tree writes. The job may skip its tests only on
// main, the release branches and a tag, and only for its own record.
func Test_SkipTestedTreesSkips(t *testing.T) {
	const tree, otherTree = "1111111111111111111111111111111111111111", "2222222222222222222222222222222222222222"
	const own = "node-build " + tree

	config := parseConfig(t, render(t, skipTestedTreesNode()))
	skip := stepCommand(t, config.Commands["skip-tested-tree"].Steps, "Skip the job if it passed for this git tree")
	record := stepCommand(t, config.Commands["record-tested-tree"].Steps, "Write the record of this git tree")
	verify := stepCommand(t, config.Jobs["node-build"].Steps, "Verify")

	// What a container does.
	const (
		runs   = "runs everything"
		builds = "builds without Verify"
		ends   = "ends at its start"
	)
	branch := func(name string) []string { return []string{"CIRCLE_BRANCH=" + name} }
	tag := func(index string) []string { return []string{"CIRCLE_TAG=v1.2.3", "CIRCLE_NODE_INDEX=" + index} }

	for name, tc := range map[string]struct {
		record string // "<job> <tree>" of the restored record, "" for none
		tree   string
		onTag  string
		env    []string
		want   string
	}{
		"main with a record":                  {own, tree, "build", branch("main"), ends},
		"main without a record":               {"", tree, "build", branch("main"), runs},
		"release branch with a record":        {own, tree, "build", branch("release-v3.7.x"), ends},
		"another branch with a record":        {own, tree, "build", branch("my-change"), runs},
		"a branch named like a release one":   {own, tree, "build", branch("release-v3.7.x-fix"), runs},
		"a release branch of a major":         {own, tree, "build", branch("release-v3.x"), runs},
		"a stale skip variable, no record":    {"", tree, "build", append(branch("main"), "TESTED_GIT_TREE=stale"), runs},
		"node-build on a tag, container 0":    {own, tree, "build", tag("0"), builds},
		"node-build on a tag, container 1":    {own, tree, "build", tag("1"), ends},
		"node-build on a tag, no record":      {"", tree, "build", tag("1"), runs},
		"go-build on a tag":                   {own, tree, "run", tag("0"), runs},
		"test-only job on a tag":              {own, tree, "stop", tag("0"), ends},
		"a record of another tree":            {"node-build " + otherTree, tree, "stop", branch("main"), runs},
		"a record of another job":             {"node-build-extra " + tree, tree, "stop", branch("main"), runs},
		"unknown tree, a record by prefix":    {own, "", "stop", branch("main"), runs},
		"unknown tree, a record without tree": {"node-build ", "", "stop", branch("main"), runs},
	} {
		t.Run(name, func(t *testing.T) {
			dir := t.TempDir()
			local := func(script string) string {
				script = strings.ReplaceAll(script, "<< pipeline.parameters.git-tree >>", tc.tree)
				return strings.ReplaceAll(script, testedTreeRecord, filepath.Join(dir, "tested-tree"))
			}
			writeFile(t, filepath.Join(dir, "bash_env"), "")
			for name, body := range map[string]string{"circleci-agent": "touch '" + dir + "/halted'", "yarn": "touch '" + dir + "/verified'"} {
				writeFile(t, filepath.Join(dir, name), "#!/bin/sh\n"+body+"\n")
				if err := os.Chmod(filepath.Join(dir, name), 0o700); err != nil { // #nosec G302 -- a stub the test runs
					t.Fatal(err)
				}
			}
			exists := func(file string) bool {
				_, err := os.Stat(filepath.Join(dir, file))
				return err == nil
			}

			if tc.record != "" {
				job, recorded, _ := strings.Cut(tc.record, " ")
				runScript(t, dir, local(record), "JOB="+job, "GIT_TREE="+recorded)
			}
			out := runScript(t, dir, local(skip), append(tc.env, "JOB=node-build", "GIT_TREE="+tc.tree, "ON_TAG="+tc.onTag)...)
			got := ends
			if !exists("halted") {
				out += runScript(t, dir, local(verify), tc.env...)
				got = builds
				if exists("verified") {
					got = runs
				}
			}

			if got != tc.want {
				t.Fatalf("the container %s, want: %s\n%s", got, tc.want, out)
			}
			lines := strings.Count(out, tree)
			if want := map[bool]int{true: 0, false: 1}[tc.want == runs]; lines != want {
				t.Errorf("%d lines name the git tree, want %d:\n%s", lines, want, out)
			}
		})
	}
}

// Test_SkipTestedTreesSetupComputesTree runs the setup job's step in a
// repository: the parameters it hands to the continuation carry the tree of the
// commit, which a second commit of the same content shares.
func Test_SkipTestedTreesSetupComputesTree(t *testing.T) {
	setup := parseConfig(t, renderInput(t, newCircleCI(t, skipTestedTreesGo()).SetupConfig()))
	script := stepCommand(t, setup.Jobs["setup"].Steps, "Compute the git tree of the commit")

	dir := t.TempDir()
	mustRun(t, dir, "git", "init", "--quiet")
	writeFile(t, filepath.Join(dir, "file"), "content\n")
	commitAll(t, dir, "one")
	want := strings.TrimSpace(mustRun(t, dir, "git", "log", "-1", "--format=%T"))
	mustRun(t, dir, "git", "commit", "--quiet", "--allow-empty", "-m", "two")

	params := filepath.Join(t.TempDir(), "parameters.json")
	runScript(t, dir, strings.ReplaceAll(script, pipelineParameters, params))
	raw, err := os.ReadFile(params) // #nosec G304 -- t.TempDir() path, test-only
	if err != nil {
		t.Fatal(err)
	}
	var got map[string]string
	if err := json.Unmarshal(raw, &got); err != nil {
		t.Fatalf("the continuation orb needs JSON: %v\n%s", err, raw)
	}
	if want == "" || got["git-tree"] != want {
		t.Errorf("git-tree = %q, want %q", got["git-tree"], want)
	}
}
