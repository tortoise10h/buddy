package update

import (
	"fmt"
	"strconv"
	"strings"
)

// Semver represents a parsed SemVer 2.0.0 version.
type Semver struct {
	Major      int
	Minor      int
	Patch      int
	Prerelease []string
	Build      string
	Raw        string
}

// NormalizeTag ensures a version tag has a leading "v" and trimmed whitespace.
func NormalizeTag(tag string) string {
	t := strings.TrimSpace(tag)
	if t == "" {
		return ""
	}
	if strings.HasPrefix(t, "v") || strings.HasPrefix(t, "V") {
		return "v" + t[1:]
	}
	return "v" + t
}

// ParseSemver parses a SemVer 2.0.0 string with an optional leading "v".
func ParseSemver(raw string) (Semver, error) {
	s := strings.TrimSpace(raw)
	if s == "" {
		return Semver{}, fmt.Errorf("empty version string")
	}
	trimmed := strings.TrimPrefix(strings.TrimPrefix(s, "v"), "V")

	// Split off optional +build metadata.
	var build string
	if idx := strings.IndexByte(trimmed, '+'); idx >= 0 {
		build = trimmed[idx+1:]
		if build == "" {
			return Semver{}, fmt.Errorf("invalid build metadata in version %q", raw)
		}
		trimmed = trimmed[:idx]
	}

	// Split off optional -prerelease identifiers.
	var prerelease []string
	if idx := strings.IndexByte(trimmed, '-'); idx >= 0 {
		preStr := trimmed[idx+1:]
		if preStr == "" {
			return Semver{}, fmt.Errorf("empty prerelease in version %q", raw)
		}
		prerelease = strings.Split(preStr, ".")
		for _, id := range prerelease {
			if id == "" {
				return Semver{}, fmt.Errorf("empty prerelease identifier in version %q", raw)
			}
		}
		trimmed = trimmed[:idx]
	}

	parts := strings.Split(trimmed, ".")
	if len(parts) != 3 {
		return Semver{}, fmt.Errorf("invalid semver %q: expected major.minor.patch", raw)
	}

	major, err := parseNonNegInt(parts[0])
	if err != nil {
		return Semver{}, fmt.Errorf("invalid major version in %q: %w", raw, err)
	}
	minor, err := parseNonNegInt(parts[1])
	if err != nil {
		return Semver{}, fmt.Errorf("invalid minor version in %q: %w", raw, err)
	}
	patch, err := parseNonNegInt(parts[2])
	if err != nil {
		return Semver{}, fmt.Errorf("invalid patch version in %q: %w", raw, err)
	}

	return Semver{
		Major:      major,
		Minor:      minor,
		Patch:      patch,
		Prerelease: prerelease,
		Build:      build,
		Raw:        s,
	}, nil
}

func parseNonNegInt(s string) (int, error) {
	if s == "" {
		return 0, fmt.Errorf("empty number")
	}
	for i := 0; i < len(s); i++ {
		if s[i] < '0' || s[i] > '9' {
			return 0, fmt.Errorf("non-digit character in %q", s)
		}
	}
	v, err := strconv.Atoi(s)
	if err != nil || v < 0 {
		return 0, fmt.Errorf("out of range: %q", s)
	}
	return v, nil
}

// Compare returns -1 if a < b, 0 if a == b, or +1 if a > b per SemVer 2.0.0.
func (a Semver) Compare(b Semver) int {
	if a.Major != b.Major {
		return cmpInt(a.Major, b.Major)
	}
	if a.Minor != b.Minor {
		return cmpInt(a.Minor, b.Minor)
	}
	if a.Patch != b.Patch {
		return cmpInt(a.Patch, b.Patch)
	}

	aPre := len(a.Prerelease) > 0
	bPre := len(b.Prerelease) > 0
	if !aPre && !bPre {
		return 0
	}
	// Stable release has higher precedence than a pre-release of the same core version.
	if !aPre && bPre {
		return 1
	}
	if aPre && !bPre {
		return -1
	}

	limit := len(a.Prerelease)
	if len(b.Prerelease) < limit {
		limit = len(b.Prerelease)
	}
	for i := 0; i < limit; i++ {
		if c := comparePreIdent(a.Prerelease[i], b.Prerelease[i]); c != 0 {
			return c
		}
	}
	return cmpInt(len(a.Prerelease), len(b.Prerelease))
}

func comparePreIdent(a, b string) int {
	if a == b {
		return 0
	}
	aNum, aErr := parseNonNegInt(a)
	bNum, bErr := parseNonNegInt(b)
	switch {
	case aErr == nil && bErr == nil:
		return cmpInt(aNum, bNum)
	case aErr == nil && bErr != nil:
		// Numeric identifiers always have lower precedence than non-numeric identifiers.
		return -1
	case aErr != nil && bErr == nil:
		return 1
	default:
		return strings.Compare(a, b)
	}
}

func cmpInt(a, b int) int {
	if a < b {
		return -1
	}
	if a > b {
		return 1
	}
	return 0
}

// CompareSemver parses and compares two SemVer strings (-1, 0, +1).
func CompareSemver(a, b string) (int, error) {
	va, err := ParseSemver(a)
	if err != nil {
		return 0, err
	}
	vb, err := ParseSemver(b)
	if err != nil {
		return 0, err
	}
	return va.Compare(vb), nil
}

// IsNewer reports whether candidate is strictly newer than current.
func IsNewer(candidate, current string) (bool, error) {
	c, err := CompareSemver(candidate, current)
	if err != nil {
		return false, err
	}
	return c > 0, nil
}

// IsDevVersion reports whether v represents an unreleased local development build.
func IsDevVersion(v string) bool {
	s := strings.ToLower(strings.TrimSpace(v))
	if s == "" || s == "dev" || s == "unknown" || s == "none" {
		return true
	}
	if s == "v0.1.0-dev" || s == "0.1.0-dev" {
		return true
	}
	sv, err := ParseSemver(s)
	if err != nil {
		return strings.Contains(s, "dev") || strings.Contains(s, "dirty")
	}
	for _, id := range sv.Prerelease {
		if id == "dev" || id == "dirty" || strings.HasPrefix(id, "dev") {
			return true
		}
	}
	return strings.Contains(strings.ToLower(sv.Build), "dirty")
}
