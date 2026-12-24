package release

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"regexp"
	"strings"
	"time"

	"github.com/blang/semver"
	"github.com/giantswarm/microerror"
	"github.com/google/go-github/v94/github"
)

// The repository AKS publishes its release notes in.
const (
	aksGitHubOwner = "Azure"
	aksGitHubRepo  = "AKS"
)

// The data of the AKS Release Tracker (https://releases.aks.azure.com), which
// lists the Kubernetes versions each region offers right now. It is the file
// the tracker's web page loads, needs no Azure credentials, and has no
// documented format.
const aksReleaseTrackerURL = "https://releases.aks.azure.com/parsed_data.json"

var (
	// Matches the release note line that announces new patch versions, e.g.
	// "Kubernetes patch versions `1.36.3`, `1.35.7`, and `1.34.10` are now available."
	aksPatchVersionsLine = regexp.MustCompile(`(?i)kubernetes patch versions?`)
	aksKubernetesVersion = regexp.MustCompile(`\b1\.\d+\.\d+\b`)
)

// parseAKSKubernetesVersions returns the Kubernetes patch versions that AKS
// release notes announce as available.
func parseAKSKubernetesVersions(releaseNotes string) []semver.Version {
	var versions []semver.Version
	for _, line := range strings.Split(releaseNotes, "\n") {
		if !aksPatchVersionsLine.MatchString(line) {
			continue
		}
		for _, match := range aksKubernetesVersion.FindAllString(line, -1) {
			v, err := semver.Parse(match)
			if err != nil {
				continue
			}
			versions = append(versions, v)
		}
	}
	return versions
}

// latestAKSKubernetesVersion returns the highest patch version of Kubernetes
// v1.<minor> among the given versions, which are the ones AKS offers.
func latestAKSKubernetesVersion(versions []semver.Version, minor uint64, constraint *semver.Range) (string, error) {
	if len(versions) == 0 {
		return "", microerror.Maskf(releaseNotFoundError, "found no kubernetes patch versions that AKS offers, the format of its release tracker and release notes may have changed")
	}

	var offered []semver.Version
	for _, v := range versions {
		if v.Major == 1 && v.Minor == minor {
			offered = append(offered, v)
		}
	}
	if len(offered) == 0 {
		return "", microerror.Maskf(kubernetesVersionNotOfferedError, "AKS lists no kubernetes v1.%d patch version, it may not offer it yet", minor)
	}

	latest, found := newestVersion(offered, constraint)
	if !found {
		return "", microerror.Maskf(releaseNotFoundError, "no kubernetes v1.%d patch version that AKS offers satisfies the constraint in requests.yaml", minor)
	}

	return latest.String(), nil
}

// aksReleaseTracker is the part of the AKS Release Tracker data that lists the
// Kubernetes versions per region.
type aksReleaseTracker struct {
	Sections struct {
		KubernetesSupportedVersions struct {
			Components struct {
				KubernetesVersions struct {
					// Regions grouped by geography.
					RegionalStatuses map[string][]struct {
						RegionName string
						Current    struct {
							KubernetesVersionList []struct {
								VersionName string
								IsLTS       bool
								IsPreview   bool
							}
						}
					}
				}
			}
		}
	}
}

// parseAKSReleaseTracker returns the Kubernetes patch versions that every
// region of the AKS Release Tracker data offers, so a version that is still
// rolling out is left out. Preview versions and the patch versions of Long
// Term Support are left out as well.
func parseAKSReleaseTracker(data []byte) ([]semver.Version, error) {
	var tracker aksReleaseTracker
	if err := json.Unmarshal(data, &tracker); err != nil {
		return nil, microerror.Mask(err)
	}

	regions := 0
	offeredIn := map[string]int{}
	for _, statuses := range tracker.Sections.KubernetesSupportedVersions.Components.KubernetesVersions.RegionalStatuses {
		for _, status := range statuses {
			seen := map[string]bool{}
			for _, v := range status.Current.KubernetesVersionList {
				if v.IsPreview || v.IsLTS || seen[v.VersionName] {
					continue
				}
				seen[v.VersionName] = true
			}
			if len(seen) == 0 {
				// A region without versions would empty the result.
				continue
			}
			regions++
			for name := range seen {
				offeredIn[name]++
			}
		}
	}

	var versions []semver.Version
	for name, count := range offeredIn {
		if count != regions {
			continue
		}
		v, err := semver.Parse(name)
		if err != nil {
			continue
		}
		versions = append(versions, v)
	}
	semver.Sort(versions)

	return versions, nil
}

// getAKSReleaseTrackerVersions returns the Kubernetes patch versions that AKS
// offers in every region, according to the AKS Release Tracker.
func getAKSReleaseTrackerVersions() ([]semver.Version, error) {
	client := &http.Client{Timeout: 60 * time.Second}

	resp, err := client.Get(aksReleaseTrackerURL)
	if err != nil {
		return nil, microerror.Mask(err)
	}
	defer func() { _ = resp.Body.Close() }()

	if resp.StatusCode != http.StatusOK {
		return nil, microerror.Maskf(releaseNotFoundError, "%s answered %s", aksReleaseTrackerURL, resp.Status)
	}

	data, err := io.ReadAll(resp.Body)
	if err != nil {
		return nil, microerror.Mask(err)
	}

	versions, err := parseAKSReleaseTracker(data)
	if err != nil {
		return nil, microerror.Mask(err)
	}
	if len(versions) == 0 {
		return nil, microerror.Maskf(releaseNotFoundError, "found no kubernetes versions in %s, its format may have changed", aksReleaseTrackerURL)
	}

	return versions, nil
}

// getAKSReleaseNotesVersions returns the Kubernetes patch versions that the
// AKS release notes announce.
func getAKSReleaseNotesVersions(githubToken string) ([]semver.Version, error) {
	client, err := github.NewClient(github.WithAuthToken(githubToken))
	if err != nil {
		return nil, microerror.Mask(err)
	}

	// The 100 most recent release notes span several years.
	releases, _, err := client.Repositories.ListReleases(context.Background(), aksGitHubOwner, aksGitHubRepo, &github.ListOptions{PerPage: 100})
	if err != nil {
		return nil, microerror.Mask(err)
	}

	var versions []semver.Version
	for _, rel := range releases {
		if rel.GetPrerelease() || rel.GetDraft() {
			continue
		}
		versions = append(versions, parseAKSKubernetesVersions(rel.GetBody())...)
	}

	return versions, nil
}

// getLatestAKSK8sVersion returns the latest patch version of Kubernetes
// v1.<minor> that AKS offers. AKS lags behind upstream Kubernetes, so the
// upstream tags do not tell which versions a cluster can be created with.
//
// The AKS Release Tracker tells which versions every region offers. The AKS
// release notes are the fallback for when the tracker can't be read: they
// announce a version when its rollout starts, but not every patch version gets
// an announcement, so they can be behind. Neither needs Azure credentials.
func getLatestAKSK8sVersion(githubToken string, minor uint64, constraint *semver.Range) (string, error) {
	versions, err := getAKSReleaseTrackerVersions()
	if err != nil {
		fmt.Fprintf(os.Stderr, "Warning: can't read the AKS Release Tracker, using the release notes of %s/%s instead: %s\n", aksGitHubOwner, aksGitHubRepo, err)

		versions, err = getAKSReleaseNotesVersions(githubToken)
		if err != nil {
			return "", microerror.Mask(err)
		}
	}

	return latestAKSKubernetesVersion(versions, minor, constraint)
}
