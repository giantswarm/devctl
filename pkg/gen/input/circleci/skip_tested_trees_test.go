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

// runScript runs a step's script as CircleCI does (bash -eo pipefail).
func runScript(t *testing.T, dir, script string, env ...string) string {
	t.Helper()
	cmd := exec.CommandContext(t.Context(), "bash", "-eo", "pipefail", "-c", script) // #nosec G204 -- the generated script under test, test-only
	cmd.Dir = dir
	cmd.Env = append([]string{"PATH=" + dir + string(os.PathListSeparator) + os.Getenv("PATH")}, env...)
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("script failed: %v\n%s\n--- script ---\n%s", err, out, script)
	}
	return string(out)
}

// Test_SkipTestedTreesSkips runs the generated scripts as one container of a job
// does: skip-tested-tree, then, when the job goes on, the Verify step. The
// record is what record-tested-tree writes. The job may skip its tests only on
// main and a tag, and only for its own record; a marker of a skipped Verify that
// a cache restored, before or after the guard, never skips it.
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
	const jobID = "this-job"
	const ownMarker, otherMarker = jobID + " " + tree, "other-job " + tree

	for name, tc := range map[string]struct {
		record string // "<job> <tree>" of the restored record, "" for none
		tree   string
		onTag  string
		env    []string
		want   string

		markerBefore, markerAfter string // the skip marker a cache restores around the guard
	}{
		"main with a record":                  {record: own, tree: tree, onTag: "build", env: branch("main"), want: ends},
		"main without a record":               {record: "", tree: tree, onTag: "build", env: branch("main"), want: runs},
		"release branch with a record":        {record: own, tree: tree, onTag: "build", env: branch("release-v3.7.x"), want: runs},
		"another branch with a record":        {record: own, tree: tree, onTag: "build", env: branch("my-change"), want: runs},
		"node-build on a tag, container 0":    {record: own, tree: tree, onTag: "build", env: tag("0"), want: builds},
		"node-build on a tag, container 1":    {record: own, tree: tree, onTag: "build", env: tag("1"), want: ends},
		"node-build on a tag, no record":      {record: "", tree: tree, onTag: "build", env: tag("0"), want: runs},
		"go-build on a tag":                   {record: own, tree: tree, onTag: "run", env: tag("0"), want: runs},
		"test-only job on a tag":              {record: own, tree: tree, onTag: "stop", env: tag("0"), want: ends},
		"a record of another tree":            {record: "node-build " + otherTree, tree: tree, onTag: "stop", env: branch("main"), want: runs},
		"a record of another job":             {record: "node-build-extra " + tree, tree: tree, onTag: "stop", env: branch("main"), want: runs},
		"unknown tree, a record by prefix":    {record: own, tree: "", onTag: "stop", env: branch("main"), want: runs},
		"unknown tree, a record without tree": {record: "node-build ", tree: "", onTag: "stop", env: branch("main"), want: runs},

		"branch, a marker before the guard":      {tree: tree, onTag: "build", env: branch("my-change"), want: runs, markerBefore: ownMarker},
		"branch, a marker after the guard":       {tree: tree, onTag: "build", env: branch("my-change"), want: runs, markerAfter: ownMarker},
		"tag, another job's marker before":       {tree: tree, onTag: "build", env: tag("0"), want: runs, markerBefore: otherMarker},
		"tag, another job's marker after":        {tree: tree, onTag: "build", env: tag("0"), want: runs, markerAfter: otherMarker},
		"tag, this job's marker of another tree": {tree: tree, onTag: "build", env: tag("0"), want: runs, markerAfter: jobID + " " + otherTree},
		"tag, container 1 with a marker":         {tree: tree, onTag: "build", env: tag("1"), want: runs, markerAfter: ownMarker},
		"tag, unknown tree and a treeless mark":  {onTag: "build", env: tag("0"), want: runs, markerAfter: jobID + " "},
	} {
		t.Run(name, func(t *testing.T) {
			dir := t.TempDir()
			local := func(script string) string {
				script = strings.ReplaceAll(script, "<< pipeline.parameters.git-tree >>", tc.tree)
				return strings.ReplaceAll(script, testedTreeRecord, filepath.Join(dir, "tested-tree"))
			}
			for name, body := range map[string]string{"circleci-agent": "touch '" + dir + "/halted'", "yarn": "touch '" + dir + "/verified'"} {
				writeFile(t, filepath.Join(dir, name), "#!/bin/sh\n"+body+"\n")
				if err := os.Chmod(filepath.Join(dir, name), 0o700); err != nil { // #nosec G302 -- a stub the test runs
					t.Fatal(err)
				}
			}
			restoreMarker := func(content string) {
				if content != "" {
					writeFile(t, filepath.Join(dir, "tested-tree-skip-verify"), content+"\n")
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
			env := append([]string{"CIRCLE_WORKFLOW_JOB_ID=" + jobID}, tc.env...)
			restoreMarker(tc.markerBefore)
			out := runScript(t, dir, local(skip), append(env, "JOB=node-build", "GIT_TREE="+tc.tree, "ON_TAG="+tc.onTag)...)
			got := ends
			if !exists("halted") {
				restoreMarker(tc.markerAfter)
				out += runScript(t, dir, local(verify), env...)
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
