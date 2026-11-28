package githubapp

import (
	"slices"
	"testing"
)

func TestParseInstallation(t *testing.T) {
	tests := []struct {
		raw     string
		want    []string
		wantErr bool
	}{
		{raw: `{"repositories": "all"}`, want: nil},
		{raw: `{"repositories": ["b", "a", "b"]}`, want: []string{"a", "b"}},
		{raw: `{"repositories": "some"}`, wantErr: true},
		{raw: `{"repositories": []}`, wantErr: true},
		{raw: `{"repositories": ["giantswarm/a"]}`, wantErr: true},
		{raw: `{}`, wantErr: true},
		{raw: `[]`, wantErr: true},
	}
	for _, tt := range tests {
		got, err := ParseInstallation([]byte(tt.raw))
		if (err != nil) != tt.wantErr || !slices.Equal(got, tt.want) {
			t.Errorf("ParseInstallation(%s) = %v, %v; want %v, error %v", tt.raw, got, err, tt.want, tt.wantErr)
		}
	}
}

func TestSlug(t *testing.T) {
	for name, want := range map[string]string{
		"giantswarm-devctl":  "giantswarm-devctl",
		"Giant Swarm Bot":    "giant-swarm-bot",
		"  a__b..c  ":        "a-b-c",
		"bumblebee-forge-01": "bumblebee-forge-01",
	} {
		if got := Slug(name); got != want {
			t.Errorf("Slug(%q) = %q, want %q", name, got, want)
		}
	}
}
