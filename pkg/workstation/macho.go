package workstation

import (
	"debug/macho"
	"errors"
	"strings"
)

// machoImports lists the dynamic libraries a Mach-O binary links, the first
// architecture of a universal binary.
func machoImports(path string) ([]string, error) {
	if fat, err := macho.OpenFat(path); err == nil {
		defer func() { _ = fat.Close() }()
		if len(fat.Arches) == 0 {
			return nil, errors.New("universal binary without architectures")
		}
		return fat.Arches[0].ImportedLibraries()
	}
	f, err := macho.Open(path)
	if err != nil {
		return nil, err
	}
	defer func() { _ = f.Close() }()
	return f.ImportedLibraries()
}

// shellQuote quotes s for a POSIX shell or PowerShell when it has anything
// but safe characters.
func shellQuote(s string) string {
	if s != "" && strings.IndexFunc(s, func(r rune) bool {
		safe := r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' || strings.ContainsRune("/._-:\\+@", r)
		return !safe
	}) < 0 {
		return s
	}
	return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'"
}
