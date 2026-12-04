package file

import (
	"bytes"
	"errors"
	"io"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"

	"github.com/giantswarm/microerror"
	"helm.sh/helm/v4/pkg/chart/loader/archive"
	chart "helm.sh/helm/v4/pkg/chart/v2"
	chartutil "helm.sh/helm/v4/pkg/chart/v2/util"
	"helm.sh/helm/v4/pkg/cli"
	"helm.sh/helm/v4/pkg/downloader"
	"helm.sh/helm/v4/pkg/getter"
	"helm.sh/helm/v4/pkg/registry"
	repo "helm.sh/helm/v4/pkg/repo/v1"
	"sigs.k8s.io/yaml"

	"github.com/giantswarm/devctl/v8/pkg/gen/input/precommit/internal/params"
)

// librarySchemaPath is where a library chart ships the values schema of the chart that
// depends on it, relative to the library's chart directory.
const librarySchemaPath = "schemas/values.schema.json"

const fileRepositoryPrefix = "file://"

// FindSchemaDependency returns the dependency of helm/<chartName> under dir that ships
// librarySchemaPath, or nil when none does.
//
// A dependency is read from helm/<chartName>/charts/<name>/ when that directory exists,
// from its own directory when its repository is file://, and otherwise fetched from its
// oci://, https:// or http:// repository at the version Chart.lock pins (the Chart.yaml
// version when the chart has no Chart.lock). A dependency with no repository is one Helm
// itself only reads from charts/<name>/.
//
// A chart's schema has one root reference, so two dependencies that ship a schema are
// an error. So is a dependency that cannot be fetched: the chart's schema would
// otherwise be generated open.
func FindSchemaDependency(dir, chartName string) (*params.SchemaDependency, error) {
	chartDir := filepath.Join(dir, "helm", chartName)

	var metadata chart.Metadata
	if err := readYAML(filepath.Join(chartDir, "Chart.yaml"), &metadata); err != nil {
		return nil, microerror.Mask(err)
	}
	if len(metadata.Dependencies) == 0 {
		return nil, nil
	}

	locked := map[string]string{}
	var lock chart.Lock
	err := readYAML(filepath.Join(chartDir, "Chart.lock"), &lock)
	switch {
	case errors.Is(err, fs.ErrNotExist):
	case err != nil:
		return nil, microerror.Mask(err)
	default:
		for _, dep := range lock.Dependencies {
			locked[dep.Name] = dep.Version
		}
	}

	var found []params.SchemaDependency
	for _, dep := range metadata.Dependencies {
		version := dep.Version
		if v, ok := locked[dep.Name]; ok {
			version = v
		}
		sd, ok, err := inspectDependency(dir, chartName, dep, version)
		if err != nil {
			return nil, microerror.Mask(err)
		}
		if ok {
			found = append(found, sd)
		}
	}

	switch len(found) {
	case 0:
		return nil, nil
	case 1:
	default:
		names := make([]string, len(found))
		for i, sd := range found {
			names[i] = sd.Name
		}
		return nil, microerror.Maskf(executionFailedError,
			"chart %q has %d dependencies that ship %s (%s); its values schema can reference only one at its root",
			chartName, len(found), librarySchemaPath, strings.Join(names, ", "))
	}

	sd := found[0]
	if !sd.Fetched() {
		return &sd, nil
	}

	// The helm-schema hook fetches the dependency with `helm dependency build` on a copy
	// of Chart.yaml and Chart.lock, which resolves no path relative to the chart.
	for _, dep := range metadata.Dependencies {
		switch {
		case dep.Repository == "" || strings.HasPrefix(dep.Repository, fileRepositoryPrefix):
			return nil, microerror.Maskf(executionFailedError,
				"chart %q fetches dependency %q for its values schema, which needs every dependency in a repository, but dependency %q has repository %q",
				chartName, sd.Name, dep.Name, dep.Repository)
		case isHTTPRepository(dep.Repository) && !slices.Contains(sd.HTTPRepositories, dep.Repository):
			sd.HTTPRepositories = append(sd.HTTPRepositories, dep.Repository)
		}
	}

	return &sd, nil
}

// inspectDependency reports whether dep, a dependency of helm/<chartName> at version,
// ships librarySchemaPath.
func inspectDependency(dir, chartName string, dep *chart.Dependency, version string) (params.SchemaDependency, bool, error) {
	chartRel := path.Join("helm", chartName)
	vendored := path.Join(chartRel, "charts", dep.Name)

	if fi, err := os.Stat(filepath.Join(dir, filepath.FromSlash(vendored))); err == nil && fi.IsDir() {
		sd := params.SchemaDependency{
			Name: dep.Name,
			Ref:  path.Join("charts", dep.Name, librarySchemaPath),
			Dir:  vendored,
		}
		ok, err := hasSchema(dir, sd.Dir)
		return sd, ok, microerror.Mask(err)
	}

	switch {
	case dep.Repository == "":
		return params.SchemaDependency{}, false, nil

	case strings.HasPrefix(dep.Repository, fileRepositoryPrefix):
		target := filepath.ToSlash(strings.TrimPrefix(dep.Repository, fileRepositoryPrefix))
		if path.IsAbs(target) {
			return params.SchemaDependency{}, false, microerror.Maskf(executionFailedError,
				"dependency %q of chart %q has repository %q: devctl reads a file:// dependency only at a path relative to the chart",
				dep.Name, chartName, dep.Repository)
		}
		sd := params.SchemaDependency{
			Name: dep.Name,
			Ref:  path.Join(target, librarySchemaPath),
			Dir:  path.Join(chartRel, target),
		}
		ok, err := hasSchema(dir, sd.Dir)
		if err != nil || !ok {
			return params.SchemaDependency{}, false, microerror.Mask(err)
		}
		if sd.Dir == ".." || strings.HasPrefix(sd.Dir, "../") {
			return params.SchemaDependency{}, false, microerror.Maskf(executionFailedError,
				"dependency %q of chart %q ships %s outside the repository (%s)",
				dep.Name, chartName, librarySchemaPath, dep.Repository)
		}
		return sd, true, nil

	case registry.IsOCI(dep.Repository) || isHTTPRepository(dep.Repository):
		pkg, err := fetchChart(dep.Repository, dep.Name, version)
		if err != nil {
			return params.SchemaDependency{}, false, microerror.Maskf(executionFailedError,
				"fetch dependency %q %s of chart %q from %s: %s",
				dep.Name, version, chartName, dep.Repository, err)
		}
		ok, err := archiveHasSchema(pkg, dep.Name)
		if err != nil || !ok {
			return params.SchemaDependency{}, false, microerror.Mask(err)
		}
		return params.SchemaDependency{
			Name:    dep.Name,
			Ref:     path.Join("charts", dep.Name, librarySchemaPath),
			Dir:     vendored,
			Archive: pkg,
		}, true, nil

	default:
		return params.SchemaDependency{}, false, microerror.Maskf(executionFailedError,
			"dependency %q of chart %q has repository %q, which devctl cannot fetch: use its oci://, https:// or file:// URL",
			dep.Name, chartName, dep.Repository)
	}
}

func isHTTPRepository(repository string) bool {
	return strings.HasPrefix(repository, "https://") || strings.HasPrefix(repository, "http://")
}

func hasSchema(dir, chartDir string) (bool, error) {
	fi, err := os.Stat(filepath.Join(dir, filepath.FromSlash(chartDir), filepath.FromSlash(librarySchemaPath)))
	switch {
	case errors.Is(err, fs.ErrNotExist):
		return false, nil
	case err != nil:
		return false, microerror.Mask(err)
	default:
		return !fi.IsDir(), nil
	}
}

// archiveHasSchema reports whether the chart package pkg ships librarySchemaPath. The
// package has to be the chart name, which is the directory it unpacks to.
func archiveHasSchema(pkg []byte, name string) (bool, error) {
	files, err := archive.LoadArchiveFiles(bytes.NewReader(pkg))
	if err != nil {
		return false, microerror.Mask(err)
	}

	var metadata chart.Metadata
	ships := false
	for _, f := range files {
		switch f.Name {
		case "Chart.yaml":
			if err := yaml.Unmarshal(f.Data, &metadata); err != nil {
				return false, microerror.Mask(err)
			}
		case librarySchemaPath:
			ships = true
		}
	}
	if metadata.Name != name {
		return false, microerror.Maskf(executionFailedError,
			"the package of dependency %q is chart %q", name, metadata.Name)
	}
	return ships, nil
}

// fetchChart downloads chart name at version from repository the way `helm pull` does,
// with Helm's own settings (HELM_* environment, registry credentials, caches).
func fetchChart(repository, name, version string) ([]byte, error) {
	settings := cli.New()
	getters := getter.All(settings)

	dest, err := os.MkdirTemp("", "devctl-chart-dependency-")
	if err != nil {
		return nil, microerror.Mask(err)
	}
	defer func() { _ = os.RemoveAll(dest) }()

	dl := downloader.ChartDownloader{
		Out:              io.Discard,
		Verify:           downloader.VerifyNever,
		Getters:          getters,
		RepositoryConfig: settings.RepositoryConfig,
		RepositoryCache:  settings.RepositoryCache,
		ContentCache:     settings.ContentCache,
	}

	ref := strings.TrimSuffix(repository, "/") + "/" + name
	if registry.IsOCI(repository) {
		client, err := registry.NewClient(
			registry.ClientOptCredentialsFile(settings.RegistryConfig),
			registry.ClientOptWriter(io.Discard),
		)
		if err != nil {
			return nil, microerror.Mask(err)
		}
		dl.RegistryClient = client
		dl.Options = append(dl.Options, getter.WithRegistryClient(client))
	} else {
		ref, err = repo.FindChartInRepoURL(repository, name, getters, repo.WithChartVersion(version))
		if err != nil {
			return nil, microerror.Mask(err)
		}
	}

	saved, _, err := dl.DownloadTo(ref, version, dest)
	if err != nil {
		return nil, microerror.Mask(err)
	}
	pkg, err := os.ReadFile(saved) // #nosec G304 -- written by DownloadTo into the temporary directory made above
	if err != nil {
		return nil, microerror.Mask(err)
	}
	return pkg, nil
}

// unpackSchemaDependency unpacks the package of a fetched dependency to its chart
// directory under repoDir and returns the function that removes it again, with the
// charts/ directory when unpacking created it.
func unpackSchemaDependency(repoDir string, dep params.SchemaDependency) (func(), error) {
	target := filepath.Join(repoDir, filepath.FromSlash(dep.Dir))
	if _, err := os.Lstat(target); err == nil {
		return nil, microerror.Maskf(executionFailedError,
			"%s exists; remove it: the values schema is generated from the %s version Chart.lock pins", target, dep.Name)
	} else if !errors.Is(err, fs.ErrNotExist) {
		return nil, microerror.Mask(err)
	}

	chartsDir := filepath.Dir(target)
	_, err := os.Stat(chartsDir)
	createdChartsDir := errors.Is(err, fs.ErrNotExist)

	cleanup := func() {
		_ = os.RemoveAll(target)
		if createdChartsDir {
			_ = os.Remove(chartsDir)
		}
	}
	if err := chartutil.Expand(chartsDir, bytes.NewReader(dep.Archive)); err != nil {
		cleanup()
		return nil, microerror.Mask(err)
	}
	return cleanup, nil
}

func readYAML(p string, v interface{}) error {
	data, err := os.ReadFile(p) // #nosec G304 -- Chart.yaml or Chart.lock of a chart found under helm/
	if err != nil {
		return err
	}
	if err := yaml.Unmarshal(data, v); err != nil {
		return microerror.Maskf(executionFailedError, "parse %s: %s", p, err)
	}
	return nil
}
