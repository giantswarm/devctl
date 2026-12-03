package workstation

import (
	"regexp"
	"strconv"
	"strings"
)

// version is a dotted numeric version: 10.6, 3.5.10, 1.24.
type version []int

var versionPattern = regexp.MustCompile(`\d+(?:\.\d+)+`)

// parseVersion reads the first dotted version in s: "v2.7.0", "go1.24.3",
// "OpenSSH_10.6p2" and "OpenSSL 3.5.10 1 Dec 2026" all parse.
func parseVersion(s string) (version, bool) {
	m := versionPattern.FindString(s)
	if m == "" {
		return nil, false
	}
	parts := strings.Split(m, ".")
	v := make(version, 0, len(parts))
	for _, p := range parts {
		n, err := strconv.Atoi(p)
		if err != nil {
			return nil, false
		}
		v = append(v, n)
	}
	return v, true
}

// compare is -1, 0 or 1 as v is older than, the same as or newer than w; a
// missing component is 0, so 10.6 equals 10.6.0.
func (v version) compare(w version) int {
	for i := 0; i < max(len(v), len(w)); i++ {
		a, b := v.at(i), w.at(i)
		switch {
		case a < b:
			return -1
		case a > b:
			return 1
		}
	}
	return 0
}

func (v version) at(i int) int {
	if i < len(v) {
		return v[i]
	}
	return 0
}

func (v version) String() string {
	s := make([]string, len(v))
	for i, n := range v {
		s[i] = strconv.Itoa(n)
	}
	return strings.Join(s, ".")
}

// atLeast reports whether found meets minimum; false when either
// does not parse.
func atLeast(found, minimum string) bool {
	f, ok := parseVersion(found)
	if !ok {
		return false
	}
	m, ok := parseVersion(minimum)
	if !ok {
		return false
	}
	return f.compare(m) >= 0
}
