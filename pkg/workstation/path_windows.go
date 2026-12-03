//go:build windows

package workstation

import (
	"io/fs"
	"strings"
)

// executableNames are name with each extension of PATHEXT, .exe first.
func (c *Checker) executableNames(name string) []string {
	exts := strings.Split(strings.ToLower(c.Getenv("PATHEXT")), ";")
	if c.Getenv("PATHEXT") == "" {
		exts = []string{".com", ".exe", ".bat", ".cmd"}
	}
	names := []string{name + ".exe"}
	for _, ext := range exts {
		if ext != "" && ext != ".exe" {
			names = append(names, name+ext)
		}
	}
	return names
}

func isExecutable(fs.FileInfo) bool { return true }

func removeCommand(path string) string {
	return "Remove-Item " + powerShellQuote(path)
}
