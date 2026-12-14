package engine

import (
	"maps"
	"slices"

	"github.com/ashita-ai/tessera/internal/domain"
)

// TypeUsage maps a schema type to the baseline operations that can reach it.
// Missing entries keep the conservative interface-wide impact.
type TypeUsage map[string][]string

// IndexTypeUsage walks native type references from each operation. A per-root
// visited set handles cycles and shared subgraphs without enumerating paths.
// Discard the entire index on budget exhaustion. A partial list of consumers
// would let an incomplete analysis suppress a real conflict.
func IndexTypeUsage(roots, refs map[string][]string) TypeUsage {
	usage := TypeUsage{}
	remaining := 1_000_000
	for _, op := range slices.Sorted(maps.Keys(roots)) {
		remaining -= len(roots[op])
		if remaining < 0 {
			return nil
		}
		seen := map[string]bool{}
		queue := slices.Clone(roots[op])
		for len(queue) > 0 {
			name := queue[0]
			queue = queue[1:]
			if seen[name] {
				continue
			}
			seen[name] = true
			usage[name] = append(usage[name], op)
			remaining -= len(refs[name])
			if remaining < 0 {
				return nil
			}
			queue = append(queue, refs[name]...)
		}
	}
	return usage
}

// Scope annotates only changes that lack a more specific operation key.
func (usage TypeUsage) Scope(name string, changes []domain.DiffChange) {
	for i := range changes {
		if changes[i].Operation == "" {
			changes[i].AffectedOperations = usage[name]
		}
	}
}
