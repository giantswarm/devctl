package renovate

import (
	"regexp"

	"github.com/titanous/json5"
)

// topLevelDisabled matches a top-level `enabled: false` of a configuration
// that does not parse; one nested in packageRules is indented further.
var topLevelDisabled = regexp.MustCompile(`(?m)^\s{0,2}["']?enabled["']?\s*:\s*false`)

// Disables says whether a Renovate configuration, JSON, JSONC or JSON5, turns
// Renovate off for the whole repository.
func Disables(config []byte) bool {
	var parsed map[string]any
	if err := json5.Unmarshal(config, &parsed); err != nil {
		return topLevelDisabled.Match(config)
	}
	return parsed["enabled"] == false
}
