package serve

import (
	"strings"
	"testing"
)

// TestAppMode: --lane turns App mode on, which refuses to start
// without the principal clients, the issuer or the organization, with a
// person's grant, or off loopback.
func TestAppMode(t *testing.T) {
	complete := func() *flag {
		return &flag{
			Lane:            "127.0.0.1:8081",
			AppOrganization: "bumblebee",
			CallerIssuer:    "https://dex.example",
			CallerAudience:  "devctl",
			CallerClients:   []string{"bumblebee-principal"},
		}
	}
	app, err := appMode(complete())
	if err != nil || app == nil || app.Lane.String() != "http://127.0.0.1:8081/" || app.Callers.Audience != "devctl" {
		t.Fatalf("a complete App mode: %+v, %v", app, err)
	}
	if app, err := appMode(&flag{}); app != nil || err != nil {
		t.Errorf("no --lane: %+v, %v, want person mode", app, err)
	}
	for name, tt := range map[string]struct {
		change func(*flag)
		want   string
	}{
		"no clients":       {change: func(f *flag) { f.CallerClients = nil }, want: "principal clients"},
		"no issuer":        {change: func(f *flag) { f.CallerIssuer = "" }, want: "issuer"},
		"no organization":  {change: func(f *flag) { f.AppOrganization = "" }, want: "organization"},
		"a person's grant": {change: func(f *flag) { f.GrantApp = "github" }, want: "--grant-app"},
		"installations":    {change: func(f *flag) { f.Installations = "installations.json" }, want: "rollout_wait"},
		"off loopback":     {change: func(f *flag) { f.Lane = "http://10.0.0.1:8081/" }, want: "loopback"},
		"App flags alone":  {change: func(f *flag) { f.Lane = "" }, want: "--lane"},
	} {
		f := complete()
		tt.change(f)
		if _, err := appMode(f); err == nil || !strings.Contains(err.Error(), tt.want) {
			t.Errorf("%s: %v, want an error naming %s", name, err, tt.want)
		}
	}
}
