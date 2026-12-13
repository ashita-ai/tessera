package coordinator

import (
	"fmt"
	"strconv"
	"strings"

	"github.com/ashita-ai/tessera/internal/domain"
)

// NextVersion computes the next semantic version given the current version and ChangeType.
func NextVersion(current string, ct domain.ChangeType) string {
	if current == "" {
		return "1.0.0"
	}
	major, minor, patch, ok := parseSemver(current)
	if !ok {
		return "1.0.0"
	}
	switch ct {
	case domain.ChangeMajor:
		return fmt.Sprintf("%d.0.0", major+1)
	case domain.ChangeMinor:
		return fmt.Sprintf("%d.%d.0", major, minor+1)
	default:
		return fmt.Sprintf("%d.%d.%d", major, minor, patch+1)
	}
}

// ValidateEnforcedVersion ensures a user-supplied version matches the required bump severity.
func ValidateEnforcedVersion(current, proposed string, ct domain.ChangeType) error {
	if current == "" {
		if _, _, _, ok := parseSemver(proposed); !ok {
			return domain.InvalidInput(fmt.Sprintf("invalid semver %q", proposed))
		}
		return nil
	}
	cMaj, cMin, cPat, okC := parseSemver(current)
	pMaj, pMin, pPat, okP := parseSemver(proposed)
	if !okC || !okP {
		return domain.InvalidInput(fmt.Sprintf("invalid semver %q", proposed))
	}
	switch ct {
	case domain.ChangeMajor:
		if pMaj <= cMaj {
			return domain.InvalidInput(fmt.Sprintf("breaking change requires a major version bump (> %s, got %s)", current, proposed))
		}
	case domain.ChangeMinor:
		if pMaj < cMaj || (pMaj == cMaj && pMin <= cMin) {
			return domain.InvalidInput(fmt.Sprintf("compatible feature change requires at least a minor bump (> %s, got %s)", current, proposed))
		}
	default:
		if pMaj < cMaj || (pMaj == cMaj && pMin < cMin) || (pMaj == cMaj && pMin == cMin && pPat <= cPat) {
			return domain.InvalidInput(fmt.Sprintf("version %s must be greater than current %s", proposed, current))
		}
	}
	return nil
}

func parseSemver(v string) (int, int, int, bool) {
	v = strings.TrimPrefix(strings.TrimSpace(v), "v")
	if idx := strings.IndexAny(v, "-+"); idx >= 0 {
		v = v[:idx]
	}
	parts := strings.Split(v, ".")
	if len(parts) != 3 {
		return 0, 0, 0, false
	}
	maj, err1 := strconv.Atoi(parts[0])
	min, err2 := strconv.Atoi(parts[1])
	pat, err3 := strconv.Atoi(parts[2])
	if err1 != nil || err2 != nil || err3 != nil || maj < 0 || min < 0 || pat < 0 {
		return 0, 0, 0, false
	}
	return maj, min, pat, true
}
