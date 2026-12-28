package file

import (
	_ "embed"

	"github.com/giantswarm/devctl/v8/pkg/gen/input"
	"github.com/giantswarm/devctl/v8/pkg/gen/input/circleci/internal/params"
)

//go:embed setup-config.yml.template
var setupConfigTemplate string

//go:embed workflows.yml.template
var workflowsTemplate string

//go:embed multi-image-setup-config.yml.template
var multiImageSetupConfigTemplate string

//go:embed multi-image-workflows.yml.template
var multiImageWorkflowsTemplate string

// releaseBranches matches the maintenance branches the generated auto-release
// workflow tags (release-2.x, release-v3.7.x, ...), as a CircleCI branch
// filter. Every branch-only job ignores them like main: a merge there is tagged
// within seconds, so the commit's version is the release, which the tag
// pipeline alone builds and publishes (architect refuses a branch build that
// resolves a release version).
const releaseBranches = `/^release-v?[0-9]+(\.[0-9]+)?\.x$/`

// testedTreeKey is the key of the CircleCI cache that records that a job passed
// for a git tree. Raise its version to invalidate every record: CircleCI never
// overwrites a cache. testedTreePath is the one file the cache holds; it is
// outside the checkout, so that a job can restore it before its checkout.
const (
	testedTreeKey  = "tested-tree-v1-<< parameters.job >>-<< parameters.git-tree >>"
	testedTreePath = "/tmp/tested-tree"
)

// testedTreeReleaseBranches is the extended regular expression of the release
// branches on which a tested git tree skips its job (release-v3.7.x). It is
// stricter than releaseBranches: a branch it leaves out runs its tests.
const testedTreeReleaseBranches = `^release-v[0-9]+\.[0-9]+\.x$`

// NewSetupConfigInput emits .circleci/config.yml: a static dynamic-config
// setup workflow that merges the optional repo-owned .circleci/custom.yml
// into the generated .circleci/workflows.yml at pipeline runtime and
// continues with the result. It carries no repo-specific content: the
// continuation orb pin varies with devctl releases, and SkipTestedTrees adds
// the git tree of the commit as a pipeline parameter.
func NewSetupConfigInput(p params.Params) input.Input {
	if p.MultiImage {
		return newMultiImageSetupConfigInput(p)
	}

	i := input.Input{
		Path:         ".circleci/config.yml",
		TemplateBody: setupConfigTemplate,
		TemplateData: map[string]interface{}{
			"ContinuationOrbVersion": p.ContinuationOrbVersion,
			"SkipTestedTrees":        p.SkipTestedTrees,
		},
	}

	return i
}

// NewWorkflowsInput emits .circleci/workflows.yml: the golden pipeline
// content, derived from the repo's signals. The setup workflow continues the
// pipeline with this file (plus the optional custom.yml merge).
func NewWorkflowsInput(p params.Params) input.Input {
	if p.MultiImage {
		return newMultiImageWorkflowsInput(p)
	}

	i := input.Input{
		Path:         ".circleci/workflows.yml",
		TemplateBody: workflowsTemplate,
		TemplateData: map[string]interface{}{
			"RepoName":            p.RepoName,
			"Language":            p.Language,
			"HasDockerfile":       p.HasDockerfile,
			"HasApp":              p.HasApp,
			"PinVersion":          pinVersion(p),
			"SkipAppCatalog":      p.SkipAppCatalog,
			"SkipATS":             p.SkipATS,
			"ATSVersion":          p.ATSVersion,
			"ATSKindCluster":      p.ATSKindCluster,
			"ATSKindNodeImage":    p.ATSKindNodeImage,
			"ATSImageRegistry":    p.ATSImageRegistry,
			"ATSPullImages":       p.ATSPullImages,
			"ATSKindConfig":       p.ATSKindConfig,
			"ATSResourceClass":    p.ATSResourceClass,
			"ChartTestRequires":   p.ChartTestRequires,
			"ATSOnRelease":        p.ATSOnRelease,
			"ChartName":           p.ChartName,
			"ChartNameMismatch":   p.ChartNameMismatch,
			"KeepChartAppVersion": p.KeepChartAppVersion,
			"ForcePublic":         p.ForcePublic,
			"AppCatalog":          p.AppCatalog,
			"AppCatalogTest":      p.AppCatalogTest,
			"BranchPublish":       p.BranchPublish,
			"ReleaseBranches":     releaseBranches,
			"ImagePreBuildJob":    p.ImagePreBuildJob,
			"ChartReleaseGateJob": p.ChartReleaseGateJob,
			"ImagePrivateOnly":    p.ImagePrivateOnly,
			"ImageName":           p.ImageName,
			"OwnImages":           p.OwnImages,
			"ImagePlatforms":      p.ImagePlatforms,
			"ImageNativeBuilds":   p.ImageNativeBuilds,
			"BranchImageBuilds":   p.BranchImageBuilds,
			"ReleaseImageBuilds":  p.ReleaseImageBuilds,
			"ImageDockerfile":     p.ImageDockerfile,
			"ReleaseBinaries":     p.ReleaseBinaries,
			"BuildConcurrency":    p.BuildConcurrency,
			"ResourceClass":       p.ResourceClass,
			"GoBuildPath":         p.GoBuildPath,
			"GoTestArtifacts":     p.GoTestArtifacts,
			"OrbVersion":          p.OrbVersion,

			"SkipTestedTrees":           p.SkipTestedTrees,
			"TestedTreeKey":             testedTreeKey,
			"TestedTreePath":            testedTreePath,
			"TestedTreeReleaseBranches": testedTreeReleaseBranches,

			"BuildJobName":        p.BuildJobName,
			"NodeJobName":         p.NodeJobName,
			"NodeImageVersion":    p.NodeImageVersion,
			"NodeInstallCommand":  p.NodeInstallCommand,
			"NodeRunPrefix":       p.NodeRunPrefix,
			"NodeCachePath":       p.NodeCachePath,
			"NodeCacheKey":        p.NodeCacheKey,
			"NodeCacheRestoreKey": p.NodeCacheRestoreKey,
			"NodeBuildCachePaths": p.NodeBuildCachePaths,
			"NodeBuildCacheKey":   p.NodeBuildCacheKey,
			"NodeCorepack":        p.NodeCorepack,
			"NodeResourceClass":   p.NodeResourceClass,
			"NodeJestMaxWorkers":  p.NodeJestMaxWorkers,
			"NodeLintConcurrency": p.NodeLintConcurrency,
			"NodeTestTarget":      p.NodeTestTarget,
			"NodeBuildTarget":     p.NodeBuildTarget,
			"NodeBuildOutput":     p.NodeBuildOutput,

			"TemplateChart": p.TemplateChart,
			"Team":          p.Team,
			// The template contract, handed to the template so the placeholders
			// and fixtures are spelled in one place (the circleci package).
			"TemplateAppNamePlaceholder":        p.TemplateAppNamePlaceholder,
			"TemplateTeamPlaceholder":           p.TemplateTeamPlaceholder,
			"TemplateHelmRepositoryPlaceholder": p.TemplateHelmRepositoryPlaceholder,
			"TemplateAppName":                   p.TemplateAppName,
			"TemplateHelmRepository":            p.TemplateHelmRepository,
		},
	}

	return i
}

// pinVersion is true when the workflow builds an image or a chart: it then
// starts with architect's pin-version job, which resolves the version once
// and persists it to the workspace, and every image and chart job requires it
// and builds with that version. Resolved per job, a stable tag landing while
// the workflow runs (a promote) gives the image and the chart that references
// it different versions. A template repository's chart job is a render check
// that publishes nothing, so it resolves its own version as before.
func pinVersion(p params.Params) bool {
	return p.HasDockerfile || (p.HasApp && !p.TemplateChart)
}

// newMultiImageSetupConfigInput emits the .circleci/config.yml of a
// multi-image repository: a setup workflow that picks the images to build at
// pipeline runtime (the tag's image, or the images a branch changed) and
// continues with one copy of the per-image workflow of each, plus the
// optional custom.yml merge.
func newMultiImageSetupConfigInput(p params.Params) input.Input {
	return input.Input{
		Path:         ".circleci/config.yml",
		TemplateBody: multiImageSetupConfigTemplate,
		TemplateData: map[string]interface{}{
			"ContinuationOrbVersion": p.ContinuationOrbVersion,
			"DefaultBranch":          p.DefaultBranch,
			"ImagesDir":              p.ImagesDir,
		},
	}
}

// newMultiImageWorkflowsInput emits the .circleci/workflows.yml of a
// multi-image repository: the per-image branch and release workflows, with
// the placeholder __IMAGE__ the setup workflow replaces with each image's
// name.
func newMultiImageWorkflowsInput(p params.Params) input.Input {
	return input.Input{
		Path:         ".circleci/workflows.yml",
		TemplateBody: multiImageWorkflowsTemplate,
		TemplateData: map[string]interface{}{
			"DefaultBranch":   p.DefaultBranch,
			"ForcePublic":     p.ForcePublic,
			"ImageNamePrefix": p.ImageNamePrefix,
			"ImagePlatforms":  p.ImagePlatforms,
			"ImagesDir":       p.ImagesDir,
			"OrbVersion":      p.OrbVersion,
			"Registry":        p.Registry,
		},
	}
}
