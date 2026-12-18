package coordinator

import (
	"regexp"
	"slices"
	"strings"

	"github.com/ashita-ai/tessera/internal/domain"
)

var artifactRole = regexp.MustCompile(`^[a-z][a-z0-9._-]{0,62}$`)

// ProducerArtifacts returns the canonical set covered by one consumer
// signature. A role identifies one build output, never a file to open or
// an image to pull. Keep mutable tags and registry credentials out of it.
func ProducerArtifacts(inputs []string) ([]string, error) {
	if len(inputs) > 16 {
		return nil, domain.InvalidInput("at most 16 producer artifacts may be checked together")
	}
	if len(inputs) == 0 {
		return nil, nil
	}
	pins := slices.Clone(inputs)
	slices.Sort(pins)
	last := ""
	for _, pin := range pins {
		role, digest, ok := strings.Cut(pin, "=sha256:")
		if !ok || !artifactRole.MatchString(role) || !validDigest(digest) || strings.Trim(digest, "0") == "" {
			return nil, domain.InvalidInput("use NAME=sha256:DIGEST with a lowercase artifact name and a nonzero 64-character lowercase hex digest")
		}
		if role == last {
			return nil, domain.InvalidInput("each producer artifact name must be distinct")
		}
		last = role
	}
	return pins, nil
}
