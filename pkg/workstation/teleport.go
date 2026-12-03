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

// checkTeleport compares tsh's major and minor version with the cluster's
// server_version from its public ping endpoint: the only request the checks
// make, and it carries nothing about the machine.
func (c *Checker) checkTeleport(ctx context.Context) Result {
	m := c.Manifest.Teleport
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
		r.install(m.Fix, c.OS, "")
		return r
	}
	server, err := c.teleportServerVersion(ctx, m.PingURL)
	if err != nil {
		r.Found = sprintf("%s: tsh %s; cannot read the cluster's version: %v", path, client, err)
		r.problem(StatusWarn, "The cluster's version could not be read (%v), so whether tsh %s matches it is unknown.", err, client)
		return r
	}
	r.Found = sprintf("%s: tsh %s, cluster %s", path, client, server)
	cv, _ := parseVersion(client)
	sv, _ := parseVersion(server)
	switch cmp := version(cv[:min(2, len(cv))]).compare(sv[:min(2, len(sv))]); {
	case cmp < 0:
		r.problem(StatusFail, "tsh %s is older than the cluster's %s. Its major and minor version must match the cluster's.", client, server)
		r.install(m.Fix, c.OS, "")
	case cmp > 0:
		r.problem(StatusWarn, "tsh %s is newer than the cluster's %s. Its major and minor version must match the cluster's.", client, server)
		r.install(m.Fix, c.OS, "")
	}
	return r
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

func (c *Checker) teleportServerVersion(ctx context.Context, url string) (string, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return "", err
	}
	resp, err := c.HTTP.Do(req)
	if err != nil {
		return "", err
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		return "", fmt.Errorf("%s answered %s", url, resp.Status)
	}
	var ping struct {
		ServerVersion string `json:"server_version"`
	}
	if err := json.NewDecoder(io.LimitReader(resp.Body, 1<<20)).Decode(&ping); err != nil {
		return "", fmt.Errorf("reading %s: %w", url, err)
	}
	pv, ok := parseVersion(ping.ServerVersion)
	if !ok || len(pv) < 2 {
		return "", errors.New("the ping has no server_version")
	}
	return pv.String(), nil
}
