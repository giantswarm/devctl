package renovate

import "testing"

func TestEnablesFork(t *testing.T) {
	testCases := []struct {
		name   string
		config string
		want   bool
	}{
		{name: "JSON", config: `{"forkProcessing": "enabled"}`, want: true},
		{name: "JSONC of the fork generator", config: "// DO NOT EDIT.\n{\n  // Admits the fork.\n  \"forkProcessing\": \"enabled\"\n}\n", want: true},
		{name: "legacy includeForks", config: `{"includeForks": true}`, want: true},
		{name: "another value", config: `{"forkProcessing": "disabled"}`},
		{name: "commented out", config: "{\n  // \"forkProcessing\": \"enabled\"\n}\n"},
		{name: "nested", config: `{"packageRules": [{"forkProcessing": "enabled"}]}`},
		{name: "invalid", config: `{"forkProcessing": "enabled"`},
		{name: "no file", config: ""},
	}
	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			if got := EnablesFork([]byte(tc.config)); got != tc.want {
				t.Errorf("EnablesFork() = %v, want %v", got, tc.want)
			}
		})
	}
}
