package localreview

import (
	"cmp"
	"path/filepath"
	"strings"

	"github.com/ashita-ai/tessera/internal/domain"
)

// A protobuf field change may name its RPC only in AffectedOperations.
// Never choose an arbitrary consumer of a shared type.
func watchOperation(change domain.DiffChange) string {
	if change.Operation != "" {
		return change.Operation
	}
	if len(change.AffectedOperations) == 1 {
		return change.AffectedOperations[0]
	}
	return ""
}

// Suggest arguments only when the original tracked provider is unambiguous.
// The candidate can have lost the entire handler or contract. Resolve the
// operation against the same baseline that tessera_watch will use.
func (idx *reviewCallerIndex) watchArgumentsForReview(r *Report) {
	// Separate versions of one API may use the same service and key.
	// An explicit spec path selects one contract, never its shared callers.
	type scopedOperation struct {
		operation reviewOperation
		spec      string
	}
	matches := map[scopedOperation]domain.RouteMatch{}
	ambiguous := map[scopedOperation]bool{}
	for _, m := range idx.matches {
		op := scopedOperation{reviewOperation{m.ServiceName, m.Operation}, m.SpecPath}
		if prev, ok := matches[op]; ok && prev != m {
			ambiguous[op] = true
		}
		matches[op] = m
	}
	target := func(op reviewOperation, spec, location string) *WatchArguments {
		key := scopedOperation{op, spec}
		if ambiguous[key] {
			return nil
		}
		if spec != "" {
			if idx.owners[op] == 0 || !watchPath(spec) {
				return nil
			}
			if m, ok := matches[key]; ok {
				if location != "" && location != m.Location {
					return nil
				}
				location = m.Location
			} else if location != "" {
				return nil
			}
		} else if location == "" || idx.owners[op] != 0 || idx.registrations[op.service][op.key] != location {
			return nil
		}
		if location != "" {
			if file, _ := routeLocation(location); !watchPath(file) {
				return nil
			}
		}
		hit := ContextHit{Producer: op.service, Operation: op.key, SpecPath: spec, Registration: location}
		if !safeContextHit(hit) || !watchLabel(op.service, 200) || !watchLabel(op.key, 500) || strings.Contains(op.key, "*") {
			return nil
		}
		return &WatchArguments{Service: op.service, Operation: op.key, SpecPath: spec}
	}
	for i := range r.Files {
		f := &r.Files[i]
		if f.Diff == nil || !f.Diff.IsBreaking || f.Error != "" {
			continue
		}
		path := filepath.ToSlash(f.beforeName)
		if idx.unreadable[path] != nil {
			continue
		}
		f.watches = map[string]*WatchArguments{}
		wanted := map[string]bool{}
		for _, ch := range f.Diff.Changes {
			if key := watchOperation(ch); ch.Severity == domain.SeverityBreaking && key != "" {
				wanted[key] = true
			}
		}
		for _, op := range idx.operations[path] {
			if !wanted[op.key] {
				continue
			}
			if _, exists := f.watches[op.key]; exists {
				f.watches[op.key] = nil
				continue
			}
			f.watches[op.key] = target(op, path, "")
		}
	}
	if s := r.RouteScan; s != nil && len(s.Removed)+len(s.Responses)+len(s.Branches) != 0 {
		s.watches = map[reviewOperation]*WatchArguments{}
		for _, route := range s.Branches {
			op := reviewOperation{route.ServiceName, cmp.Or(route.Operation, route.Route)}
			s.watches[reviewOperation{route.ServiceName, route.Route}] = target(op, route.SpecPath, route.Location)
		}
		for _, route := range s.Responses {
			op := reviewOperation{route.ServiceName, cmp.Or(route.Operation, route.Route)}
			s.watches[reviewOperation{route.ServiceName, route.Route}] = target(op, route.SpecPath, route.Location)
		}
		for _, route := range s.Removed {
			op := reviewOperation{route.ServiceName, cmp.Or(route.Operation, route.Route)}
			s.watches[reviewOperation{route.ServiceName, route.Route}] = target(op, route.SpecPath, route.Location)
		}
	}
}
