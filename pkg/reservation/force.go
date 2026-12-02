package reservation

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/giantswarm/microerror"
	"github.com/go-git/go-git/v5"
	gitobject "github.com/go-git/go-git/v5/plumbing/object"
)

// helm-controller (v1.4.5) can take a new spec.postRenderers as applied with no
// helm upgrade: a chart upgrade in flight absorbs the new generation. A force
// request survives that, as helm-controller checks it again after each action.
// So each commit that changes the bundle blocks of a HelmRelease also asks for a
// forced upgrade of it, from a marker block of its own. The marker stays after
// the last bundle block goes, as that change needs the upgrade too; a later
// commit removes it.

const (
	// forceMarkerPrefix names the marker block of a HelmRelease, "<namespace>/<name>".
	// A chart name holds no "/", so no reservation block has a marker's name.
	forceMarkerPrefix = "force upgrade of " + helmReleaseKind + " "
	// forceMarkerMaxAge is how long a marker with no bundle block stays. By then
	// helm-controller handled it.
	forceMarkerMaxAge = time.Hour

	reconcileRequestAnnotation = "reconcile.fluxcd.io/requestedAt"
	forceRequestAnnotation     = "reconcile.fluxcd.io/forceAt"
)

// markForcedUpgrades sets the force request markers in the kustomizations among
// files, the repo-relative paths a commit stages: a new marker for each
// HelmRelease whose bundle blocks differ from HEAD, and none for a HelmRelease
// with no bundle block and a marker older than forceMarkerMaxAge.
func markForcedUpgrades(repo *git.Repository, repoDir string, files []string, now time.Time) error {
	var head *gitobject.Commit
	if ref, err := repo.Head(); err == nil {
		if head, err = repo.CommitObject(ref.Hash()); err != nil {
			return microerror.Mask(err)
		}
	}
	for _, f := range files {
		if filepath.Base(f) != "kustomization.yaml" {
			continue
		}
		path := filepath.Join(repoDir, filepath.FromSlash(f))
		lines, err := readLines(path)
		if errors.Is(err, os.ErrNotExist) {
			continue
		} else if err != nil {
			return microerror.Mask(err)
		}
		var was []string
		if head != nil {
			if file, err := head.File(f); err == nil {
				content, err := file.Contents()
				if err != nil {
					return microerror.Mask(err)
				}
				was = strings.Split(content, "\n")
			}
		}

		current := bundleSegments(lines)
		before := bundleSegments(was)
		for release, at := range forceMarkers(lines) {
			if _, ok := current[release]; ok || now.Sub(at) < forceMarkerMaxAge {
				continue
			}
			if err := removeBlock(path, forceMarkerPrefix+release); err != nil {
				return microerror.Mask(err)
			}
		}
		var changed []string
		for release, text := range current {
			if before[release] != text {
				changed = append(changed, release)
			}
		}
		for release := range before {
			if _, ok := current[release]; !ok {
				changed = append(changed, release)
			}
		}
		slices.Sort(changed)
		for _, release := range changed {
			block, err := forceMarkerBlock(release, now)
			if err != nil {
				return microerror.Mask(err)
			}
			if err := writeBlock(path, forceMarkerPrefix+release, block); err != nil {
				return microerror.Mask(err)
			}
		}
	}

	return nil
}

// forceMarkerBlock is the marker block of release, "<namespace>/<name>": a
// strategic merge patch that sets both annotations of a force request to now.
func forceMarkerBlock(release string, now time.Time) ([]string, error) {
	namespace, name, _ := strings.Cut(release, "/")
	token := now.UTC().Format(time.RFC3339Nano)
	body, err := marshalYAML(map[string]any{
		"apiVersion": "helm.toolkit.fluxcd.io/v2",
		"kind":       helmReleaseKind,
		"metadata": map[string]any{
			"name":      name,
			"namespace": namespace,
			"annotations": map[string]any{
				reconcileRequestAnnotation: token,
				forceRequestAnnotation:     token,
			},
		},
	})
	if err != nil {
		return nil, microerror.Mask(err)
	}
	chart := forceMarkerPrefix + release
	block := []string{
		fmt.Sprintf(blockBeginMarker, chart),
		"- target:",
		"    kind: " + helmReleaseKind,
		"    name: " + name,
		"    namespace: " + namespace,
		"  patch: |-",
	}
	for _, l := range strings.Split(strings.TrimRight(string(body), "\n"), "\n") {
		block = append(block, "    "+l)
	}

	return append(block, fmt.Sprintf(blockEndMarker, chart)), nil
}

// forceMarkerOf is the HelmRelease of a marker's begin line, and false for any
// other line.
func forceMarkerOf(line string) (string, bool) {
	rest, ok := strings.CutPrefix(strings.TrimSpace(line), "# BEGIN reservation of "+forceMarkerPrefix)
	if !ok {
		return "", false
	}
	release, _, ok := strings.Cut(rest, ",")

	return release, ok
}

// forceMarkers maps the HelmRelease of each marker in lines to the time of its
// force request. A value that is not a time maps to the zero time, so it counts
// as old.
func forceMarkers(lines []string) map[string]time.Time {
	markers := map[string]time.Time{}
	release := ""
	for _, l := range lines {
		if r, ok := forceMarkerOf(l); ok {
			release = r
			markers[release] = time.Time{}
			continue
		}
		if isBlockEnd(l) {
			release = ""
		}
		if v, ok := strings.CutPrefix(strings.TrimSpace(l), forceRequestAnnotation+":"); ok && release != "" {
			markers[release], _ = time.Parse(time.RFC3339Nano, strings.Trim(strings.TrimSpace(v), `"'`))
		}
	}

	return markers
}

// bundleSegments maps each HelmRelease, "<namespace>/<name>", that a bundle
// block patches to the text of its patches in all reservation blocks of lines,
// markers excluded.
func bundleSegments(lines []string) map[string]string {
	segments := map[string]string{}
	in, marker, release := blockMask(lines), false, ""
	for i, l := range lines {
		if isBlockBegin(l) {
			_, marker = forceMarkerOf(l)
			release = ""
		}
		if !in[i] || marker {
			continue
		}
		t := strings.TrimSpace(l)
		switch {
		case t == "- target:":
			release = ""
		case t == "kind: "+helmReleaseKind && i+2 < len(lines):
			name := strings.TrimPrefix(strings.TrimSpace(lines[i+1]), "name: ")
			namespace := strings.TrimPrefix(strings.TrimSpace(lines[i+2]), "namespace: ")
			release = namespace + "/" + name
		}
		if release != "" {
			segments[release] += t + "\n"
		}
	}

	return segments
}
