package circleci

import (
	"fmt"
	"strings"

	"github.com/giantswarm/microerror"
	"github.com/spf13/cobra"

	"github.com/giantswarm/devctl/v8/pkg/gen"
	"github.com/giantswarm/devctl/v8/pkg/gen/input/circleci"
)

const (
	flagAppCatalog              = "app-catalog"
	flagAppCatalogTest          = "app-catalog-test"
	flagBranchPublish           = "branch-publish"
	flagBuildConcurrency        = "build-concurrency"
	flagChartName               = "chart-name"
	flagComponentType           = "component-type"
	flagTeam                    = "team"
	flagKeepChartAppVersion     = "keep-chart-app-version"
	flagOverrideChartAppVersion = "override-chart-app-version"
	flagForcePublic             = "force-public"
	flagGoBuildPath             = "go-build-path"
	flagGoTestArtifacts         = "go-test-artifacts"
	flagImagePreBuildJob        = "image-pre-build-job"
	flagChartReleaseGateJob     = "chart-release-gate-job"
	flagImagePrivateOnly        = "image-private-only"
	flagImageName               = "image-name"
	flagImagePlatforms          = "image-platforms"
	flagImageDockerfile         = "image-dockerfile"
	flagImageNativeBuilds       = "image-native-builds"
	flagImageResourceClass      = "image-resource-class"
	flagImagesDir               = "images-dir"
	flagResourceClass           = "resource-class"
	flagSkipAppCatalog          = "skip-app-catalog"
	flagSkipATS                 = "skip-ats"
	flagSkipTestedTrees         = "skip-tested-trees"
	flagATSBranchOnly           = "ats-branch-only"
	flagATSOnRelease            = "ats-on-release"
	flagATSResourceClass        = "ats-resource-class"
	flagATSVersion              = "ats-version"
	flagFlavour                 = "flavour"
	flagLanguage                = "language"
	flagRepoName                = "repo-name"
	flagPackageManager          = "package-manager"
	flagNodeImageVersion        = "node-image-version"
	flagNodeTestTarget          = "node-test-target"
	flagNodeBuildTarget         = "node-build-target"
	flagNodeBuildOutput         = "node-build-output"
)

type flag struct {
	AppCatalog              string
	AppCatalogTest          string
	BranchPublish           bool
	BuildConcurrency        string
	ChartName               string
	ComponentType           string
	Team                    string
	KeepChartAppVersion     bool
	OverrideChartAppVersion bool
	ForcePublic             bool
	ImagePreBuildJob        string
	ChartReleaseGateJob     string
	ImagePrivateOnly        bool
	ImageName               string
	ImagePlatforms          string
	ImageDockerfile         string
	ImageNativeBuilds       bool
	ImageResourceClass      []string
	ImagesDir               string
	ResourceClass           string
	GoBuildPath             string
	GoTestArtifacts         string
	SkipAppCatalog          bool
	SkipATS                 bool
	SkipTestedTrees         bool
	ATSBranchOnly           bool
	ATSOnRelease            bool
	ATSResourceClass        string
	ATSVersion              string
	Flavours                gen.FlavourSlice
	Language                gen.Language
	RepoName                string
	PackageManager          string
	NodeImageVersion        string
	NodeTestTarget          string
	NodeBuildTarget         string
	NodeBuildOutput         string
}

func (f *flag) Init(cmd *cobra.Command) {
	cmd.Flags().StringVar(&f.AppCatalog, flagAppCatalog, "", `Catalog the chart pipeline publishes to (push-to-app-catalog app_catalog). Empty defaults to "giantswarm-catalog"; set it for repos that ship to a different catalog (e.g. the internal "giantswarm-operations-platform") so generation does not migrate the chart to the public catalog.`)
	cmd.Flags().StringVar(&f.AppCatalogTest, flagAppCatalogTest, "", `Test catalog the chart pipeline publishes to (push-to-app-catalog app_catalog_test). Empty defaults to "giantswarm-test-catalog". Kept paired with --app-catalog.`)
	cmd.Flags().BoolVar(&f.BranchPublish, flagBranchPublish, false, "Publish a dev image and chart on branch builds. By default branches build + test only (no push); when set, the branch path additionally pushes an amd64 dev image and the dev chart (coupled).")
	cmd.Flags().StringVar(&f.BuildConcurrency, flagBuildConcurrency, "", `Override how many architectures the cli-flavour go-build job compiles concurrently (architect go-build "build_concurrency" param). Empty defaults to "auto" (nproc). Lower it (e.g. "2") for repos whose binary is large enough that a cold full-matrix cross-compile OOMs the runner at "auto" -- memory, not CPU, is the binding constraint, and a killed build never stores the build cache. Only applies to the cli flavour.`)
	cmd.Flags().StringVar(&f.ChartName, flagChartName, "", "Override the chart name (the push-to-app-catalog `chart` param and the helm/<chart> directory). Empty defaults to the repo name. Set it for repos whose chart directory does not match the repo name (e.g. docs-proxy -> docs-proxy-app); a name that differs from the repo name beyond an -app suffix also sets explicit_allow_chart_name_mismatch on the chart jobs. The append-only custom.yml merge cannot rename a generated job's chart.")
	cmd.Flags().StringVar(&f.ComponentType, flagComponentType, "", fmt.Sprintf(`The repository's componentType from the giantswarm/github team file. Only %q changes the output, and only for the app flavour: a template repository's chart lives at helm/%s and carries the placeholders %s, %s and %s that a repository created from it fills in, so its chart job renders the checkout with fixture values (%s, --%s, %s) before app-build-suite builds the rendered chart -- green means a repository created from the template passes its first chart build. Nothing is released from a template, so the chart-test and chart push jobs are not generated and no tests/ats files are written. Every other value, and a template without a chart, renders the pipeline as before. Requires --%s.`, circleci.ComponentTypeTemplate, circleci.TemplateAppNamePlaceholder, circleci.TemplateAppNamePlaceholder, circleci.TemplateTeamPlaceholder, circleci.TemplateHelmRepositoryPlaceholder, circleci.TemplateAppName, flagTeam, circleci.TemplateHelmRepository, flagTeam))
	cmd.Flags().StringVar(&f.Team, flagTeam, "", fmt.Sprintf("The owning team, as the giantswarm/github team file names it (team-honeybadger or honeybadger; a leading team- is dropped). The template chart job renders %s with it, so the rendered chart carries the team label a created repository gets. Only applies with --%s %s.", circleci.TemplateTeamPlaceholder, flagComponentType, circleci.ComponentTypeTemplate))
	cmd.Flags().BoolVar(&f.OverrideChartAppVersion, flagOverrideChartAppVersion, true, "Whether app-build-suite stamps the computed build version into the chart's appVersion. Leave it UNSET to derive it from the repo: a repo that builds its own image ships the app it packages, so its appVersion is its own version and gets stamped; a chart-only repo packages an app built elsewhere, so the appVersion declared in Chart.yaml is kept. Pass it explicitly only to overrule that: `=false` for a repo that builds an image and still declares a foreign appVersion, `=true` for a chart-only repo that wants its appVersion stamped anyway. The chart version is always stamped either way.")
	cmd.Flags().BoolVar(&f.KeepChartAppVersion, flagKeepChartAppVersion, false, "Deprecated alias for --override-chart-app-version=false.")
	_ = cmd.Flags().MarkDeprecated(flagKeepChartAppVersion, fmt.Sprintf("use --%s=false", flagOverrideChartAppVersion))
	cmd.Flags().BoolVar(&f.ForcePublic, flagForcePublic, false, "Push the image and chart as public artifacts even though the repo is private (architect `force-public: true`). Set it for private repos that publish public artifacts (e.g. web-assets). Mutually exclusive with --image-private-only. The append-only custom.yml merge cannot add this to a generated job.")
	cmd.Flags().StringVar(&f.ImagePreBuildJob, flagImagePreBuildJob, "", "Name of a repo-owned job (defined in .circleci/custom.yml) the release image build must wait on. Adds a `requires` entry to push-to-registries-release, which the append-only custom.yml merge cannot inject into a generated job. Used for workspace-handoff pre-steps. Empty for the common case.")
	cmd.Flags().StringVar(&f.ChartReleaseGateJob, flagChartReleaseGateJob, "", "Name of a repo-owned job (defined in .circleci/custom.yml) the release chart push must wait on. Adds a `requires` entry to push-chart-release, which the append-only custom.yml merge cannot inject into a generated job -- the chart counterpart of --image-pre-build-job, for a check that has to refuse a release before its chart is pushed (a meta chart whose component floor resolves to no published chart). The branch dev push is not gated. Requires the chart pipeline (app flavour, not a template repository). Empty for the common case.")
	cmd.Flags().BoolVar(&f.ImagePrivateOnly, flagImagePrivateOnly, false, "Ship the image to the private registry only (gsociprivate), replacing split-china-push and omitting the sync-china-registry job. Set it for private repos whose image must not land in the public catalog.")
	cmd.Flags().StringVar(&f.ImageName, flagImageName, "", "Override the `giantswarm/<repo>` default image name on the image jobs (push-to-registries / sync-china-registry `image` param). Set it for repos whose published image differs from the repo name (e.g. kserve -> giantswarm/kserve-controller). The append-only custom.yml merge cannot rename a generated job's image. Empty keeps the orb default. With --flavour multi-image it is the prefix each image's name is appended to, giantswarm/<repo> when empty.")
	cmd.Flags().StringVar(&f.ImagePlatforms, flagImagePlatforms, "", "Override the buildx platform list on the image jobs (push-to-registries `platforms` param). Empty lets the orb default apply (linux/amd64,linux/arm64 when no go-build .platforms file). Set it for single-architecture images (e.g. vllm -> linux/arm64, whose amd64 build has no prebuilt wheels). With --flavour multi-image it is the platform list of every release build, linux/amd64,linux/arm64 when empty; branch builds are amd64 alone.")
	cmd.Flags().StringVar(&f.ImageDockerfile, flagImageDockerfile, "", "Override the Dockerfile path on the image jobs (push-to-registries `dockerfile` param). Set it for repos whose Dockerfile is not at the repo root (e.g. backstage -> packages/backend/Dockerfile); a non-empty value also turns the image pipeline on, since the root-Dockerfile derivation misses a nested Dockerfile. The append-only custom.yml merge cannot set this on a generated job. Empty keeps the orb default.")
	cmd.Flags().BoolVar(&f.ImageNativeBuilds, flagImageNativeBuilds, false, "Build the image one architecture per job on a native resource class instead of one multi-platform buildx job. Emits an architect/build-image job per entry in --image-platforms (linux/amd64 on small, linux/arm64 on arm.medium) and switches the generated push-to-registries jobs to merge-digests: true, which joins the per-architecture digests into the tagged index. Nothing is emulated and the builds run concurrently, so wall clock is the slower single native build; pays off for Dockerfiles with real work in RUN steps (apt, pip, yarn, native modules), not for a COPY of a cross-compiled binary. A platform with no native class is rejected at generation time. On the branch path the validate-only build-image job becomes build-image-<arch> jobs, so a custom.yml that requires build-image must follow. Requires architect-orb 10.2.0.")
	cmd.Flags().StringSliceVar(&f.ImageResourceClass, flagImageResourceClass, nil, "Override the CircleCI resource_class of a native build-image job, as <platform>=<class> (repeatable, e.g. linux/arm64=arm.large). Applies to both the branch and the release leg of that platform. Defaults are linux/amd64 on small and linux/arm64 on arm.medium; raise it for an image whose export, compression or SBOM scan of a very large result dominates the leg (vllm: 22 GB on the 2-vCPU arm.medium). The class must belong to the platform's architecture (amd64: small, medium, medium+, large, xlarge; arm64: arm.medium, arm.large, arm.xlarge, arm.2xlarge) and the platform must be in --image-platforms; both are checked at generation time, since the orb has no emulated fallback. Only applies with --image-native-builds.")
	cmd.Flags().StringVar(&f.ResourceClass, flagResourceClass, "", `Override the CircleCI resource_class on the cli-flavour go-build job and the Node job. Empty defaults to "large". Raise it (e.g. "xlarge") for repos that need more RAM/CPU headroom for the cold cross-compile or a monorepo verify. The Node job also sizes its tools' workers from the class's memory: JEST_MAX_WORKERS one per 4 GiB, BACKSTAGE_CLI_CONCURRENCY one per 8 GiB (large: 2 and 1, xlarge: 4 and 2), which a repo lowers under the job's environment in .circleci/custom.yml.`)
	cmd.Flags().StringVar(&f.GoBuildPath, flagGoBuildPath, "", `Override the package the go-build job compiles. Empty keeps the orb default "." (the module root).`)
	cmd.Flags().StringVar(&f.GoTestArtifacts, flagGoTestArtifacts, "", "Directory under the checkout that `make test` writes and that the go-build job keeps as a CircleCI build artifact when it fails (e.g. test-reports). Renders post-steps on the generated architect/go-build job: the directory is staged when: on_fail and uploaded with store_artifacts, so a green run stores nothing. For test suites whose full report (per-scenario logs, JSON results) the console output only shows a trimmed tail of, so that a failure is attributable from the artifact. The append-only custom.yml merge cannot add post-steps to a generated job. Must be a relative path under the checkout ([A-Za-z0-9._/-]). Empty renders no post-steps. Only applies with --language=go.")
	cmd.Flags().BoolVar(&f.SkipAppCatalog, flagSkipAppCatalog, false, "Do not publish the chart to a GitHub app catalog (push-to-app-catalog push_to_appcatalog: false on the branch and tag chart publish jobs); the OCI registry push is kept. Every GitHub app catalog is a public repository, so a private chart published to one is world-readable. Set it for private charts that must stay private: the chart then ships only to gsociprivate.azurecr.io, which Flux consumes via an OCIRepository. The append-only custom.yml merge cannot amend a generated job. Only applies to the app flavour.")
	cmd.Flags().BoolVar(&f.SkipATS, flagSkipATS, false, `Opt the chart pipeline out of app-test-suite (ATS) chart tests. By default an "app" flavour repo runs architect/run-tests-with-ats between build-chart and the chart push, and generation emits the canonical tests/ats/Pipfile. When set, those test jobs and the Pipfile are not generated and the chart push gates directly on build-chart. Only applies to the app flavour.`)
	cmd.Flags().BoolVar(&f.ATSBranchOnly, flagATSBranchOnly, false, "Deprecated and ignored: chart tests on branches only is the default since v8.45.0.")
	_ = cmd.Flags().MarkDeprecated(flagATSBranchOnly, fmt.Sprintf("branch-only chart tests are the default; drop the flag, or pass --%s to run them on the release tag as well", flagATSOnRelease))
	cmd.Flags().BoolVar(&f.ATSOnRelease, flagATSOnRelease, false, `Also run the app-test-suite (ATS) chart tests on the release tag. By default the chart pipeline runs architect/run-tests-with-ats once, as execute-chart-tests on every branch build, and the release tag only builds and pushes the chart (push-chart-release gates on build-chart): the tag is cut from the merge commit of a PR whose branch run already tested that tree. When set, the pre-v8.45.0 shape is generated: an additional execute-chart-tests-release job runs on the tag, after the release image when there is one, and push-chart-release gates on it. Set it for a repo whose .circleci/custom.yml jobs require execute-chart-tests-release, or whose branch protection does not make the ci/circleci statuses required checks so the tag-time run is the only enforced one. Mutually exclusive with --skip-ats. Only applies to the app flavour.`)
	cmd.Flags().BoolVar(&f.SkipTestedTrees, flagSkipTestedTrees, false, "Do not test the same git tree again after a merge. When the generated test job (go-build or node-build) passes, the pipeline saves a record for its commit's git tree. With a record, that job ends at its start on main, and node-build skips its Verify step on a release tag; go-build on a tag and every other branch run as before. The generated commands skip-tested-tree and record-tested-tree do the same for a test-only job of .circleci/custom.yml. Do not set it for a repo whose own jobs use the output of go-build or node-build on main, or whose CircleCI project passes secrets to builds of forked pull requests (forks then write the same cache). Rejected where the pipeline has neither job, and for a node-build job without --node-build-target.")
	cmd.Flags().StringVar(&f.ATSResourceClass, flagATSResourceClass, "", `Override the CircleCI resource_class of the generated chart-test jobs (run-tests-with-ats resource_class on execute-chart-tests and, with --ats-on-release, execute-chart-tests-release). One of "medium", "large", "xlarge", "2xlarge"; empty renders nothing and the orb default "medium" (2 vCPU / 7.5 GB) applies. Raise it for chart tests that run a real workload on the job's kind cluster beside the chart under test (e.g. the kagent API v2 runtime with Agent Substrate). Deliberately separate from --resource-class, which sizes the cli go-build and the Node job. The kind cluster's configuration is not a flag: a kind Cluster file at .ats/kind-config.yaml in the repo is passed to both jobs as kind_config. Only applies to the app flavour without --skip-ats; rejected otherwise.`)
	cmd.Flags().StringVar(&f.ATSVersion, flagATSVersion, circleci.DefaultATSVersion, `app-test-suite container tag the generated chart-test jobs run (run-tests-with-ats app-test-suite_container_tag). A 1.x tag (the default) also sets create_kind_cluster: true on both jobs -- app-test-suite 1.x no longer provisions clusters, the job creates the kind cluster and hands over its kubeconfig -- and switches the generated test dependency file from tests/ats/Pipfile (pipenv, ATS <= 0.15) to tests/ats/pyproject.toml + uv.lock (uv, ATS 1.x), deleting the Pipfile. The repo migrates the rest itself (.ats/main.yaml without the *-cluster-type keys, tests that install with Helm instead of an App CR); until it has, a 0.x tag such as 0.15.0 keeps the legacy dats.sh path and the Pipfile. Empty selects the default. Ignored with --skip-ats. Only applies to the app flavour.`)
	cmd.Flags().VarP(gen.NewFlavourSliceFlagValue(&f.Flavours, gen.FlavourSlice{}), flagFlavour, "f", fmt.Sprintf(`List of project flavours. The "app" flavour selects the chart pipeline. The "%s" flavour selects the pipeline of a repository of images alone, one per <dir>/<name>/ directory holding a Dockerfile (<dir> is --%s, %s by default), each released as <name>/vX.Y.Z: the setup job builds an amd64 dev image of every image a branch changed, and a tag publishes its image multi-arch after the repository's check-image job in .circleci/custom.yml (when defined); the language selects nothing there. Possible values: <%s>`, gen.FlavourMultiImage, flagImagesDir, gen.MultiImageDir, strings.Join(gen.AllFlavours(), "|")))
	cmd.Flags().StringVar(&f.ImagesDir, flagImagesDir, "", fmt.Sprintf("Directory of a %s repository whose <name>/ subdirectories holding a Dockerfile are its images, and the build context of every image. Empty means %s. A single lowercase path segment (e.g. harnesses). Only applies with --%s %s.", gen.FlavourMultiImage, gen.MultiImageDir, flagFlavour, gen.FlavourMultiImage))
	cmd.Flags().VarP(gen.NewLanguageFlagValue(&f.Language, gen.Language("")), flagLanguage, "l", fmt.Sprintf(`The programming language. "go" selects the go-build job. Possible values: <%s>`, strings.Join(gen.AllLanguages(), "|")))
	cmd.Flags().StringVarP(&f.RepoName, flagRepoName, "r", "", "Repository name under the giantswarm organization (used for the binary, chart, and job names).")
	cmd.Flags().StringVar(&f.PackageManager, flagPackageManager, "", `Node package manager for the build/test job (one of "npm", "yarn", "yarn-classic", "pnpm"). Empty detects it from the lockfile (package-lock.json -> npm, pnpm-lock.yaml -> pnpm, yarn.lock -> yarn Berry or yarn-classic by its header). Only applies with --language=node.`)
	cmd.Flags().StringVar(&f.NodeImageVersion, flagNodeImageVersion, "", `cimg/node tag the build/test job runs on, which also salts the node-build cache key. Empty detects it from the repo's .nvmrc, and falls back to devctl's baked-in default when there is none. Committing a .nvmrc is how a repo keeps CI in step with a Node version it also bakes into artifacts devctl does not generate (a Dockerfile FROM, a setup-node step) from one place. Only an exact major.minor.patch is read from .nvmrc -- aliases ("lts/*") and less specific versions are ignored with a warning, because a floating tag would drift from the exact patch the repo's Dockerfile pins and would coarsen the cache-key salt. Only applies with --language=node.`)
	cmd.Flags().StringVar(&f.NodeTestTarget, flagNodeTestTarget, "", `package.json script the Node job runs for the verify phase, ci:verify (the make-target interface; the repo composes its whole correctness gate -- tsc --noEmit + lint + prettier --check + tests, in one process -- into it). Empty defaults to "test", which is only a floor: the convention is an explicit composed ci:verify (lint/format live here CI-wide). Only applies with --language=node.`)
	cmd.Flags().StringVar(&f.NodeBuildTarget, flagNodeBuildTarget, "", "package.json script the Node job runs to build, ci:build. Empty omits the build step (a library that only verifies). Must be bundle/emit-only -- redo nothing the verify script did (no second typecheck/lint/test) and no re-install. Only applies with --language=node.")
	cmd.Flags().StringVar(&f.NodeBuildOutput, flagNodeBuildOutput, "", `Workspace path the Node job persists for an image handoff (e.g. "packages/*/dist/*"). Non-empty names the job "node-build" and emits persist_to_workspace so the image jobs can attach it; empty names it "node-test". Only applies with --language=node.`)
}

func (f *flag) Validate() error {
	if f.RepoName == "" {
		return microerror.Maskf(invalidFlagError, "--%s must not be empty", flagRepoName)
	}
	if f.Language == gen.LanguageNode && f.Flavours.Generates() && !f.Flavours.Contains(gen.FlavourMultiImage) {
		switch f.PackageManager {
		case "", circleci.PackageManagerNPM, circleci.PackageManagerYarn, circleci.PackageManagerYarnClassic, circleci.PackageManagerPNPM:
		default:
			return microerror.Maskf(invalidFlagError, "--%s must be one of npm, yarn, yarn-classic, pnpm or empty to detect from the lockfile, got %q", flagPackageManager, f.PackageManager)
		}
	}
	if f.ForcePublic && f.ImagePrivateOnly {
		return microerror.Maskf(invalidFlagError, "--%s and --%s are mutually exclusive", flagForcePublic, flagImagePrivateOnly)
	}
	if f.ComponentType == circleci.ComponentTypeTemplate && f.Team == "" {
		return microerror.Maskf(invalidFlagError, "--%s %s requires --%s: the rendered chart carries the owning team's name as its team label", flagComponentType, circleci.ComponentTypeTemplate, flagTeam)
	}
	if f.SkipATS && f.ATSOnRelease {
		return microerror.Maskf(invalidFlagError, "--%s and --%s are mutually exclusive", flagSkipATS, flagATSOnRelease)
	}
	if f.ATSBranchOnly && f.ATSOnRelease {
		return microerror.Maskf(invalidFlagError, "--%s (deprecated, the default) and --%s are mutually exclusive", flagATSBranchOnly, flagATSOnRelease)
	}
	if f.ImagesDir != "" {
		if !f.Flavours.Contains(gen.FlavourMultiImage) {
			return microerror.Maskf(invalidFlagError, "--%s only applies with --%s %s", flagImagesDir, flagFlavour, gen.FlavourMultiImage)
		}
		if _, err := gen.ResolveMultiImageDir(f.ImagesDir); err != nil {
			return microerror.Maskf(invalidFlagError, "--%s: %s", flagImagesDir, err)
		}
	}
	if len(f.ImageResourceClass) > 0 && !f.ImageNativeBuilds {
		return microerror.Maskf(invalidFlagError, "--%s only applies with --%s", flagImageResourceClass, flagImageNativeBuilds)
	}
	if _, err := f.imageResourceClasses(); err != nil {
		return microerror.Mask(err)
	}

	return nil
}

// imageResourceClasses parses the repeatable --image-resource-class
// <platform>=<class> entries into the per-platform override map. Whether the
// class fits the platform is the generator's check (it owns the class table);
// this only rejects malformed and duplicate entries.
func (f *flag) imageResourceClasses() (map[string]string, error) {
	if len(f.ImageResourceClass) == 0 {
		return nil, nil
	}

	classes := make(map[string]string, len(f.ImageResourceClass))
	for _, entry := range f.ImageResourceClass {
		platform, class, ok := strings.Cut(strings.TrimSpace(entry), "=")
		platform, class = strings.TrimSpace(platform), strings.TrimSpace(class)
		if !ok || platform == "" || class == "" {
			return nil, microerror.Maskf(invalidFlagError, "--%s expects <platform>=<class> (e.g. linux/arm64=arm.large), got %#q", flagImageResourceClass, entry)
		}
		if _, dup := classes[platform]; dup {
			return nil, microerror.Maskf(invalidFlagError, "--%s names platform %#q twice", flagImageResourceClass, platform)
		}
		classes[platform] = class
	}

	return classes, nil
}
