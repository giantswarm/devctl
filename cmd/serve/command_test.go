package serve

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/giantswarm/devctl/v8/pkg/mcpserver"
)

// parse is the command's flags parsed from args, with no environment
// default of the principal's flags.
func parse(t *testing.T, args ...string) *flag {
	t.Helper()
	for _, env := range []string{"PRO_LANE_ADDRESS", "DEVCTL_APP_INSTALLATION", "PRO_APP_OWNER"} {
		t.Setenv(env, "")
	}
	c, f := command(Config{})
	if err := c.ParseFlags(args); err != nil {
		t.Fatal(err)
	}
	return f
}

// installations is an --installations file of one installation, its
// exchange client's id file beside it.
func installations(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	clientID := filepath.Join(dir, "client-id")
	if err := os.WriteFile(clientID, []byte("client-a"), 0o600); err != nil {
		t.Fatal(err)
	}
	file := filepath.Join(dir, "installations.json")
	body := `{"installations":[{"name":"inst-a","apiServer":"https://api.inst-a.example.com","dex":{"tokenEndpoint":"https://dex.inst-a.example.com/token","connectorId":"hub","clientIdFile":"` + clientID + `"}}]}`
	if err := os.WriteFile(file, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	return file
}

// The flags the deployments set: a personal installation's, which serves
// its organization's principal, and the fleet's (toolchain-manager), which
// serves persons.
var (
	principalFlags = []string{
		"--address=:8082", "--lane=http://127.0.0.1:8081/", "--app-organization=octo-org", "--app-owner=octo-org",
		"--app-caller-issuer=https://dex.example.com", "--app-caller-audience=devctl", "--app-caller-clients=octo-org-principal",
		"--app-installation=inst-a",
	}
	personFlags = []string{"--grant-app=octo-agents", "--github-app=octo-agents"}
)

// TestFlagSets: each flag set starts the server it names. A personal
// installation's serves the principal alone and the fleet's persons alone,
// its installations included, as before; both together serve both, the
// principal's rollout_wait reading the local installation and a person's
// the installations file.
func TestFlagSets(t *testing.T) {
	file := installations(t)
	fleet := append(append([]string{}, personFlags...), "--installations="+file)
	for name, tt := range map[string]struct {
		args      []string
		principal bool
		person    bool
		clusters  bool
		banner    []string
	}{
		"a personal installation": {
			args: principalFlags, principal: true,
			banner: []string{"serving the principal clients octo-org-principal of https://dex.example.com for octo-org"},
		},
		"the fleet": {
			args: fleet, person: true, clusters: true,
			banner: []string{"serving persons with their grant of the GitHub App octo-agents, the Authorization bearer or X-Muster-Grant-octo-agents"},
		},
		"both": {
			args: append(append([]string{}, principalFlags...), personFlags...), principal: true, person: true,
			banner: []string{"serving the principal clients", "serving persons"},
		},
		"both, a person's installations too": {
			args: append(append([]string{}, principalFlags...), fleet...), principal: true, person: true, clusters: true,
			banner: []string{"serving the principal clients", "serving persons"},
		},
	} {
		t.Run(name, func(t *testing.T) {
			f := parse(t, tt.args...)
			config, err := configOf(f)
			if err != nil {
				t.Fatal(err)
			}
			if got := config.App != nil; got != tt.principal {
				t.Errorf("serves the principal: %v, want %v", got, tt.principal)
			}
			if tt.principal && (config.App.Lane.String() != "http://127.0.0.1:8081/" || config.App.Installation != "inst-a" || config.App.Owner != "octo-org" || config.App.Callers.Audience != "devctl") {
				t.Errorf("the principal: %+v, callers %+v", config.App, config.App.Callers)
			}
			grant, ok := config.Credentials.(mcpserver.MusterGrant)
			if ok != tt.person {
				t.Errorf("serves persons: %v, want %v", ok, tt.person)
			}
			if tt.person && (grant.App != "octo-agents" || grant.GitHubApp != "octo-agents" || grant.Users == nil || grant.Installations == nil) {
				t.Errorf("a person's grant: %+v", grant)
			}
			if got := config.Clusters != nil; got != tt.clusters {
				t.Errorf("a person's installations: %v, want %v", got, tt.clusters)
			}

			// It starts, and drains at once on a cancelled context.
			if tt.principal && f.Address != ":8082" {
				t.Errorf("address %q", f.Address)
			}
			f.Address = "127.0.0.1:0"
			ctx, cancel := context.WithCancel(context.Background())
			cancel()
			var stderr bytes.Buffer
			if err := run(ctx, &stderr, f); err != nil {
				t.Fatalf("run: %v\n%s", err, stderr.String())
			}
			for _, want := range append([]string{"serves MCP at http://127.0.0.1:"}, tt.banner...) {
				if !strings.Contains(stderr.String(), want) {
					t.Errorf("stderr does not say %q:\n%s", want, stderr.String())
				}
			}
		})
	}
}

// TestPrincipal: --lane serves the organization's principal, next to a
// person's grant, installations and all. It refuses to start without the
// principal clients, the issuer or the organization, off loopback, or with
// a person's installations but no person served; its flags need --lane.
func TestPrincipal(t *testing.T) {
	complete := func() *flag {
		return &flag{
			Lane:            "127.0.0.1:8081",
			AppOrganization: "org-a",
			CallerIssuer:    "https://dex.example",
			CallerAudience:  "devctl",
			CallerClients:   []string{"org-a-principal"},
		}
	}
	app, err := principal(complete())
	if err != nil || app == nil || app.Lane.String() != "http://127.0.0.1:8081/" || app.Callers.Audience != "devctl" {
		t.Fatalf("a complete principal: %+v, %v", app, err)
	}
	if app, err := principal(&flag{}); app != nil || err != nil {
		t.Errorf("no --lane: %+v, %v, want no principal", app, err)
	}
	for name, change := range map[string]func(*flag){
		"a person's grant":                   func(f *flag) { f.GrantApp = "octo-agents" },
		"a person's grant and installations": func(f *flag) { f.GrantApp, f.Installations = "octo-agents", "installations.json" },
		"a person's grant and the local one": func(f *flag) { f.GrantApp, f.AppInstallation = "octo-agents", "inst-a" },
	} {
		f := complete()
		change(f)
		if app, err := principal(f); err != nil || app == nil {
			t.Errorf("%s: %+v, %v", name, app, err)
		}
	}
	for name, tt := range map[string]struct {
		change func(*flag)
		want   string
	}{
		"no clients":                 {change: func(f *flag) { f.CallerClients = nil }, want: "principal clients"},
		"no issuer":                  {change: func(f *flag) { f.CallerIssuer = "" }, want: "issuer"},
		"no organization":            {change: func(f *flag) { f.AppOrganization = "" }, want: "organization"},
		"installations but no grant": {change: func(f *flag) { f.Installations = "installations.json" }, want: "--grant-app"},
		"off loopback":               {change: func(f *flag) { f.Lane = "http://10.0.0.1:8081/" }, want: "loopback"},
		"principal flags alone":      {change: func(f *flag) { f.Lane = "" }, want: "--lane"},
		"the local installation alone": {change: func(f *flag) {
			f.Lane, f.AppOrganization, f.CallerIssuer, f.CallerClients, f.AppInstallation = "", "", "", nil, "inst-a"
		}, want: "--lane"},
	} {
		f := complete()
		tt.change(f)
		if _, err := principal(f); err == nil || !strings.Contains(err.Error(), tt.want) {
			t.Errorf("%s: %v, want an error naming %s", name, err, tt.want)
		}
	}
}
