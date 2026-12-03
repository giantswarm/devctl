package workstation

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"regexp"
	"strings"
)

// pythonInScript finds a Python interpreter a wrapper script runs, such as
// Homebrew's az: "/opt/homebrew/Cellar/azure-cli/2.67.0/libexec/bin/python" -Im azure.cli.
var pythonInScript = regexp.MustCompile(`[^\s"'=]*[/\\]python[0-9.]*(?:\.exe)?\b`)

// checkCloudCLI checks, best effort, the OpenSSL of the Python behind a
// cloud CLI. A CLI that bundles its Python in a binary is skipped.
func (c *Checker) checkCloudCLI(ctx context.Context, t Tool) Result {
	id := KindCloudCLI + "/" + t.Name
	minimum := c.Manifest.CloudCLIs.MinOpenSSLVersion
	path := c.lookPath(t.Name)
	if path == "" {
		return skipped(id, KindCloudCLI, t.Name+" is not on PATH")
	}
	python, err := c.scriptPython(path)
	if err != nil || python == "" {
		return skipped(id, KindCloudCLI, sprintf("%s: cannot find the Python it runs", path))
	}
	r := newResult(id, KindCloudCLI)
	stdout, _, err := c.Run(ctx, python, "-I", "-c", "import ssl; print(ssl.OPENSSL_VERSION)")
	if err != nil {
		r.raise(StatusWarn)
		r.Found = sprintf("%s: %s cannot tell its OpenSSL: %v", path, python, err)
		return r
	}
	lib, ok := tlsLibraryOK(strings.TrimSpace(stdout), minimum)
	r.Found = sprintf("%s: Python %s with %s", path, python, lib)
	if !ok {
		r.raise(StatusFail)
		r.note("%s is not OpenSSL %s or newer, so %s offers no hybrid key exchange", lib, minimum, t.Name)
		r.Fix = t.Install.fix(c.OS, t.Docs)
	}
	return r
}

// scriptPython is the Python a wrapper script at path runs: its shebang's
// interpreter, or an absolute path to a python in its text.
func (c *Checker) scriptPython(path string) (string, error) {
	if target, err := filepath.EvalSymlinks(path); err == nil {
		path = target
	}
	f, err := os.Open(path) // #nosec G304 -- a tool found on PATH
	if err != nil {
		return "", err
	}
	defer func() { _ = f.Close() }()
	head := make([]byte, 8192)
	n, _ := f.Read(head)
	head = head[:n]
	if bytes.IndexByte(head, 0) >= 0 {
		return "", nil // a binary
	}
	if line, ok := bytes.CutPrefix(head, []byte("#!")); ok {
		fields := strings.Fields(firstLine(string(line)))
		if len(fields) > 0 && strings.Contains(filepath.Base(fields[0]), "python") {
			return fields[0], nil
		}
		// #!/usr/bin/env python3
		if len(fields) > 1 && filepath.Base(fields[0]) == "env" && strings.Contains(fields[1], "python") {
			return c.lookPath(fields[1]), nil
		}
	}
	for _, m := range pythonInScript.FindAllString(string(head), -1) {
		if filepath.IsAbs(m) {
			return m, nil
		}
	}
	return "", nil
}
