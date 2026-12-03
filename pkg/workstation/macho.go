package workstation

import (
	"debug/macho"
	"errors"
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
