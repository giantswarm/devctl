package appflag

import (
	"strings"
	"testing"
	"time"
)

func TestValidate(t *testing.T) {
	tests := []struct {
		name  string
		flags Flags
		args  []string
		want  string
	}{
		{name: "valid", flags: Flags{Vault: "Engineering", Timeout: time.Minute}, args: []string{"giantswarm-example"}},
		{name: "no name", flags: Flags{Vault: "Engineering", Timeout: time.Minute}, want: "name the App"},
		{name: "two names", flags: Flags{Vault: "Engineering", Timeout: time.Minute}, args: []string{"a", "b"}, want: "name the App"},
		{name: "no vault", flags: Flags{Timeout: time.Minute}, args: []string{"giantswarm-example"}, want: "--vault"},
		{name: "no timeout", flags: Flags{Vault: "Engineering"}, args: []string{"giantswarm-example"}, want: "--timeout must be positive"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			err := tt.flags.Validate(tt.args)
			if tt.want == "" && err != nil || tt.want != "" && (err == nil || !strings.Contains(err.Error(), tt.want)) {
				t.Errorf("Validate = %v, want %q", err, tt.want)
			}
		})
	}
}
