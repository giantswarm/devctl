package renovate

import "github.com/titanous/json5"

// EnablesFork says whether the contents of a repository's renovate.json admit
// a GitHub fork. It mirrors Renovate's validateIncludeForks: only keys in the
// default config file admit a fork, including the legacy includeForks set to
// true. JSON5 also accepts the JSONC emitted by the fork generator. An unreadable
// configuration does not admit a fork, as in Renovate's check.
func EnablesFork(content []byte) bool {
	var config map[string]any
	if err := json5.Unmarshal(content, &config); err != nil {
		return false
	}
	return config["forkProcessing"] == "enabled" || config["includeForks"] == true
}
