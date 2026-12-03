package reservation_test

import (
	"fmt"
	"strings"
	"testing"

	"helm.sh/helm/v4/pkg/chart/loader/archive"
	chart "helm.sh/helm/v4/pkg/chart/v2"
	"helm.sh/helm/v4/pkg/chart/v2/loader"

	"github.com/giantswarm/devctl/v8/pkg/reservation"
)

// standInRegistry is the bundle chart pull of the fixture: charts by OCI
// reference, with no network. It has the tags a registry would list.
type standInRegistry map[string]map[string]*chart.Chart

func (s standInRegistry) Tags(ref string) ([]string, error) {
	var tags []string
	for tag := range s[ref] {
		tags = append(tags, tag)
	}
	if len(tags) == 0 {
		return nil, fmt.Errorf("stand-in registry: no tags for %s", ref)
	}

	return tags, nil
}

func (s standInRegistry) Pull(ref, tag string) (*chart.Chart, error) {
	c, ok := s[ref][tag]
	if !ok {
		return nil, fmt.Errorf("stand-in registry: no %s:%s", ref, tag)
	}

	return c, nil
}

// serve makes req read its bundle charts from s.
func (s standInRegistry) serve(req *reservation.Request) {
	req.BundleTags, req.BundleChart = s.Tags, s.Pull
}

const bundleRef = "gsoci.azurecr.io/charts/giantswarm/" + fixtureBundle

// bundleValues has two members on the chart alloy and one on loki.
const bundleValues = `apps:
  alloyLogs:
    chartName: alloy
    version: 1.0.0
  alloyMetrics:
    chartName: alloy
    version: 1.0.0
  loki:
    chartName: loki
    version: 2.0.0
`

// flux-style: one OCIRepository and one HelmRelease per member.
const bundleTemplate = `{{- range $key, $app := .Values.apps }}
---
apiVersion: source.toolkit.fluxcd.io/v1
kind: OCIRepository
metadata:
  name: {{ $key }}
  namespace: giantswarm
  labels:
    LABEL: {{ $app.chartName }}
spec:
  interval: 10m
  ref:
    tag: {{ $app.version }}
  url: oci://gsoci.azurecr.io/charts/giantswarm/{{ $app.chartName }}
{{- end }}
`

// appCRTemplate is the old shape: one App CR per member.
const appCRTemplate = `{{- range $key, $app := .Values.apps }}
---
apiVersion: application.giantswarm.io/v1alpha1
kind: App
metadata:
  name: {{ $key }}
  namespace: giantswarm
spec:
  name: {{ $app.chartName }}
  version: {{ $app.version }}
{{- end }}
`

// bundleChart builds a bundle chart of the stand-in registry from its values and
// its one template. It panics on a bad chart, as it builds a constant.
func bundleChart(values, template string) *chart.Chart {
	c, err := loader.LoadFiles([]*archive.BufferedFile{
		{Name: "Chart.yaml", Data: []byte("apiVersion: v2\nname: " + fixtureBundle + "\nversion: 1.2.3\n")},
		{Name: "values.yaml", Data: []byte(values)},
		{Name: "templates/members.yaml", Data: []byte(template)},
	})
	if err != nil {
		panic(err)
	}

	return c
}

// labelledBundle is a bundle whose member sources carry the member label.
func labelledBundle() *chart.Chart {
	return bundleChart(bundleValues, labelledTemplate)
}

var labelledTemplate = strings.ReplaceAll(bundleTemplate, "LABEL", "bundle.giantswarm.io/member-chart")

// bundleAt is a registry that serves c as the one version the fixture's bundle
// source asks for (the tag 1.2.3).
func bundleAt(c *chart.Chart) standInRegistry {
	return standInRegistry{bundleRef: {"1.2.3": c}}
}

// offlineOnly makes a bundle template fail to render without the values a
// cluster gives, as a real bundle does that reads its cluster name.
const offlineOnly = `{{- $cluster := required "clusterName" .Values.clusterName }}
`

func TestReserveBundleRefusesABundleThatDoesNotQualify(t *testing.T) {
	for _, tc := range []struct {
		name     string
		values   string
		template string
		is       func(error) bool
		mentions []string
		// readsRender: the check reads the render, so the file check names the render error.
		readsRender bool
	}{
		{"app CRs", bundleValues, appCRTemplate,
			reservation.IsAppNotSupported, []string{fixtureBundle, "App", "Flux"}, true},
		{"app CRs, quoted kind", bundleValues, strings.Replace(appCRTemplate, "kind: App", `kind: "App" # old shape`, 1),
			reservation.IsAppNotSupported, []string{fixtureBundle, "App", "Flux"}, true},
		{"chart not a member", "apps:\n  loki:\n    chartName: loki\n    version: 2.0.0\n", labelledTemplate,
			reservation.IsAppNotFound, []string{fixtureBundle, fixtureMemberChart, "apps.<key>.chartName", "loki"}, false},
		{"chart not a member, null apps entry", "apps:\n  disabled:\n  loki:\n    chartName: loki\n", labelledTemplate,
			reservation.IsAppNotFound, []string{fixtureBundle, fixtureMemberChart, "loki"}, false},
		{"label missing", bundleValues, strings.ReplaceAll(bundleTemplate, "LABEL", "some.other/label"),
			reservation.IsAppNotSupported, []string{fixtureBundle, "bundle.giantswarm.io/member-chart", "OCIRepository"}, true},
	} {
		for _, render := range []struct{ name, template string }{
			{"rendered", tc.template},
			{"not renderable offline", offlineOnly + tc.template},
		} {
			mentions := tc.mentions
			if render.name != "rendered" && tc.readsRender {
				// A full slice expression, so the append copies and leaves tc.mentions alone.
				mentions = append(mentions[:len(mentions):len(mentions)], "clusterName")
			}
			t.Run(tc.name+", "+render.name, func(t *testing.T) {
				dir := bundleFixture(t, reservation.GitOpsSourceCollections, "")
				head, _ := headFiles(t, dir)
				req := bundleRequest(dir)
				bundleAt(bundleChart(tc.values, render.template)).serve(&req)

				_, err := reservation.Reserve(req)
				assertRefused(t, dir, head, err, tc.is, mentions...)
				if render.name != "rendered" && !tc.readsRender && strings.Contains(err.Error(), "clusterName") {
					t.Errorf("refusal names the render error, but the check reads values.yaml: %v", err)
				}
			})
		}
	}
}

// TestReserveBundleChecksTheFilesOfABundleThatCannotRenderOffline: a bundle
// whose templates need cluster values still qualifies by the files of its chart,
// and a Giant Swarm label on its objects is not an App CR.
func TestReserveBundleChecksTheFilesOfABundleThatCannotRenderOffline(t *testing.T) {
	teamLabel := strings.Replace(labelledTemplate, "  labels:\n", "  labels:\n    application.giantswarm.io/team: honeybadger\n", 1)
	dir := bundleFixture(t, reservation.GitOpsSourceCollections, "")
	req := bundleRequest(dir)
	bundleAt(bundleChart(bundleValues, offlineOnly+teamLabel)).serve(&req)

	if _, err := reservation.Reserve(req); err != nil {
		t.Fatalf("Reserve: %v", err)
	}
}

// TestReserveBundleChecksTheNewestVersionTheRefAllows: with a semver ref, the
// check reads the highest version of the range that the semverFilter lets
// through, as Flux does, not the first or the last one the registry lists.
func TestReserveBundleChecksTheNewestVersionTheRefAllows(t *testing.T) {
	unlabelled := bundleChart(bundleValues, strings.ReplaceAll(bundleTemplate, "LABEL", "some.other/label"))
	const stableOnly = `semver: ">=0.0.0-0"
    semverFilter: ^[0-9]+\.[0-9]+\.[0-9]+$`
	for _, tc := range []struct {
		name    string
		ref     string
		tags    map[string]*chart.Chart
		refused string
	}{
		{"newest in range is labelled", `semver: ">=1.0.0 <2.0.0"`, map[string]*chart.Chart{"1.2.3": unlabelled, "1.10.0": labelledBundle(), "2.0.0": unlabelled}, ""},
		{"newest in range is not", `semver: ">=1.0.0 <2.0.0"`, map[string]*chart.Chart{"1.2.3": labelledBundle(), "1.10.0": unlabelled, "2.0.0": labelledBundle()}, "1.10.0"},
		{"semver wins over tag, as in Flux", "tag: 1.2.3\n    semver: \">=1.0.0 <2.0.0\"", map[string]*chart.Chart{"1.2.3": labelledBundle(), "1.10.0": unlabelled}, "1.10.0"},
		{"the filter reads the OCI tag, with _ for +", "semver: \">=0.0.0-0\"\n    semverFilter: _abc$", map[string]*chart.Chart{"1.10.0": unlabelled, "1.10.0+abc": labelledBundle()}, ""},
		{"newest tag the filter lets through is not labelled", stableOnly, map[string]*chart.Chart{"1.10.0": unlabelled, "1.10.1-dev": labelledBundle()}, "1.10.0"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			opts := bundleOptions(reservation.GitOpsSourceCollections, "")
			const path = "bases/collections/demo/bundle.yaml"
			opts.extraFiles[path] = strings.Replace(opts.extraFiles[path], "tag: 1.2.3", tc.ref, 1)
			dir := newGitOpsFixture(t, opts)
			head, _ := headFiles(t, dir)
			req := bundleRequest(dir)
			standInRegistry{bundleRef: tc.tags}.serve(&req)

			_, err := reservation.Reserve(req)
			if tc.refused == "" {
				if err != nil {
					t.Fatalf("Reserve: %v", err)
				}
				return
			}
			assertRefused(t, dir, head, err, reservation.IsAppNotSupported, tc.refused)
		})
	}
}

// TestReserveBundleRefusesARangeNoVersionSatisfies: a registry with no version in
// the ref's range is a registry or cluster configuration problem, not a wrong
// --app or --bundle, so it is an invalid configuration.
func TestReserveBundleRefusesARangeNoVersionSatisfies(t *testing.T) {
	opts := bundleOptions(reservation.GitOpsSourceCollections, "")
	const path = "bases/collections/demo/bundle.yaml"
	opts.extraFiles[path] = strings.Replace(opts.extraFiles[path], "tag: 1.2.3", `semver: ">=3.0.0"`, 1)
	dir := newGitOpsFixture(t, opts)
	head, _ := headFiles(t, dir)
	req := bundleRequest(dir)
	bundleAt(labelledBundle()).serve(&req)

	_, err := reservation.Reserve(req)
	assertRefused(t, dir, head, err, reservation.IsInvalidConfig, ">=3.0.0", bundleRef)
}

// TestReserveBundleRefusesARefItCannotFollow: a ref that pins a digest, or a
// semverFilter that is not a regular expression, is a bundle source devctl cannot
// map to the version Flux deploys; a filter that lets no version through is a
// configuration problem, like an empty range.
func TestReserveBundleRefusesARefItCannotFollow(t *testing.T) {
	for _, tc := range []struct {
		name     string
		ref      string
		is       func(error) bool
		mentions []string
	}{
		{"digest", "tag: 1.2.3\n    digest: sha256:0123", reservation.IsAppNotSupported, []string{"digest"}},
		{"filter not a regexp", "semver: \">=1.0.0\"\n    semverFilter: \"(\"", reservation.IsAppNotSupported, []string{"semverFilter", "("}},
		{"filter lets nothing through", "semver: \">=1.0.0\"\n    semverFilter: ^9", reservation.IsInvalidConfig, []string{">=1.0.0", "^9"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			opts := bundleOptions(reservation.GitOpsSourceCollections, "")
			const path = "bases/collections/demo/bundle.yaml"
			opts.extraFiles[path] = strings.Replace(opts.extraFiles[path], "tag: 1.2.3", tc.ref, 1)
			dir := newGitOpsFixture(t, opts)
			head, _ := headFiles(t, dir)
			req := bundleRequest(dir)
			bundleAt(labelledBundle()).serve(&req)

			_, err := reservation.Reserve(req)
			assertRefused(t, dir, head, err, tc.is, tc.mentions...)
		})
	}
}

// TestReserveBundleRefusesAChartThatCannotBePulled: a registry that has no such
// version is a configuration problem too.
func TestReserveBundleRefusesAChartThatCannotBePulled(t *testing.T) {
	dir := bundleFixture(t, reservation.GitOpsSourceCollections, "")
	head, _ := headFiles(t, dir)
	req := bundleRequest(dir)
	standInRegistry{bundleRef: {"9.9.9": labelledBundle()}}.serve(&req)

	_, err := reservation.Reserve(req)
	assertRefused(t, dir, head, err, reservation.IsInvalidConfig, bundleRef, "1.2.3")
}

// laterPostRenderer is a kustomization whose patchesJson6902, which kustomize
// runs after patches:, appends a post-renderer to the bundle's HelmRelease:
// after the reservation block.
const laterPostRenderer = `apiVersion: kustomize.config.k8s.io/v1beta1
kind: Kustomization
resources:
  - ../../../bases/collections/demo
patchesJson6902:
  - target:
      kind: HelmRelease
      name: ` + fixtureBundle + `
    patch: |-
      - op: add
        path: /spec/postRenderers/-
        value:
          kustomize:
            patches:
              - target:
                  kind: Deployment
                patch: |-
                  - op: add
                    path: /metadata/labels/late
                    value: "true"
`

func TestReserveBundleRefusesAPostRendererAfterTheReservationOne(t *testing.T) {
	opts := bundleOptions(reservation.GitOpsSourceCollections, existingPostRenderer)
	opts.extraFiles[pathCollections] = laterPostRenderer
	dir := newGitOpsFixture(t, opts)
	head, _ := headFiles(t, dir)

	_, err := reservation.Reserve(bundleRequest(dir))
	assertRefused(t, dir, head, err, reservation.IsAppNotSupported, fixtureBundle, "after a reservation post-renderer", "patchesJson6902")
}

// TestReserveBundleChecksAMemberTheBundleDisablesByDefault: the check renders the
// bundle with the member enabled, as a cluster that runs the member enables it.
func TestReserveBundleChecksAMemberTheBundleDisablesByDefault(t *testing.T) {
	values := strings.ReplaceAll(bundleValues, "    version:", "    enabled: false\n    version:")
	template := strings.Replace(labelledTemplate, "{{- range $key, $app := .Values.apps }}", "{{- range $key, $app := .Values.apps }}{{- if $app.enabled }}", 1) + "{{- end }}\n"
	dir := bundleFixture(t, reservation.GitOpsSourceCollections, "")
	req := bundleRequest(dir)
	bundleAt(bundleChart(values, template)).serve(&req)

	if _, err := reservation.Reserve(req); err != nil {
		t.Fatalf("Reserve: %v", err)
	}
}
