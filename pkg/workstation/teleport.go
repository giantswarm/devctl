package workstation

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
)

// checkTeleport compares tsh's major and minor version with the client
// version the cluster names in its public ping endpoint, its server_version
// when it names none. The request carries nothing about the machine.
func (c *Checker) checkTeleport(ctx context.Context) Result {
	path := c.lookPath("tsh")
	if path == "" {
		return skipped(KindTeleport, KindTeleport, "Teleport (tsh)", "tsh is not on PATH")
	}
	r := newResult(KindTeleport, KindTeleport, "Teleport (tsh)")
	r.Path = path

	client, err := c.tshVersion(ctx, path)
	if err != nil {
		r.Found = sprintf("%s: cannot tell its version: %v", path, err)
		r.problem(StatusWarn, "The version of tsh is unknown, so whether it matches the cluster's is unknown.")
		return r
	}
	cluster, err := c.teleportCluster(ctx)
	if err != nil {
		r.Found = sprintf("%s: tsh %s; cannot read the cluster's version: %v", path, client, err)
		r.problem(StatusWarn, "The cluster's version could not be read (%v), so whether tsh %s matches it is unknown.", err, client)
		return r
	}
	r.Found = sprintf("%s: tsh %s, cluster %s", path, client, cluster.server)
	if cluster.toolsVersion != cluster.server {
		r.Found += sprintf(", client version %s", cluster.toolsVersion)
	}
	// The fix installs toolsVersion, so that is what tsh must match.
	want := cluster.toolsVersion
	cv, _ := parseVersion(client)
	wv, _ := parseVersion(want)
	switch cmp := version(cv[:min(2, len(cv))]).compare(wv[:min(2, len(wv))]); {
	case cmp < 0:
		r.problem(StatusFail, "tsh %s is older than the cluster's %s. Its major and minor version must match the cluster's.", client, want)
		c.teleportFix(&r, cluster)
	case cmp > 0:
		r.problem(StatusWarn, "tsh %s is newer than the cluster's %s. Its major and minor version must match the cluster's.", client, want)
		c.teleportFix(&r, cluster)
	}
	return r
}

// teleportFix is tsh update when the cluster updates client tools, and
// otherwise the install of the client version the cluster names.
func (c *Checker) teleportFix(r *Result, cluster teleportCluster) {
	m := c.Manifest.Teleport
	if cluster.toolsAutoUpdate {
		r.install(m.Update, c.OS, "")
		return
	}
	r.note("The cluster doesn't update client tools, so tsh update changes nothing: install tsh %s, the version the cluster names.", cluster.toolsVersion)
	if cmd := m.Install[c.OS]; cmd != "" {
		r.run(strings.ReplaceAll(cmd, "{version}", cluster.toolsVersion))
		return
	}
	r.instruct(strings.ReplaceAll(m.Instructions.fix(c.OS, ""), "{version}", cluster.toolsVersion))
}

// teleportCluster is what the cluster's ping says about versions.
type teleportCluster struct {
	server string
	// toolsVersion is the client version the cluster wants; the server's
	// when it names none.
	toolsVersion    string
	toolsAutoUpdate bool
}

// tshVersion is the client version tsh reports, without contacting the
// cluster.
func (c *Checker) tshVersion(ctx context.Context, path string) (string, error) {
	stdout, _, err := c.Run(ctx, path, "version", "--client", "--format=json")
	if err == nil {
		var v struct {
			Version string `json:"version"`
		}
		if json.Unmarshal([]byte(stdout), &v) == nil {
			if pv, ok := parseVersion(v.Version); ok {
				return pv.String(), nil
			}
		}
	}
	// Releases without --client print "Teleport v18.6.1 git:...".
	stdout, _, err = c.Run(ctx, path, "version")
	if err != nil {
		return "", err
	}
	if pv, ok := parseVersion(stdout); ok && len(pv) >= 2 {
		return pv.String(), nil
	}
	return "", fmt.Errorf("no version in %q", strings.TrimSpace(firstLine(stdout)))
}

func (c *Checker) teleportCluster(ctx context.Context) (teleportCluster, error) {
	url := c.Manifest.Teleport.PingURL
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return teleportCluster{}, err
	}
	resp, err := c.HTTP.Do(req)
	if err != nil {
		return teleportCluster{}, err
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		return teleportCluster{}, fmt.Errorf("%s answered %s", url, resp.Status)
	}
	var ping struct {
		ServerVersion string `json:"server_version"`
		AutoUpdate    struct {
			ToolsVersion    string `json:"tools_version"`
			ToolsAutoUpdate bool   `json:"tools_auto_update"`
		} `json:"auto_update"`
	}
	if err := json.NewDecoder(io.LimitReader(resp.Body, 1<<20)).Decode(&ping); err != nil {
		return teleportCluster{}, fmt.Errorf("reading %s: %w", url, err)
	}
	server, ok := parseVersion(ping.ServerVersion)
	if !ok || len(server) < 2 {
		return teleportCluster{}, errors.New("the ping has no server_version")
	}
	cluster := teleportCluster{server: server.String(), toolsVersion: server.String(), toolsAutoUpdate: ping.AutoUpdate.ToolsAutoUpdate}
	if tools, ok := parseVersion(ping.AutoUpdate.ToolsVersion); ok && len(tools) == 3 {
		cluster.toolsVersion = tools.String()
	}
	return cluster, nil
}
