//go:build !windows

package workstation

import (
	"io/fs"
	"path/filepath"

	"golang.org/x/sys/unix"
)

func (c *Checker) executableNames(name string) []string { return []string{name} }

func isExecutable(info fs.FileInfo) bool { return info.Mode()&0o111 != 0 }

// removeCommand is the command that removes path, with sudo when the user
// cannot write its directory.
func removeCommand(path string) string {
	if unix.Access(filepath.Dir(path), unix.W_OK) == nil {
		return "rm " + posixQuote(path)
	}
	return "sudo rm " + posixQuote(path)
}
