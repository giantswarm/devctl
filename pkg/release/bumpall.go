package release

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"slices"
	"sort"
	"strings"
	"time"

	"github.com/blang/semver"
	"github.com/giantswarm/microerror"
	"github.com/giantswarm/releases/sdk/api/v1alpha1"
	"github.com/google/go-github/v93/github"
	"github.com/jedib0t/go-pretty/v6/table"
	"github.com/jedib0t/go-pretty/v6/text"
	"github.com/sirupsen/logrus"
	"sigs.k8s.io/yaml"

	"github.com/giantswarm/devctl/v8/internal/env"
	"github.com/giantswarm/devctl/v8/pkg/githubclient"
	"github.com/giantswarm/devctl/v8/pkg/release/changelog"
)

type componentVersion struct {
	Version       string
	UserRequested bool
}

type appVersion struct {
	Version         string
	UpstreamVersion string
	UserRequested   bool
	DependsOn       []string
}

// BumpAll takes all apps and components in the `input` release and looks up on github for the latest version of each.
// If the version is not specified in the `manuallyRequestedComponents` or `manuallyRequestedApps` it will be bumped to the latest version.
func BumpAll(githubToken string, input v1alpha1.Release, manuallyRequestedComponents []string, manuallyRequestedApps []string, releaseType string, appsToDrop map[string]bool, requests []Request, yes bool, output string, changesOnly bool, requestedOnly bool, k8sMajorVersion uint64, provider string) ([]string, []string, error) {
	requestedComponents := map[string]componentVersion{}
	requestedApps := map[string]appVersion{}

	apps := make(map[string]appVersion)
	components := make(map[string]componentVersion)

	// components
	{
		// Prepare the list of components that the user requested to bump in a more useful way.
		for _, comp := range manuallyRequestedComponents {
			splitted := strings.Split(comp, "@")
			if len(splitted) != 2 {
				return nil, nil, microerror.Maskf(badFormatError, "Error parsing component %q", comp)
			}

			requestedComponents[splitted[0]] = componentVersion{
				Version: splitted[1],
			}
		}

		// Iterate over all components in the input release and bump them if a version was not manually requested by user.
		for _, comp := range input.Spec.Components {
			v := componentVersion{}
			if req, found := requestedComponents[comp.Name]; found {
				// User requested specific version.
				v.Version = req.Version
				v.UserRequested = true
			} else {
				var err error
				version := componentVersion{}

				// Look up constraints from requests
				var constraint *semver.Range
				for _, r := range requests {
					if r.Name == comp.Name {
						c, err := semver.ParseRange(r.Version)
						if err != nil {
							// Ignore invalid constraints.
							continue
						}
						constraint = &c
						break
					}
				}

				switch comp.Name {
				case kubernetesComponentName:
					if releaseType == releaseTypePatch {
						// For a patch release, we don't want to automatically bump anything.
						// The user must manually request a bump for a component.
						version.Version = comp.Version
					} else if provider == providerAKS {
						// AKS offers its own, older set of patch versions.
						version.Version, err = getLatestAKSK8sVersion(githubToken, k8sMajorVersion, constraint)
					} else { // major or minor
						version.Version, err = getLatestK8sVersion(githubToken, k8sMajorVersion, constraint)
						if err == nil && provider == providerEKS {
							// EKS adds a new minor version later than upstream.
							err = checkEKSKubernetesMinor(githubToken, k8sMajorVersion)
						}
					}
				case "flatcar":
					if releaseType == releaseTypePatch {
						version.Version = comp.Version
					} else { // minor or major
						version.Version, err = getLatestFlatcarRelease(constraint)
					}
				case containerdComponentName:
					// Derived from os-tooling below, never bumped to the latest upstream
					// release: nodes run whatever image-builder baked into the image.
					version.Version = comp.Version
				default:
					// For minor releases, add an implicit constraint to prevent major version jumps.
					// Users can still force a major bump via --component flag.
					if releaseType == releaseTypeMinor && constraint == nil {
						constraint = sameMajorConstraint(comp.Version)
					}

					var latestVersionString string
					latestVersionString, err = findNewestComponentVersion(githubToken, comp.Name, constraint)
					if err == nil {
						if releaseType == releaseTypePatch {
							// For a patch release, we don't want to automatically bump anything.
							// The user must manually request a bump for a component.
							version.Version = comp.Version
						} else { // major or minor
							version.Version = latestVersionString
						}
					}
				}

				if err != nil {
					return nil, nil, microerror.Mask(err)
				}

				v.Version = version.Version
				v.UserRequested = false
			}
			if v.Version != comp.Version {
				components[comp.Name] = v
			}
		}

		// Add any manually requested components that don't exist in the base release
		for name, req := range requestedComponents {
			// Check if this component already exists in the base release
			found := false
			for _, comp := range input.Spec.Components {
				if comp.Name == name {
					found = true
					break
				}
			}
			if !found {
				// This is a new component not in the base release
				components[name] = componentVersion{
					Version:       req.Version,
					UserRequested: true,
				}
			}
		}

		// Derive containerd from the os-tooling version this release ends up with, so the
		// recap table shows it alongside everything else that changes. The version itself is
		// applied when the release is written, not returned as a bump below.
		osToolingVersion := lookupComponentVersion(input.Spec.Components, osToolingComponentName)
		if bumped, found := components[osToolingComponentName]; found {
			osToolingVersion = bumped.Version
		}

		containerdVersion := deriveContainerdVersion(githubToken, osToolingVersion)
		if containerdVersion != "" && containerdVersion != lookupComponentVersion(input.Spec.Components, containerdComponentName) {
			components[containerdComponentName] = componentVersion{
				Version: containerdVersion,
			}
		}
	}

	// apps
	{
		// Prepare the list of apps that the user requested to bump in a more useful way.
		for _, app := range manuallyRequestedApps {
			splitted := strings.Split(app, "@")
			if len(splitted) < 2 || len(splitted) > 4 {
				return nil, nil, microerror.Maskf(badFormatError, "Error parsing app %q. Expected format: <name>@<version>[@<component_version>][@<dependencies>]", app)
			}

			req := appVersion{
				Version: splitted[1],
			}

			if len(splitted) > 2 {
				req.UpstreamVersion = splitted[2]
			}

			if len(splitted) > 3 {
				if splitted[3] != "" {
					req.DependsOn = strings.Split(splitted[3], ",")
				} else {
					req.DependsOn = []string{}
				}
			}

			requestedApps[splitted[0]] = req
		}

		// Iterate over all apps in the input release and bump them if a version was not manually requested by user.
		for _, app := range input.Spec.Apps {
			// Apps being dropped from this release are removed later on, so there is no point in
			// looking up a new version for them. The lookup would also fail for apps whose
			// repository is already gone, which is a common reason for dropping them.
			if appsToDrop[app.Name] {
				continue
			}

			v := appVersion{}
			if req, found := requestedApps[app.Name]; found {
				if req.Version != "" {
					// User provided an explicit version — use it as-is.
					v.Version = req.Version
					v.UpstreamVersion = req.UpstreamVersion
					v.UserRequested = true
				} else {
					// No version specified — keep current or auto-bump, same as
					// if this app was not in the override list at all.
					if releaseType == releaseTypePatch {
						v.Version = app.Version
						v.UpstreamVersion = app.ComponentVersion
					} else { // major or minor: auto-bump
						var constraint *semver.Range
						for _, r := range requests {
							if r.Name == app.Name {
								c, err := semver.ParseRange(r.Version)
								if err != nil {
									// Ignore invalid constraints.
									continue
								}
								constraint = &c
								break
							}
						}
						version, err := FindNewestApp(githubToken, app.Name, app.ComponentVersion != "", constraint)
						if err != nil {
							return nil, nil, microerror.Mask(err)
						}
						v.Version = version.Version
						v.UpstreamVersion = version.UpstreamVersion
					}
					v.UserRequested = false
				}
				if req.DependsOn != nil {
					v.DependsOn = req.DependsOn
				} else {
					v.DependsOn = app.DependsOn
				}
			} else {
				if releaseType == releaseTypePatch {
					v.Version = app.Version
					v.UpstreamVersion = app.ComponentVersion
					v.UserRequested = false
					v.DependsOn = app.DependsOn
				} else { // major or minor
					// Look up constraints from requests
					var constraint *semver.Range
					for _, r := range requests {
						if r.Name == app.Name {
							c, err := semver.ParseRange(r.Version)
							if err != nil {
								// Ignore invalid constraints.
								continue
							}
							constraint = &c
							break
						}
					}

					version, err := FindNewestApp(githubToken, app.Name, app.ComponentVersion != "", constraint)
					if err != nil {
						return nil, nil, microerror.Mask(err)
					}
					v.Version = version.Version
					v.UpstreamVersion = version.UpstreamVersion
					v.UserRequested = false
					v.DependsOn = app.DependsOn
				}
			}
			if v.Version != app.Version || !slices.Equal(v.DependsOn, app.DependsOn) {
				apps[app.Name] = v
			}
		}

		// Add any manually requested apps that don't exist in the base release
		for name, req := range requestedApps {
			// Check if this app already exists in the base release
			found := false
			for _, app := range input.Spec.Apps {
				if app.Name == name {
					found = true
					break
				}
			}
			if !found {
				if req.Version == "" {
					return nil, nil, microerror.Maskf(badFormatError, "app %q not found in base release; version is required for new apps", name)
				}
				// This is a new app not in the base release
				apps[name] = appVersion{
					Version:         req.Version,
					UpstreamVersion: req.UpstreamVersion,
					UserRequested:   true,
					DependsOn:       req.DependsOn,
				}
			}
		}
	}

	// Show a recap table with all the updates being applied.
	err := printTable(input, components, apps, appsToDrop, output, changesOnly, requestedOnly)
	if err != nil {
		return nil, nil, microerror.Mask(err)
	}

	if !yes {
		var char rune
		for string(char) != "y" && string(char) != "Y" && string(char) != "n" && string(char) != "N" {
			fmt.Print("Do you want to continue? (y/n)")
			reader := bufio.NewReader(os.Stdin)
			char, _, err = reader.ReadRune()
			if err != nil {
				return nil, nil, microerror.Mask(err)
			}
		}

		if string(char) == "n" || string(char) == "N" {
			return nil, nil, nil
		}
	}

	// Prepare list of components and apps to bump.
	componentsRet := make([]string, 0)
	appsRet := make([]string, 0)

	for name, comp := range components {
		if name == containerdComponentName {
			// Shown in the table above, but derived again from os-tooling when the release is
			// written rather than carried through as a requested bump.
			continue
		}
		componentsRet = append(componentsRet, fmt.Sprintf("%s@%s", name, comp.Version))
	}
	for name, app := range apps {
		upstreamVersion := app.UpstreamVersion
		dependencies := ""
		if len(app.DependsOn) > 0 {
			dependencies = strings.Join(app.DependsOn, "#")
		}

		if dependencies != "" {
			appsRet = append(appsRet, fmt.Sprintf("%s@%s@%s@%s", name, app.Version, upstreamVersion, dependencies))
		} else if upstreamVersion != "" {
			appsRet = append(appsRet, fmt.Sprintf("%s@%s@%s", name, app.Version, upstreamVersion))
		} else {
			appsRet = append(appsRet, fmt.Sprintf("%s@%s", name, app.Version))
		}
	}

	return componentsRet, appsRet, nil
}

// Just print a table with a list of apps and components with old and new version for easy checking by user.
func printTable(input v1alpha1.Release, components map[string]componentVersion, apps map[string]appVersion, appsToDrop map[string]bool, output string, changesOnly bool, requestedOnly bool) error {
	// --- APPS TABLE ---
	var appRows []table.Row
	for _, app := range input.Spec.Apps {
		req, isUpdated := apps[app.Name]
		_, isDropped := appsToDrop[app.Name]
		isChanged := isUpdated || isDropped

		if requestedOnly {
			if !isUpdated || !req.UserRequested {
				continue
			}
		} else if changesOnly {
			if !isChanged {
				continue
			}
		}

		version := app.Version
		if app.ComponentVersion != "" {
			version = fmt.Sprintf("%s (upstream version %s)", app.Version, app.ComponentVersion)
		}

		var desiredVersion interface{} = "Unchanged"
		var dependencies interface{} = strings.Join(app.DependsOn, ", ")

		if _, dropped := appsToDrop[app.Name]; dropped {
			desiredVersion = "Removed"
		}

		if req, found := apps[app.Name]; found {
			desiredVersionStr := req.Version
			if req.UpstreamVersion != "" {
				desiredVersionStr = fmt.Sprintf("%s (upstream version %s)", req.Version, req.UpstreamVersion)
			}
			if req.UserRequested {
				desiredVersionStr = fmt.Sprintf("%s - requested by user", desiredVersionStr)
			}

			if req.Version != app.Version {
				if output == outputText {
					desiredVersion = text.FgGreen.Sprint(desiredVersionStr)
				} else {
					desiredVersion = fmt.Sprintf("**%s**", desiredVersionStr)
				}
			} else {
				desiredVersion = desiredVersionStr
			}

			if !slices.Equal(req.DependsOn, app.DependsOn) {
				oldDeps := make(map[string]struct{})
				for _, d := range app.DependsOn {
					oldDeps[d] = struct{}{}
				}
				newDeps := make(map[string]struct{})
				for _, d := range req.DependsOn {
					newDeps[d] = struct{}{}
				}

				var unchanged, added, removed []string

				// Find unchanged and removed
				for _, dep := range app.DependsOn {
					if _, ok := newDeps[dep]; ok {
						unchanged = append(unchanged, dep)
					} else {
						if output == outputText {
							removed = append(removed, text.FgRed.Sprintf("~~%s~~", dep))
						} else {
							removed = append(removed, fmt.Sprintf("~~%s~~", dep))
						}
					}
				}

				// Find added
				for _, dep := range req.DependsOn {
					if _, ok := oldDeps[dep]; !ok {
						if output == outputText {
							added = append(added, text.FgGreen.Sprintf("**%s**", dep))
						} else {
							added = append(added, fmt.Sprintf("**%s**", dep))
						}
					}
				}

				sort.Strings(unchanged)
				sort.Strings(added)
				sort.Strings(removed)

				allDeps := append(unchanged, added...)
				allDeps = append(allDeps, removed...)
				dependencies = strings.Join(allDeps, ", ")
			} else {
				dependencies = strings.Join(req.DependsOn, ", ")
			}
		}
		appRows = append(appRows, table.Row{app.Name, version, desiredVersion, dependencies})
	}

	// Add new apps that don't exist in the base release
	for name, req := range apps {
		found := false
		for _, app := range input.Spec.Apps {
			if app.Name == name {
				found = true
				break
			}
		}
		if !found {
			desiredVersionStr := req.Version
			if req.UpstreamVersion != "" {
				desiredVersionStr = fmt.Sprintf("%s (upstream version %s)", req.Version, req.UpstreamVersion)
			}
			if req.UserRequested {
				desiredVersionStr = fmt.Sprintf("%s - requested by user", desiredVersionStr)
			}
			var desiredVersion, dependencies string
			if output == outputText {
				desiredVersion = text.FgGreen.Sprint(desiredVersionStr)
				dependenciesStr := strings.Join(req.DependsOn, ", ")
				if dependenciesStr != "" {
					dependencies = text.FgGreen.Sprint(dependenciesStr)
				}
			} else {
				desiredVersion = fmt.Sprintf("**%s**", desiredVersionStr)
				dependenciesStr := strings.Join(req.DependsOn, ", ")
				if dependenciesStr != "" {
					dependencies = fmt.Sprintf("**%s**", dependenciesStr)
				}
			}
			appRows = append(appRows, table.Row{name, "New app", desiredVersion, dependencies})
		}
	}

	if len(appRows) > 0 {
		t := table.NewWriter()
		t.SetStyle(table.StyleDefault)
		t.AppendHeader(table.Row{"APP NAME", "CURRENT VERSION", "DESIRED VERSION", "DEPENDENCIES"})
		t.AppendSeparator()
		t.AppendRows(appRows)
		t.AppendSeparator()
		switch output {
		case outputMarkdown:
			fmt.Println(t.RenderMarkdown())
		default:
			t.SetOutputMirror(os.Stdout)
			t.Render()
		}
	}

	fmt.Println() // Add a blank line between tables

	// --- COMPONENTS TABLE ---
	var componentRows []table.Row
	for _, component := range input.Spec.Components {
		req, isUpdated := components[component.Name]

		if requestedOnly {
			if !isUpdated || !req.UserRequested {
				continue
			}
		} else if changesOnly {
			if !isUpdated {
				continue
			}
		}

		var desiredVersion interface{} = "Unchanged"
		if req, found := components[component.Name]; found {
			desiredVersionStr := req.Version
			if req.UserRequested {
				desiredVersionStr = fmt.Sprintf("%s - requested by user", desiredVersionStr)
			}
			if output == outputText {
				desiredVersion = text.FgGreen.Sprint(desiredVersionStr)
			} else {
				desiredVersion = fmt.Sprintf("**%s**", desiredVersionStr)
			}
		}
		componentRows = append(componentRows, table.Row{component.Name, component.Version, desiredVersion})
	}

	// Add new components that don't exist in the base release
	for name, req := range components {
		found := false
		for _, component := range input.Spec.Components {
			if component.Name == name {
				found = true
				break
			}
		}
		if !found {
			desiredVersionStr := req.Version
			if req.UserRequested {
				desiredVersionStr = fmt.Sprintf("%s - requested by user", desiredVersionStr)
			}
			var desiredVersion string
			if output == outputText {
				desiredVersion = text.FgGreen.Sprint(desiredVersionStr)
			} else {
				desiredVersion = fmt.Sprintf("**%s**", desiredVersionStr)
			}
			componentRows = append(componentRows, table.Row{name, "New component", desiredVersion})
		}
	}

	if len(componentRows) > 0 {
		t := table.NewWriter()
		t.SetStyle(table.StyleDefault)
		t.AppendHeader(table.Row{"COMPONENT NAME", "CURRENT VERSION", "DESIRED VERSION"})
		t.AppendSeparator()
		t.AppendRows(componentRows)
		t.AppendSeparator()
		switch output {
		case outputMarkdown:
			fmt.Println(t.RenderMarkdown())
		default:
			t.SetOutputMirror(os.Stdout)
			t.Render()
		}
	}

	return nil
}

func FindNewestApp(githubToken string, name string, getUpstreamVersion bool, constraint *semver.Range) (appVersion, error) {
	var err error
	version := ""

	switch name {
	case "cloud-provider-aws":
		version, err = getLatestGithubRelease(githubToken, "giantswarm", "aws-cloud-controller-manager-app", constraint)
		if err != nil {
			return appVersion{}, microerror.Mask(err)
		}
	case "cluster-autoscaler":
		version, err = getLatestGithubRelease(githubToken, "giantswarm", "cluster-autoscaler-app", constraint)
		if err != nil {
			return appVersion{}, microerror.Mask(err)
		}
	case "etcd-k8s-res-count-exporter":
		version, err = getLatestGithubRelease(githubToken, "giantswarm", "etcd-kubernetes-resources-count-exporter", constraint)
		if err != nil {
			return appVersion{}, microerror.Mask(err)
		}
	case "os-tooling":
		version, err = getLatestGithubRelease(githubToken, "giantswarm", "capi-image-builder", constraint)
		if err != nil {
			return appVersion{}, microerror.Mask(err)
		}

	default:
		version, err = getLatestGithubRelease(githubToken, "giantswarm", name, constraint)
		if err != nil {
			return appVersion{}, microerror.Mask(err)
		}
	}

	ret := appVersion{
		Version: version,
	}

	if getUpstreamVersion {
		uv, err := getAppVersionFromHelmChart(githubToken, name, version)
		if err != nil {
			return appVersion{}, microerror.Mask(err)
		}
		ret.UpstreamVersion = uv
	}

	return ret, nil
}

// sameMajorConstraint returns a semver range that constrains versions to the
// same major version as the given version string. Returns nil if the version
// cannot be parsed.
func sameMajorConstraint(version string) *semver.Range {
	v, err := semver.ParseTolerant(version)
	if err != nil {
		return nil
	}
	nextMajor := v.Major + 1
	rangeStr := fmt.Sprintf(">=%d.0.0 <%d.0.0", v.Major, nextMajor)
	c, err := semver.ParseRange(rangeStr)
	if err != nil {
		return nil
	}
	return &c
}

func findNewestComponentVersion(githubToken string, name string, constraint *semver.Range) (string, error) {
	var err error
	version := ""

	switch name {
	case "flatcar":
		version, err = getLatestFlatcarRelease(constraint)
		if err != nil {
			return "", microerror.Mask(err)
		}
	case kubernetesComponentName:
		version, err = getLatestGithubRelease(githubToken, kubernetesGitHubOwner, kubernetesGitHubRepo, nil)
		// strip the "Kubernetes " prefix from the version
		version, _ = strings.CutPrefix(version, "Kubernetes ")
		if err != nil {
			return "", microerror.Mask(err)
		}
	case "os-tooling":
		version, err = getLatestGithubRelease(githubToken, "giantswarm", "capi-image-builder", constraint)
		if err != nil {
			return "", microerror.Mask(err)
		}
	default:
		version, err = getLatestGithubRelease(githubToken, "giantswarm", name, constraint)
		if err != nil {
			return "", microerror.Mask(err)
		}
	}

	version = strings.TrimPrefix(version, "v")

	return version, nil
}

func getLatestGithubRelease(githubToken string, owner string, name string, constraint *semver.Range) (string, error) {
	client, err := github.NewClient(github.WithAuthToken(githubToken))
	if err != nil {
		return "", microerror.Mask(err)
	}

	owner, candidateNames := getRepoCandidates(owner, name)

	version := ""
	var latestErr error

	for _, n := range candidateNames {
		opt := &github.ListOptions{
			PerPage: 100,
		}

		// Collect all valid releases and find the highest version by semver
		type releaseVersion struct {
			name    string
			version semver.Version
		}
		var validReleases []releaseVersion

		for i := 0; i < 5; i++ { // Cap at 5 pages to be safe
			releases, resp, err := client.Repositories.ListReleases(context.Background(), owner, n, opt)
			if IsGithubNotFound(err) {
				latestErr = err
				break // Try next candidate
			} else if err != nil {
				return "", microerror.Mask(err)
			}

			for _, release := range releases {
				if release.GetPrerelease() || release.GetDraft() {
					continue
				}
				if release.Name == nil {
					continue
				}

				vStr := *release.Name
				vStr = strings.TrimPrefix(vStr, "v")

				v, err := semver.ParseTolerant(vStr)
				if err != nil {
					continue
				}

				// Skip pre-release versions (e.g., v1.0.0-alpha) even if not marked as prerelease
				if len(v.Pre) > 0 {
					continue
				}

				// If constraint is provided, only include versions that match it
				if constraint != nil && !(*constraint)(v) {
					continue
				}

				validReleases = append(validReleases, releaseVersion{name: *release.Name, version: v})
			}

			if resp.NextPage == 0 {
				break
			}
			opt.Page = resp.NextPage
		}

		if len(validReleases) > 0 {
			// Sort by version descending to get the highest version first
			sort.Slice(validReleases, func(i, j int) bool {
				return validReleases[i].version.GT(validReleases[j].version)
			})
			version = validReleases[0].name
			break
		}
	}

	if version == "" {
		return "", microerror.Mask(latestErr)
	}

	version = strings.TrimPrefix(version, "v")

	return version, nil
}

// getLatestK8sVersion returns the latest patch version for a given k8s major.minor version.
// newestVersion returns the highest of the versions that satisfy the constraint.
// A nil constraint allows every version. The constraint comes from the
// requests.yaml of the provider, where a single version is a pin.
func newestVersion(versions []semver.Version, constraint *semver.Range) (semver.Version, bool) {
	var newest semver.Version
	found := false
	for _, v := range versions {
		if constraint != nil && !(*constraint)(v) {
			continue
		}
		if !found || v.GT(newest) {
			newest = v
			found = true
		}
	}

	return newest, found
}

func getLatestK8sVersion(githubToken string, major uint64, constraint *semver.Range) (string, error) {
	client, err := github.NewClient(github.WithAuthToken(githubToken))
	if err != nil {
		return "", microerror.Mask(err)
	}

	opt := &github.ListOptions{PerPage: 100}
	var allReleases []*github.RepositoryRelease
	for {
		releases, resp, err := client.Repositories.ListReleases(context.Background(), kubernetesGitHubOwner, kubernetesGitHubRepo, opt)
		if err != nil {
			return "", microerror.Mask(err)
		}
		allReleases = append(allReleases, releases...)
		if resp.NextPage == 0 {
			break
		}
		opt.Page = resp.NextPage
	}

	var versions []semver.Version
	for _, rel := range allReleases {
		if rel.GetPrerelease() {
			continue
		}

		versionName := rel.GetName()
		// Some release names have a "Kubernetes " prefix
		versionName = strings.TrimPrefix(versionName, "Kubernetes ")
		v, err := semver.ParseTolerant(versionName)
		if err != nil {
			continue
		}

		if v.Major == 1 && v.Minor == major {
			versions = append(versions, v)
		}
	}

	if len(versions) == 0 {
		return "", microerror.Maskf(releaseNotFoundError, "no kubernetes release found for major version v1.%d", major)
	}

	latest, found := newestVersion(versions, constraint)
	if !found {
		return "", microerror.Maskf(releaseNotFoundError, "no kubernetes v1.%d release satisfies the constraint in requests.yaml", major)
	}

	return latest.String(), nil
}

// getLatestReleaseForMinor fetches the latest patch version for a given minor version of a component.
// e.g., for minorVersion "1.31", it might return "1.31.9"
func getLatestReleaseForMinor(githubToken, owner, repo, minorVersion string) (string, error) {
	ctx := context.Background()
	client, err := github.NewClient(github.WithAuthToken(githubToken))
	if err != nil {
		return "", microerror.Mask(err)
	}

	// Note: repo is already the resolved repository name from GetRepoName,
	// so we use it directly without calling getRepoCandidates
	var latestVersion string
	var latestSemver semver.Version
	var lastErr error

	// Use the repo name directly as it's already resolved
	for _, repoCandidate := range []string{repo} {
		// Get all releases from the repository
		opt := &github.ListOptions{
			PerPage: 100, // Get more releases to ensure we find the latest patch
		}

		var releasesForCandidate []*github.RepositoryRelease
		for {
			releases, resp, err := client.Repositories.ListReleases(ctx, owner, repoCandidate, opt)
			if err != nil {
				// Check for 404 Not Found, and try the next candidate repo.
				if ghErr, ok := err.(*github.ErrorResponse); ok && ghErr.Response.StatusCode == http.StatusNotFound {
					lastErr = err
					goto nextCandidate
				}
				// For other errors, we fail.
				return "", microerror.Mask(err)
			}

			releasesForCandidate = append(releasesForCandidate, releases...)

			if resp.NextPage == 0 {
				break
			}
			opt.Page = resp.NextPage
		}

		for _, release := range releasesForCandidate {
			if release.Name == nil {
				continue
			}

			versionStr := *release.Name
			// Strip "Kubernetes " prefix if present (for kubernetes/kubernetes)
			versionStr = strings.TrimPrefix(versionStr, "Kubernetes ")
			// Strip "v" prefix if present
			versionStr = strings.TrimPrefix(versionStr, "v")

			// Skip releases of other minors.
			if !strings.HasPrefix(versionStr, minorVersion+".") {
				continue
			}

			version, err := semver.ParseTolerant(versionStr)
			if err != nil {
				continue
			}

			// Check if this version matches our target minor version and is newer than what we found
			currentMinor := fmt.Sprintf("%d.%d", version.Major, version.Minor)
			if currentMinor == minorVersion {
				if latestVersion == "" || version.GT(latestSemver) {
					latestSemver = version
					latestVersion = versionStr
				}
			}
		}

		// If we found a version, we can break from the candidate loop.
		if latestVersion != "" {
			break
		}

	nextCandidate:
	}

	if latestVersion == "" {
		if lastErr != nil {
			return "", microerror.Mask(lastErr)
		}
		return "", microerror.Mask(fmt.Errorf("no stable release found for %s/%s minor version %s", owner, repo, minorVersion))
	}

	return latestVersion, nil
}

func getRepoCandidates(owner, name string) (string, []string) {
	// Try to get repo name from KnownComponents map
	var repoName string
	var newOwner string
	newOwner, repoName = changelog.GetRepoName(name)
	if repoName != "" {
		owner = newOwner
		// The repo name from GetRepoName is already the full repo name (e.g., "aws-cloud-controller-manager-app")
		// so we should use it directly without the fallback suffix logic
		return owner, []string{repoName}
	}

	// Fallback to old logic if not in map.
	// This handles apps that aren't explicitly configured in KnownComponents
	var candidateNames []string
	if strings.HasSuffix(name, "-app") {
		candidateNames = []string{name, strings.TrimSuffix(name, "-app")}
	} else {
		candidateNames = []string{fmt.Sprintf("%s-app", name), name}
	}

	return owner, candidateNames
}

// extractKubernetesMinorFromReleaseName attempts to extract a Kubernetes minor version
// from a release name pattern. For example:
// - "v31.0.0" -> "1.31" (mapping v31 to k8s 1.31)
// - "v30.0.0" -> "1.30" (mapping v30 to k8s 1.30)
// - "v33.0.0" -> "1.33"
// Returns the minor version string (like "1.31") or empty string if pattern doesn't match
func extractKubernetesMinorFromReleaseName(releaseName string) string {
	releaseName = strings.TrimPrefix(releaseName, "v")

	// Parse the release version using semver
	releaseVersion, err := semver.ParseTolerant(releaseName)
	if err != nil {
		return ""
	}

	// The pattern maps the major version of the release to a Kubernetes minor version
	// For example: release v31 → k8s 1.31, release v30 → k8s 1.30
	releaseMajor := releaseVersion.Major

	// Convert to kubernetes version pattern: release major = k8s minor
	kubernetesMinor := fmt.Sprintf("1.%d", releaseMajor)

	return kubernetesMinor
}

// autoDetectVersion attempts to automatically detect and fetch the appropriate
// version based on the release name pattern
func autoDetectVersion(githubToken, releaseName, componentName string) (string, error) {
	kubernetesMinor := extractKubernetesMinorFromReleaseName(releaseName)
	if kubernetesMinor == "" {
		return "", microerror.Mask(fmt.Errorf("could not extract Kubernetes minor version from release name: %s", releaseName))
	}

	owner, repoName := changelog.GetRepoName(componentName)
	if repoName == "" {
		return "", microerror.Mask(fmt.Errorf("could not get repository for app %s", componentName))
	}

	latestVersion, err := getLatestReleaseForMinor(githubToken, owner, repoName, kubernetesMinor)
	if err != nil {
		return "", microerror.Mask(err)
	}

	return latestVersion, nil
}

func getLatestFlatcarRelease(constraint *semver.Range) (string, error) {
	url := env.FlatcarReleasesURL.Val()
	channel := env.FlatcarChannel.Val()

	var myClient = &http.Client{Timeout: 10 * time.Second}

	r, err := myClient.Get(url)
	if err != nil {
		return "", microerror.Mask(err)
	}
	defer func() { _ = r.Body.Close() }()

	type release struct {
		Channel string
	}

	target := make(map[string]release)

	data, err := io.ReadAll(r.Body)
	if err != nil {
		return "", microerror.Mask(err)
	}

	err = json.Unmarshal(data, &target)
	if err != nil {
		return "", microerror.Mask(err)
	}

	var versions []semver.Version
	for name, rel := range target {
		if rel.Channel == channel {
			ver, err := semver.ParseTolerant(name)
			if err != nil {
				continue
			}

			versions = append(versions, ver)
		}
	}

	latest, found := newestVersion(versions, constraint)
	if !found {
		if constraint != nil {
			return "", microerror.Maskf(releaseNotFoundError, "no flatcar release in channel %q satisfies the constraint in requests.yaml", channel)
		}
		// Kept as before: without any release the zero version is returned.
		return semver.Version{}.String(), nil
	}

	return latest.String(), nil
}

func getAppVersionFromHelmChart(githubToken string, name string, ref string) (string, error) {
	c := githubclient.Config{
		Logger:      logrus.StandardLogger(),
		AccessToken: githubToken,
	}

	client, err := githubclient.New(c)
	if err != nil {
		return "", microerror.Mask(err)
	}

	type repopath struct {
		repo string
		path string
	}

	namewithsuffix := ""
	namewithoutsuffix := ""

	if strings.HasSuffix(name, "-app") {
		namewithsuffix = name
		namewithoutsuffix = strings.TrimSuffix(name, "-app")
	} else {
		namewithoutsuffix = name
		namewithsuffix = fmt.Sprintf("%s-app", name)
	}

	candidates := []repopath{
		{
			repo: namewithsuffix,
			path: fmt.Sprintf("/helm/%s/Chart.yaml", namewithsuffix),
		},
		{
			repo: namewithsuffix,
			path: fmt.Sprintf("/helm/%s/Chart.yaml", namewithoutsuffix),
		},
		{
			repo: namewithoutsuffix,
			path: fmt.Sprintf("/helm/%s/Chart.yaml", namewithsuffix),
		},
		{
			repo: namewithoutsuffix,
			path: fmt.Sprintf("/helm/%s/Chart.yaml", namewithoutsuffix),
		},
	}

	if !strings.HasPrefix(ref, "v") {
		ref = fmt.Sprintf("v%s", ref)
	}

	var data []byte
	for _, candidate := range candidates {
		file, err := client.GetFile(context.Background(), "giantswarm", candidate.repo, candidate.path, ref)
		if err != nil {
			continue
		}

		data = file.Data
	}

	if len(data) == 0 {
		return "", microerror.Maskf(fileNotFoundError, "File /helm/%s/Chart.yaml not found in %s/%s at revision %s", name, "giantswarm", name, ref)
	}

	type chart struct {
		AppVersion string
	}

	crt := chart{}
	err = yaml.Unmarshal(data, &crt)
	if err != nil {
		return "", microerror.Mask(err)
	}

	ret := crt.AppVersion
	ret = strings.TrimPrefix(ret, "v")

	return ret, nil
}
