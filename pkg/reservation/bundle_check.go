package reservation

import (
	"context"
	"fmt"
	"regexp"
	"sort"
	"strings"
	"time"

	"github.com/Masterminds/semver/v3"
	"github.com/giantswarm/microerror"
	"github.com/google/go-containerregistry/pkg/authn"
	"github.com/google/go-containerregistry/pkg/name"
	"github.com/google/go-containerregistry/pkg/v1/remote"
	"github.com/google/go-containerregistry/pkg/v1/types"
	"helm.sh/helm/v4/pkg/chart/common"
	"helm.sh/helm/v4/pkg/chart/common/util"
	chart "helm.sh/helm/v4/pkg/chart/v2"
	"helm.sh/helm/v4/pkg/chart/v2/loader"
	"helm.sh/helm/v4/pkg/engine"
)

// helmChartLayer is the media type of the layer that holds a chart in an OCI
// registry.
const helmChartLayer types.MediaType = "application/vnd.cncf.helm.chart.content.v1.tar+gzip"

// bundleRegistryTimeout bounds each read of the bundle registry, so that a
// registry that accepts the connection and stalls cannot hold a CI job. It is a
// variable for the test.
var bundleRegistryTimeout = 60 * time.Second

// ociTag and fromOCITag map a version to its OCI tag and back: a tag cannot
// hold `+`, so helm and Flux store it as `_`.
func ociTag(version string) string { return strings.ReplaceAll(version, "+", "_") }
func fromOCITag(tag string) string { return strings.ReplaceAll(tag, "_", "+") }

// bundleTags lists the versions of the chart at ref, the chart's path in the
// registry without the oci:// scheme. Like the other engines it reads no
// credential store: the registry is read anonymously.
func bundleTags(ref string) ([]string, error) {
	repo, err := name.NewRepository(ref)
	if err != nil {
		return nil, microerror.Mask(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), bundleRegistryTimeout)
	defer cancel()
	tags, err := remote.List(repo, remote.WithAuth(authn.Anonymous), remote.WithContext(ctx))
	for i, t := range tags {
		tags[i] = fromOCITag(t)
	}

	return tags, microerror.Mask(err)
}

// pullBundle loads the chart at ref and tag, anonymously.
func pullBundle(ref, tag string) (*chart.Chart, error) {
	tagRef, err := name.NewTag(ref + ":" + ociTag(tag))
	if err != nil {
		return nil, microerror.Mask(err)
	}
	// The context also bounds the layer read below.
	ctx, cancel := context.WithTimeout(context.Background(), bundleRegistryTimeout)
	defer cancel()
	img, err := remote.Image(tagRef, remote.WithAuth(authn.Anonymous), remote.WithContext(ctx))
	if err != nil {
		return nil, microerror.Mask(err)
	}
	layers, err := img.Layers()
	if err != nil {
		return nil, microerror.Mask(err)
	}
	for _, l := range layers {
		if mt, err := l.MediaType(); err != nil || mt != helmChartLayer {
			continue
		}
		r, err := l.Compressed()
		if err != nil {
			return nil, microerror.Mask(err)
		}
		defer func() { _ = r.Close() }()
		c, err := loader.LoadArchive(r)

		return c, microerror.Mask(err)
	}

	return nil, microerror.Maskf(invalidConfigError, "%s:%s has no Helm chart layer", ref, tag)
}

// checkBundleChart is the bundle check: a kustomize patch whose target matches
// nothing is skipped without an error, and the bot has no cluster access, so a
// reservation of a bundle that cannot honor it must be refused here. It pulls
// the bundle chart at the newest version that the ref of the bundle's source
// allows, and refuses a chart that renders App CRs, that has no member of
// chart, or whose member OCIRepository has no member label.
//
// Flux can pick a newer bundle version after the reservation, and that version
// can drop the member. Nothing here can see that.
func checkBundleChart(req Request, memberChart string, resolved blockResolution) error {
	if req.Bundle == "" {
		return nil
	}
	// Both lookups refuse a bundle with no source before this check.
	source := resolved.sources[0]
	url, _ := source.nested("spec", "url").(string)
	ref := strings.TrimPrefix(url, "oci://")

	tag, err := bundleTag(req.BundleTags, ref, source)
	if err != nil {
		return microerror.Mask(err)
	}
	c, err := req.BundleChart(ref, tag)
	if err != nil {
		return microerror.Maskf(invalidConfigError, "pulling the bundle %s:%s: %v", ref, tag, err)
	}

	return microerror.Mask(checkBundleMember(c, req.Bundle, tag, memberChart))
}

// bundleTag is the tag Flux picks for the ref of source: the highest version of
// its semver range that its semverFilter lets through, else its tag. Flux reads a
// digest before both, and devctl cannot map a digest to a version.
func bundleTag(list func(ref string) ([]string, error), ref string, source object) (string, error) {
	if digest, _ := source.nested("spec", "ref", "digest").(string); digest != "" {
		return "", microerror.Maskf(appNotSupportedError, "%s %s pins spec.ref.digest, so devctl cannot tell which bundle version Flux deploys", ociRepositoryKind, source.name())
	}
	rng, _ := source.nested("spec", "ref", "semver").(string)
	if rng == "" {
		if tag, _ := source.nested("spec", "ref", "tag").(string); tag != "" {
			return tag, nil
		}
		return "", microerror.Maskf(appNotSupportedError, "%s %s has neither spec.ref.tag nor spec.ref.semver, so devctl cannot tell which bundle version Flux deploys", ociRepositoryKind, source.name())
	}
	constraint, err := semver.NewConstraint(rng)
	if err != nil {
		return "", microerror.Maskf(appNotSupportedError, "spec.ref.semver %q of %s %s is not a semver range: %v", rng, ociRepositoryKind, source.name(), err)
	}
	// An empty semverFilter matches every tag, as in Flux.
	filterExpr, _ := source.nested("spec", "ref", "semverFilter").(string)
	filter, err := regexp.Compile(filterExpr)
	if err != nil {
		return "", microerror.Maskf(appNotSupportedError, "spec.ref.semverFilter %q of %s %s is not a regular expression: %v", filterExpr, ociRepositoryKind, source.name(), err)
	}
	tags, err := list(ref)
	if err != nil {
		return "", microerror.Maskf(invalidConfigError, "listing the versions of %s: %v", ref, err)
	}
	var best *semver.Version
	bestTag := ""
	for _, t := range tags {
		if v, err := semver.NewVersion(t); err == nil && filter.MatchString(ociTag(t)) && constraint.Check(v) && (best == nil || v.GreaterThan(best)) {
			best, bestTag = v, t
		}
	}
	if best == nil {
		rule := fmt.Sprintf("the semver range %q", rng)
		if filterExpr != "" {
			rule += fmt.Sprintf(" and the semverFilter %q", filterExpr)
		}
		return "", microerror.Maskf(invalidConfigError, "no version of %s satisfies %s of %s %s", ref, rule, ociRepositoryKind, source.name())
	}

	return bestTag, nil
}

// checkBundleMember checks c for a member of memberChart: in c rendered with its
// default values and the member enabled, or in the text of its templates when it
// does not render.
func checkBundleMember(c *chart.Chart, bundle, tag, memberChart string) error {
	at := fmt.Sprintf("%s %s", bundle, tag)
	apps, _ := c.Values["apps"].(map[string]any)
	var charts []string
	// memberOn enables each apps.<key> of the member chart in the render, as a
	// cluster that runs the member does. It is empty when the chart is no member.
	memberOn := map[string]any{}
	for key, a := range apps {
		m, _ := a.(map[string]any) // nil for a null or non-map apps.<key> entry
		name, _ := m["chartName"].(string)
		if name == "" {
			continue
		}
		charts = append(charts, name)
		if name == memberChart {
			memberOn[key] = map[string]any{"enabled": true}
		}
	}
	objects, renderErr, err := renderBundle(c, bundle, at, map[string]any{"apps": memberOn})
	if err != nil {
		return microerror.Mask(err)
	}

	var appCRs, labelled bool
	var fallbackNote string
	if renderErr == nil {
		for _, o := range objects {
			api, _ := o["apiVersion"].(string)
			labels, _ := o.metadata()["labels"].(map[string]any)
			if o.kind() == "App" && strings.HasPrefix(api, appCRGroup) {
				appCRs = true
			}
			if o.kind() == ociRepositoryKind && labels[memberChartLabel] == memberChart {
				labelled = true
			}
		}
	} else {
		// shortcut: a bundle that needs a cluster to render (its cluster name, say)
		// is checked by the text of its templates. A template can name the label
		// and still leave it off the member source. Only a render against the live
		// cluster (its values and a real lookup) closes that.
		sources := templateSources(c)
		appCRs = appCRKindLine.MatchString(sources) && strings.Contains(sources, appCRGroup)
		labelled = strings.Contains(sources, memberChartLabel)
		fallbackNote = fmt.Sprintf(" (devctl read the template files of the chart, as it does not render offline: %v)", renderErr)
	}

	if appCRs {
		return microerror.Maskf(appNotSupportedError,
			"bundle %s has App CRs, and only a Flux-style bundle (OCIRepository and HelmRelease per member) can be reserved. Use a bundle version that is Flux-style%s", at, fallbackNote)
	}

	if len(memberOn) == 0 {
		sort.Strings(charts)
		return microerror.Maskf(appNotFoundError,
			"chart %q is not a member of bundle %s: no apps.<key>.chartName in its values.yaml is %q (it lists %s). Check --app and --bundle",
			memberChart, at, memberChart, strings.Join(charts, ", "))
	}

	if !labelled {
		return microerror.Maskf(appNotSupportedError,
			"no member %s of bundle %s carries the label %s: %s, so the reservation could not select it and the stable build would keep running. The bundle must add the label to each member %s%s",
			ociRepositoryKind, at, memberChartLabel, memberChart, ociRepositoryKind, fallbackNote)
	}

	return nil
}

// appCRGroup starts the apiVersion of an App CR.
const appCRGroup = "application.giantswarm.io/"

// appCRKindLine finds the kind line of an App CR in template text.
var appCRKindLine = regexp.MustCompile(`(?m)^\s*(-\s*)?kind:\s*["']?App["']?\s*(#.*)?$`)

// renderBundle renders c with its default values merged with values and decodes
// the objects of its YAML files. renderErr is why c does not render, and err is a
// rendered file that is not valid YAML.
func renderBundle(c *chart.Chart, bundle, at string, values map[string]any) (objects []object, renderErr, err error) {
	vals, renderErr := util.ToRenderValues(c, values, common.ReleaseOptions{Name: bundle, Namespace: Namespace, IsInstall: true}, nil)
	if renderErr != nil {
		return nil, renderErr, nil
	}
	files, renderErr := engine.Render(c, vals)
	if renderErr != nil {
		return nil, renderErr, nil
	}
	names := make([]string, 0, len(files))
	for n := range files {
		names = append(names, n)
	}
	sort.Strings(names)
	for _, n := range names {
		if !strings.HasSuffix(n, ".yaml") && !strings.HasSuffix(n, ".yml") {
			continue
		}
		decoded, decodeErr := decodeObjects([]byte(files[n]))
		if decodeErr != nil {
			return nil, nil, microerror.Maskf(invalidConfigError, "bundle %s: %s: %v", at, n, decodeErr)
		}
		objects = append(objects, decoded...)
	}

	return objects, nil, nil
}

// templateSources joins the template files of c and of its subcharts.
func templateSources(c *chart.Chart) string {
	var b strings.Builder
	for _, t := range c.Templates {
		b.Write(t.Data)
		b.WriteByte('\n')
	}
	for _, d := range c.Dependencies() {
		b.WriteString(templateSources(d))
	}

	return b.String()
}
