package mcp

import (
	"crypto/sha256"
	"fmt"
	"maps"
	"slices"
	"strings"

	"github.com/ashita-ai/tessera/internal/domain"
)

// An agent supplies pins from outside the registry. Only return a count
// after every pin matches the very same snapshot as the release status.
type standingPins map[string]string

func (p standingPins) ids() []string { return slices.Sorted(maps.Keys(p)) }

func (p standingPins) check(service string, current map[string]string) error {
	for _, id := range p.ids() {
		if p[id] != current[id] {
			return domain.Conflict("AGREEMENT_CHANGED", fmt.Sprintf("Hold deployment. Use tessera_inspect_service with section=terms, service=%q and dependency_id=%s. Review the difference with the consumer before updating the policy.", service, id))
		}
	}
	return nil
}

func (p standingPins) pairs() []string {
	pairs := make([]string, 0, len(p))
	for _, id := range p.ids() {
		pairs = append(pairs, id+"="+p[id])
	}
	return pairs
}

// A rollout's immutable review digest alone cannot detect a change to
// standing requirements between two pages of the same decision.
func (p standingPins) rolloutCursor(review string) string {
	if len(p) == 0 {
		return review
	}
	return fmt.Sprintf("%x", sha256.Sum256([]byte(review+"\n"+strings.Join(p.pairs(), "\n"))))
}
