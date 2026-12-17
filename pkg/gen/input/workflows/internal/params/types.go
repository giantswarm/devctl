package params

import "github.com/giantswarm/devctl/v8/pkg/gen"

type Params struct {
	// Dir is the name of the directory where the files of the resource
	// should be generated.
	Dir string

	Flavours         gen.FlavourSlice
	NancyRemediation bool

	// ReleaseBranch is the branch whose pushes cut releases in the
	// auto-release workflow.
	ReleaseBranch string

	// MaintenanceBranches says a fork line's maintenance branches
	// (release-X.Y) cut releases too, each the patches of its X.Y series.
	MaintenanceBranches bool

	// PatchCandidates says a patch of the last stable release is cut as a
	// release candidate too, never tagged stable on its push.
	PatchCandidates bool

	// RepoName is the repository's name under the giantswarm organization,
	// for cliff.toml's `[remote.github].repo` field.
	RepoName string

	// ImagesDir is the directory of a multi-image repository whose
	// subdirectories holding a Dockerfile are its images.
	ImagesDir string
}
