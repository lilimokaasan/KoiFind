package updater

import (
	"strconv"
	"strings"
)

// Version is injected at build time via -ldflags "-X koifind/internal/updater.Version=vX.Y.Z".
var Version = "v1.0.0"

// DefaultRepo is the canonical GitHub repository slug for KoiFind updates.
const DefaultRepo = "lilimokaasan/KoiFind"

type parsedVersion struct {
	major int
	minor int
	patch int
	pre   string
}

func parseVersion(raw string) parsedVersion {
	s := strings.TrimSpace(raw)
	s = strings.TrimPrefix(s, "v")
	s = strings.TrimPrefix(s, "V")

	if idx := strings.IndexByte(s, '+'); idx >= 0 {
		s = s[:idx]
	}
	pre := ""
	if idx := strings.IndexByte(s, '-'); idx >= 0 {
		pre = s[idx+1:]
		s = s[:idx]
	}

	parts := strings.Split(s, ".")
	pv := parsedVersion{pre: pre}
	if len(parts) >= 1 {
		pv.major, _ = strconv.Atoi(strings.TrimSpace(parts[0]))
	}
	if len(parts) >= 2 {
		pv.minor, _ = strconv.Atoi(strings.TrimSpace(parts[1]))
	}
	if len(parts) >= 3 {
		pv.patch, _ = strconv.Atoi(strings.TrimSpace(parts[2]))
	}
	return pv
}

// CompareVersions compares two semver-like strings and returns -1 if a < b, 0 if a == b, or 1 if a > b.
func CompareVersions(a, b string) int {
	pa := parseVersion(a)
	pb := parseVersion(b)

	if pa.major != pb.major {
		if pa.major < pb.major {
			return -1
		}
		return 1
	}
	if pa.minor != pb.minor {
		if pa.minor < pb.minor {
			return -1
		}
		return 1
	}
	if pa.patch != pb.patch {
		if pa.patch < pb.patch {
			return -1
		}
		return 1
	}
	if pa.pre == pb.pre {
		return 0
	}
	if pa.pre == "" {
		return 1
	}
	if pb.pre == "" {
		return -1
	}
	if pa.pre < pb.pre {
		return -1
	}
	return 1
}

// IsNewer returns true if latest is strictly newer than current.
func IsNewer(current, latest string) bool {
	if strings.TrimSpace(latest) == "" {
		return false
	}
	return CompareVersions(latest, current) > 0
}
