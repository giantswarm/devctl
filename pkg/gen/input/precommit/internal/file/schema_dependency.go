package file

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net"
	"net/http"
	"net/url"
	"os"
	"path"
	"path/filepath"
	"strings"
	"time"

	"github.com/Masterminds/semver/v3"
	"github.com/giantswarm/microerror"
	ocispec "github.com/opencontainers/image-spec/specs-go/v1"
	chart "helm.sh/helm/v4/pkg/chart/v2"
	"oras.land/oras-go/v2"
	"oras.land/oras-go/v2/content"
	"oras.land/oras-go/v2/registry/remote"
	"oras.land/oras-go/v2/registry/remote/auth"
	"oras.land/oras-go/v2/registry/remote/credentials"
	"sigs.k8s.io/yaml"

	"github.com/giantswarm/devctl/v8/pkg/gen/input/precommit/internal/params"
)

const (
	fileRepositoryPrefix = "file://"
	ociRepositoryPrefix  = "oci://"

	// helmChartContentMediaType is the layer of a chart pushed to an OCI registry: the
	// chart package.
	helmChartContentMediaType = "application/vnd.cncf.helm.chart.content.v1.tar+gzip"

	fetchTimeout = 2 * time.Minute
)

// ReadSchemaRootRef returns schemaRoot.ref of helm/<chartName>/.schema.yaml under dir, or
// "" when the file does not exist or sets none.
func ReadSchemaRootRef(dir, chartName string) (string, error) {
	var config struct {
		SchemaRoot struct {
			Ref string `json:"ref"`
		} `json:"schemaRoot"`
	}
	err := readYAML(filepath.Join(dir, "helm", chartName, ".schema.yaml"), &config)
	if errors.Is(err, fs.ErrNotExist) {
		return "", nil
	} else if err != nil {
		return "", microerror.Mask(err)
	}
	return config.SchemaRoot.Ref, nil
}

// ResolveSchemaDependency returns the dependency of helm/<chartName> under dir that ref,
// the chart's schemaRoot.ref, names: ref is charts/<dependency>/<path>, where
// <dependency> is the alias or the name of a dependency in Chart.yaml.
//
// When helm/<chartName>/charts/<dependency>/ exists it is used as it is. Otherwise a
// file:// dependency is read from its directory, and an oci:// or http(s):// one is
// fetched at the version Chart.lock pins, or the Chart.yaml version when the chart has no
// Chart.lock. No other dependency is read.
func ResolveSchemaDependency(dir, chartName, ref string) (*params.SchemaDependency, error) {
	parts := strings.SplitN(path.Clean(ref), "/", 3)
	if len(parts) != 3 || parts[0] != "charts" || !filepath.IsLocal(filepath.FromSlash(path.Clean(ref))) {
		return nil, microerror.Maskf(executionFailedError,
			"schemaRoot.ref %q in helm/%s/.schema.yaml must be charts/<dependency>/<path>: the values schema of a dependency in Chart.yaml",
			ref, chartName)
	}
	depDir, schemaPath := parts[1], parts[2]

	chartRel := path.Join("helm", chartName)
	chartDir := filepath.Join(dir, "helm", chartName)

	var metadata chart.Metadata
	if err := readYAML(filepath.Join(chartDir, "Chart.yaml"), &metadata); err != nil {
		return nil, microerror.Mask(err)
	}
	var dep *chart.Dependency
	for _, d := range metadata.Dependencies {
		if d.Alias == depDir || (d.Alias == "" && d.Name == depDir) {
			dep = d
			break
		}
	}
	if dep == nil {
		return nil, microerror.Maskf(executionFailedError,
			"schemaRoot.ref %q in helm/%s/.schema.yaml names dependency %q, which helm/%s/Chart.yaml does not declare",
			ref, chartName, depDir, chartName)
	}

	sd := &params.SchemaDependency{
		Ref:  ref,
		Name: dep.Name,
		Dir:  path.Join(chartRel, "charts", depDir),
	}
	if fi, err := os.Stat(filepath.Join(dir, filepath.FromSlash(sd.Dir))); err == nil && fi.IsDir() {
		return sd, nil
	}

	version := dep.Version
	var lock chart.Lock
	err := readYAML(filepath.Join(chartDir, "Chart.lock"), &lock)
	switch {
	case errors.Is(err, fs.ErrNotExist):
	case err != nil:
		return nil, microerror.Mask(err)
	default:
		for _, d := range lock.Dependencies {
			if d.Name == dep.Name {
				version = d.Version
				break
			}
		}
	}

	switch {
	case strings.HasPrefix(dep.Repository, fileRepositoryPrefix):
		target := filepath.ToSlash(strings.TrimPrefix(dep.Repository, fileRepositoryPrefix))
		sd.SourceDir = path.Join(chartRel, target)
		if path.IsAbs(target) || !filepath.IsLocal(filepath.FromSlash(sd.SourceDir)) {
			return nil, microerror.Maskf(executionFailedError,
				"dependency %q of chart %q has repository %q: devctl reads a file:// dependency only inside the repository",
				dep.Name, chartName, dep.Repository)
		}
		if _, err := os.Stat(filepath.Join(dir, filepath.FromSlash(sd.SourceDir), filepath.FromSlash(schemaPath))); err != nil {
			return nil, microerror.Maskf(executionFailedError,
				"dependency %q of chart %q has no %s in %s", dep.Name, chartName, schemaPath, sd.SourceDir)
		}
		return sd, nil

	case strings.HasPrefix(dep.Repository, ociRepositoryPrefix), isHTTPRepository(dep.Repository):
		ctx, cancel := context.WithTimeout(context.Background(), fetchTimeout)
		defer cancel()

		var rc remoteChart = &httpChart{repository: dep.Repository, name: dep.Name, client: &http.Client{Timeout: fetchTimeout}}
		if strings.HasPrefix(dep.Repository, ociRepositoryPrefix) {
			oc, err := newOCIChart(dep.Repository, dep.Name)
			if err != nil {
				return nil, dependencyError(dep, version, chartName, err)
			}
			rc = oc
		}

		resolved, err := resolveVersion(ctx, rc, version)
		if err != nil {
			return nil, dependencyError(dep, version, chartName, err)
		}
		pkg, err := rc.pkg(ctx, resolved)
		if err != nil {
			return nil, dependencyError(dep, resolved, chartName, err)
		}
		files, err := readChartPackage(pkg, dep.Name)
		if err != nil {
			return nil, dependencyError(dep, resolved, chartName, err)
		}
		if _, ok := files[path.Clean(schemaPath)]; !ok {
			return nil, microerror.Maskf(executionFailedError,
				"dependency %q %s of chart %q ships no %s", dep.Name, resolved, chartName, schemaPath)
		}
		sd.Archive = pkg
		return sd, nil

	default:
		return nil, microerror.Maskf(executionFailedError,
			"dependency %q of chart %q has repository %q, which devctl cannot fetch: use its oci://, https:// or file:// URL",
			dep.Name, chartName, dep.Repository)
	}
}

func dependencyError(dep *chart.Dependency, version, chartName string, err error) error {
	return microerror.Maskf(executionFailedError,
		"fetch dependency %q %s of chart %q from %s: %s",
		dep.Name, version, chartName, dep.Repository, err)
}

// remoteChart is a chart in a repository.
type remoteChart interface {
	versions(ctx context.Context) ([]string, error)
	pkg(ctx context.Context, version string) ([]byte, error)
}

// resolveVersion returns version when it is a version, and otherwise the highest version
// of the chart that satisfies it as a constraint.
func resolveVersion(ctx context.Context, rc remoteChart, version string) (string, error) {
	if _, err := semver.StrictNewVersion(version); err == nil {
		return version, nil
	}
	constraint, err := semver.NewConstraint(version)
	if err != nil {
		return "", microerror.Mask(err)
	}
	candidates, err := rc.versions(ctx)
	if err != nil {
		return "", microerror.Mask(err)
	}
	var best *semver.Version
	for _, c := range candidates {
		v, err := semver.NewVersion(c)
		if err != nil || !constraint.Check(v) {
			continue
		}
		if best == nil || v.GreaterThan(best) {
			best = v
		}
	}
	if best == nil {
		return "", fmt.Errorf("no version satisfies %q", version)
	}
	return best.Original(), nil
}

// ociChart is a chart in an OCI registry, as `helm push` stores it: the package is the
// manifest's layer.
type ociChart struct {
	repository *remote.Repository
}

func newOCIChart(repository, name string) (*ociChart, error) {
	ref := strings.TrimSuffix(strings.TrimPrefix(repository, ociRepositoryPrefix), "/") + "/" + name
	repo, err := remote.NewRepository(ref)
	if err != nil {
		return nil, microerror.Mask(err)
	}
	repo.PlainHTTP = isLoopback(repo.Reference.Registry)

	client := &auth.Client{Client: http.DefaultClient, Cache: auth.NewCache()}
	if store, err := credentials.NewStoreFromDocker(credentials.StoreOptions{}); err == nil {
		client.Credential = credentials.Credential(store)
	}
	repo.Client = client

	return &ociChart{repository: repo}, nil
}

func (c *ociChart) versions(ctx context.Context) ([]string, error) {
	var versions []string
	err := c.repository.Tags(ctx, "", func(tags []string) error {
		for _, tag := range tags {
			// OCI tags cannot carry a "+", which Helm pushes as "_".
			versions = append(versions, strings.ReplaceAll(tag, "_", "+"))
		}
		return nil
	})
	return versions, microerror.Mask(err)
}

func (c *ociChart) pkg(ctx context.Context, version string) ([]byte, error) {
	_, data, err := oras.FetchBytes(ctx, c.repository, strings.ReplaceAll(version, "+", "_"), oras.DefaultFetchBytesOptions)
	if err != nil {
		return nil, microerror.Mask(err)
	}
	var manifest ocispec.Manifest
	if err := json.Unmarshal(data, &manifest); err != nil {
		return nil, microerror.Mask(err)
	}
	for _, layer := range manifest.Layers {
		if layer.MediaType == helmChartContentMediaType {
			data, err := content.FetchAll(ctx, c.repository, layer)
			return data, microerror.Mask(err)
		}
	}
	return nil, fmt.Errorf("the manifest has no %s layer", helmChartContentMediaType)
}

// httpChart is a chart in an HTTP chart repository, found through its index.yaml.
type httpChart struct {
	repository string
	name       string
	client     *http.Client
	entries    []httpIndexEntry
}

type httpIndexEntry struct {
	Version string   `json:"version"`
	URLs    []string `json:"urls"`
}

func (c *httpChart) get(ctx context.Context, u string) ([]byte, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u, nil)
	if err != nil {
		return nil, microerror.Mask(err)
	}
	resp, err := c.client.Do(req)
	if err != nil {
		return nil, microerror.Mask(err)
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("GET %s: %s", u, resp.Status)
	}
	data, err := io.ReadAll(resp.Body)
	return data, microerror.Mask(err)
}

func (c *httpChart) index(ctx context.Context) ([]httpIndexEntry, error) {
	if c.entries != nil {
		return c.entries, nil
	}
	data, err := c.get(ctx, strings.TrimSuffix(c.repository, "/")+"/index.yaml")
	if err != nil {
		return nil, microerror.Mask(err)
	}
	var index struct {
		Entries map[string][]httpIndexEntry `json:"entries"`
	}
	if err := yaml.Unmarshal(data, &index); err != nil {
		return nil, microerror.Mask(err)
	}
	c.entries = index.Entries[c.name]
	if c.entries == nil {
		return nil, fmt.Errorf("the repository index has no chart %q", c.name)
	}
	return c.entries, nil
}

func (c *httpChart) versions(ctx context.Context) ([]string, error) {
	entries, err := c.index(ctx)
	if err != nil {
		return nil, microerror.Mask(err)
	}
	versions := make([]string, len(entries))
	for i, e := range entries {
		versions[i] = e.Version
	}
	return versions, nil
}

func (c *httpChart) pkg(ctx context.Context, version string) ([]byte, error) {
	entries, err := c.index(ctx)
	if err != nil {
		return nil, microerror.Mask(err)
	}
	for _, e := range entries {
		if e.Version != version {
			continue
		}
		if len(e.URLs) == 0 {
			return nil, fmt.Errorf("version %s of chart %q has no URL in the repository index", version, c.name)
		}
		base, err := url.Parse(strings.TrimSuffix(c.repository, "/") + "/")
		if err != nil {
			return nil, microerror.Mask(err)
		}
		u, err := base.Parse(e.URLs[0])
		if err != nil {
			return nil, microerror.Mask(err)
		}
		data, err := c.get(ctx, u.String())
		return data, microerror.Mask(err)
	}
	return nil, fmt.Errorf("the repository index has no version %s of chart %q", version, c.name)
}

func isHTTPRepository(repository string) bool {
	return strings.HasPrefix(repository, "https://") || strings.HasPrefix(repository, "http://")
}

// isLoopback reports whether a registry host is on the loopback interface, which is
// reached over plain HTTP.
func isLoopback(host string) bool {
	if h, _, err := net.SplitHostPort(host); err == nil {
		host = h
	}
	if host == "localhost" {
		return true
	}
	ip := net.ParseIP(host)
	return ip != nil && ip.IsLoopback()
}

// readChartPackage returns the regular files of chart package pkg by their path inside
// the chart. The package has to be chart name: its files are under name/.
func readChartPackage(pkg []byte, name string) (map[string][]byte, error) {
	gz, err := gzip.NewReader(bytes.NewReader(pkg))
	if err != nil {
		return nil, microerror.Mask(err)
	}
	defer func() { _ = gz.Close() }()

	files := map[string][]byte{}
	tr := tar.NewReader(gz)
	for {
		hdr, err := tr.Next()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return nil, microerror.Mask(err)
		}
		if hdr.Typeflag != tar.TypeReg {
			continue
		}
		rel, ok := strings.CutPrefix(hdr.Name, name+"/")
		if !ok || !filepath.IsLocal(filepath.FromSlash(rel)) {
			return nil, fmt.Errorf("the package has %s outside %s/", hdr.Name, name)
		}
		data, err := io.ReadAll(tr)
		if err != nil {
			return nil, microerror.Mask(err)
		}
		files[path.Clean(rel)] = data
	}
	return files, nil
}

// unpackSchemaDependency puts a fetched or file:// dependency at its directory under
// repoDir and returns the function that removes it again, with the charts/ directory
// when it created it. A dependency that is neither, or whose directory exists, is left
// as it is.
func unpackSchemaDependency(repoDir string, dep params.SchemaDependency) (func(), error) {
	noop := func() {}
	if dep.Archive == nil && dep.SourceDir == "" {
		return noop, nil
	}
	target := filepath.Join(repoDir, filepath.FromSlash(dep.Dir))
	if _, err := os.Lstat(target); err == nil {
		return noop, nil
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

	if dep.SourceDir != "" {
		if err := os.MkdirAll(chartsDir, 0o750); err != nil {
			return nil, microerror.Mask(err)
		}
		if err := os.CopyFS(target, os.DirFS(filepath.Join(repoDir, filepath.FromSlash(dep.SourceDir)))); err != nil {
			cleanup()
			return nil, microerror.Mask(err)
		}
		return cleanup, nil
	}

	files, err := readChartPackage(dep.Archive, dep.Name)
	if err != nil {
		return nil, microerror.Mask(err)
	}
	for rel, data := range files {
		p := filepath.Join(target, filepath.FromSlash(rel))
		if err := os.MkdirAll(filepath.Dir(p), 0o750); err != nil {
			cleanup()
			return nil, microerror.Mask(err)
		}
		if err := os.WriteFile(p, data, 0o600); err != nil {
			cleanup()
			return nil, microerror.Mask(err)
		}
	}
	return cleanup, nil
}

func readYAML(p string, v interface{}) error {
	data, err := os.ReadFile(p) // #nosec G304 -- a chart's Chart.yaml, Chart.lock or .schema.yaml below helm/
	if err != nil {
		return err
	}
	if err := yaml.Unmarshal(data, v); err != nil {
		return microerror.Maskf(executionFailedError, "parse %s: %s", p, err)
	}
	return nil
}
