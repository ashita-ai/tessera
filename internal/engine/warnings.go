package engine

import (
	"cmp"
	"fmt"
	"slices"

	"github.com/ashita-ai/tessera/internal/domain"
)

// A shared error enum can occur under several responses of every endpoint.
// Group the same advice by field and value, without assuming the schemas
// themselves are identical. Breaking changes always keep their individual
// scope for consumer filtering. Only the caller-owned copy is compacted.
func groupResponseWarnings(changes []domain.DiffChange) []domain.DiffChange {
	type key struct{ field, value string }
	seen := make(map[key]int)
	out := changes[:0]
	for _, ch := range changes {
		if ch.Code != "RESPONSE_ENUM_VALUE_ADDED" || ch.Severity != domain.SeverityWarning ||
			ch.Direction != "response" || ch.Operation == "" || ch.Path == "" ||
			ch.FieldPath == "" || len(ch.Locations) != 0 {
			out = append(out, ch)
			continue
		}
		k := key{ch.FieldPath, ch.NewValue}
		index, found := seen[k]
		if !found {
			seen[k] = len(out)
			out = append(out, ch)
			continue
		}
		group := &out[index]
		if group.Locations == nil {
			group.Locations = []domain.DiffLocation{{Operation: group.Operation, Path: group.Path}}
		}
		group.Locations = append(group.Locations, domain.DiffLocation{Operation: ch.Operation, Path: ch.Path})
	}
	for _, i := range seen {
		ch := &out[i]
		if len(ch.Locations) == 0 {
			continue
		}
		slices.SortFunc(ch.Locations, func(a, b domain.DiffLocation) int {
			return cmp.Or(cmp.Compare(a.Operation, b.Operation), cmp.Compare(a.Path, b.Path))
		})
		ch.Locations = slices.Compact(ch.Locations)
		if len(ch.Locations) == 1 {
			ch.Locations = nil
			continue
		}
		var ops []string
		for _, loc := range ch.Locations {
			if len(ops) == 0 || ops[len(ops)-1] != loc.Operation {
				ops = append(ops, loc.Operation)
			}
		}
		if len(ops) > 1 {
			ch.AffectedOperations, ch.Operation = ops, ""
		}
		ch.Path = ch.FieldPath
		ch.Message = fmt.Sprintf("Response field %q can return %q in %d locations across %d operation(s). Check clients with exhaustive switches.", ch.FieldPath, ch.NewValue, len(ch.Locations), len(ops))
	}
	clear(changes[len(out):])
	return out
}
