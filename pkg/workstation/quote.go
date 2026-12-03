package workstation

import "strings"

// quote leaves s as it is when every character is in safe, and otherwise
// wraps it in single quotes, each single quote inside written as escaped.
func quote(s, safe, escaped string) string {
	if s != "" && strings.IndexFunc(s, func(r rune) bool {
		ok := r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' || strings.ContainsRune(safe, r)
		return !ok
	}) < 0 {
		return s
	}
	return "'" + strings.ReplaceAll(s, "'", escaped) + "'"
}

// posixQuote quotes s for a POSIX shell.
func posixQuote(s string) string { return quote(s, "/._-:+@", `'\''`) }

// powerShellQuote quotes s for PowerShell, which doubles a single quote
// inside single quotes.
func powerShellQuote(s string) string { return quote(s, `/._-:+@\`, "''") }
