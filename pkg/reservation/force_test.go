package reservation_test

import (
	"context"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/giantswarm/devctl/v8/pkg/reservation"
)

// helm-controller can apply a new spec.postRenderers without a helm upgrade, so
// a commit that changes the bundle blocks of a HelmRelease also asks for a
// forced upgrade of it: reconcile.fluxcd.io/requestedAt and forceAt, with one
// new value.

const (
	requestedAtKey = "reconcile.fluxcd.io/requestedAt"
	forceAtKey     = "reconcile.fluxcd.io/forceAt"
)

// forceRequest is the force request on the rendered bundle HelmRelease, or ""
// when it carries none. It fails the test when the two annotations differ, as
// helm-controller then ignores them.
func forceRequest(t *testing.T, dir string) string {
	t.Helper()

	hr := mustObject(t, renderTree(t, dir, fixtureCluster, reservation.GitOpsSourceCollections), "HelmRelease/"+fixtureBundle)
	annotations, _ := hr["metadata"].(map[string]any)["annotations"].(map[string]any)
	requested, _ := annotations[requestedAtKey].(string)
	force, _ := annotations[forceAtKey].(string)
	if requested != force {
		t.Fatalf("%s %q and %s %q differ, so helm-controller ignores the force request", requestedAtKey, requested, forceAtKey, force)
	}

	return force
}

func TestReserveBundleMemberAsksForAForcedUpgrade(t *testing.T) {
	dir := bundleFixture(t, reservation.GitOpsSourceCollections, "")
	start := time.Now()

	if _, err := reservation.Reserve(bundleRequest(dir)); err != nil {
		t.Fatal(err)
	}

	got := forceRequest(t, dir)
	at, err := time.Parse(time.RFC3339Nano, got)
	if err != nil {
		t.Fatalf("the force request %q is not a time: %v", got, err)
	}
	if at.Before(start.Add(-time.Second)) || at.After(time.Now().Add(time.Second)) {
		t.Errorf("the force request %s is not the time of the reserve", got)
	}
}

var forceRequestValue = regexp.MustCompile(`(reconcile\.fluxcd\.io/(?:requestedAt|forceAt)): .*`)

// sameForceRequests puts one fixed value in each force request of a
// kustomization, as two runs never write the same one.
func sameForceRequests(s string) string {
	return forceRequestValue.ReplaceAllString(s, "$1: <time>")
}

// clearForceMarkers makes the force request markers of the collections
// kustomization old, and then reserves and releases another app, as a later
// commit that removes them.
func clearForceMarkers(t *testing.T, dir string) {
	t.Helper()

	path := filepath.Join(dir, pathCollections)
	old := forceRequestValue.ReplaceAllString(readFixtureFile(t, dir, pathCollections), `$1: "2026-01-01T00:00:00Z"`)
	if err := os.WriteFile(path, []byte(old), 0o600); err != nil {
		t.Fatal(err)
	}
	runGit(t, dir, "-c", "user.name=test", "-c", "user.email=test@example.com", "commit", "-qam", "an old force request")

	if _, err := reservation.Reserve(testRequest(dir)); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(readFixtureFile(t, dir, pathCollections), forceAtKey) {
		t.Fatalf("the reserve kept the old force request:\n%s", readFixtureFile(t, dir, pathCollections))
	}
	if _, err := reservation.Release(testReleaseRequest(dir)); err != nil {
		t.Fatal(err)
	}
}

// TestEachBundleChangeAsksForANewForcedUpgrade: reserve, extend, the release
// of one member and the release of the last one each change the bundle blocks,
// so each sets a new force request. The last one stays after the last block
// goes, as that change needs an upgrade too, and the CI guard accepts it.
func TestEachBundleChangeAsksForANewForcedUpgrade(t *testing.T) {
	dir := bundleFixture(t, reservation.GitOpsSourceCollections, "")
	seen := map[string]string{}
	step := func(name string) {
		t.Helper()
		got := forceRequest(t, dir)
		if got == "" {
			t.Fatalf("%s: no force request on the bundle", name)
		}
		if other, ok := seen[got]; ok {
			t.Errorf("%s: the force request %s is the one of %s, which helm-controller handled", name, got, other)
		}
		seen[got] = name
		if err := reservation.CheckBlockPatches(filepath.Join(dir, pathCollections)); err != nil {
			t.Errorf("%s: the CI guard refuses the kustomization: %v", name, err)
		}
	}

	if _, err := reservation.Reserve(bundleRequest(dir)); err != nil {
		t.Fatal(err)
	}
	step("reserve")
	reserveSecondMember(t, dir)
	step("reserve of a second member")
	if _, err := reservation.Extend(context.Background(), reservation.ExtendRequest{
		RepoDir:     dir,
		PullRequest: bundleRequest(dir).PullRequest,
		User:        testUser,
		DryRun:      true,
		Now:         time.Date(2026, 9, 15, 13, 0, 0, 0, time.UTC),
	}); err != nil {
		t.Fatalf("Extend: %v", err)
	}
	step("extend")
	releaseMember(t, dir, fixtureMemberChart)
	step("release of one member")
	releaseMember(t, dir, "loki")
	step("release of the last member")

	// A commit that does not change the bundle blocks keeps a fresh request.
	last := forceRequest(t, dir)
	if _, err := reservation.Reserve(testRequest(dir)); err != nil {
		t.Fatal(err)
	}
	if got := forceRequest(t, dir); got != last {
		t.Errorf("a reserve of another app changed the force request from %s to %s", last, got)
	}
}

// TestReserveOfAnotherAppAsksForNoForcedUpgrade: no bundle block, no marker.
func TestReserveOfAnotherAppAsksForNoForcedUpgrade(t *testing.T) {
	dir := bundleFixture(t, reservation.GitOpsSourceCollections, "")

	if _, err := reservation.Reserve(testRequest(dir)); err != nil {
		t.Fatal(err)
	}
	if got := forceRequest(t, dir); got != "" {
		t.Errorf("a reserve of an app outside the bundle asked for a forced upgrade at %s", got)
	}
}
