package localreview

import (
	"context"
	"maps"
	"path"
	"slices"
	"strings"
	"time"

	"github.com/ashita-ai/tessera/internal/discovery"
)

const historyRouteLimit = 3

type HistoryRouteSearch struct {
	Candidates int  `json:"candidate_pairs"`
	Checked    int  `json:"checked_pairs"`
	Limited    bool `json:"limited"`
}

// A literal edit is a reason to inspect a commit, never evidence of a
// service-level removal. Check both complete trees before listing a result.
func reviewHistoryRoutes(ctx context.Context, dir string, batch *historyBatch, entries []HistoryEntry) (HistoryRouteSearch, []RouteReplay) {
	search := HistoryRouteSearch{Limited: true}
	if batch == nil {
		return search, nil
	}
	ctx, cancel := context.WithTimeout(ctx, 18*time.Second)
	defer cancel()
	candidates, err := batch.routeCandidates(ctx, dir, entries)
	if err != nil {
		return search, nil
	}
	search.Candidates = len(candidates)
	var pending []RouteReplay
	for pos, index := range candidates {
		entry := &entries[index]
		pair := RouteReplay{Commit: entry.Head, ExpectedBase: entry.Base}
		if pos >= historyRouteLimit || ctx.Err() != nil {
			pending = append(pending, pair)
			continue
		}
		report := &Report{BaseCommit: entry.Base, HeadCommit: entry.Head, edits: batch.edits[entry.Head]}
		var callers reviewCallerIndex
		callers.annotate(ctx, dir, report, true)
		if ctx.Err() != nil || report.RouteScan == nil || report.RouteScan.Error != "" || report.RouteScan.skippedNewCalls {
			pending = append(pending, pair)
			continue
		}
		search.Checked++
		removed := report.RouteScan.Removed
		if len(removed) == 0 && len(report.RouteScan.Responses) == 0 && len(report.RouteScan.NewCalls) == 0 && len(report.RouteScan.Branches) == 0 {
			continue
		}
		entry.Missing = len(removed)
		if len(removed) > 0 && entry.Summary == "" {
			entry.Summary = "HTTP registration missing from tracked source"
		}
		if len(removed) > 0 && entry.Example.FindingID == "" {
			r := removed[0]
			entry.Example = HistoryExample{FindingID: registrationFindingID(r), Rule: "REGISTRATION_MISSING"}
			if safeContextHit(ContextHit{Producer: "local", Operation: r.Route}) {
				entry.Example.Operation = r.Route
			}
		}
		entry.ErrorBranches = len(report.RouteScan.Branches)
		if entry.ErrorBranches > 0 {
			if entry.Summary == "" {
				entry.Summary = "Go handler error branch changed"
			}
			if entry.Example.FindingID == "" {
				var sample Brief
				sample.errorBranch(report.RouteScan.Branches[0], nil)
				f := sample.Findings[0]
				entry.Example = HistoryExample{FindingID: f.ID, Rule: f.Rule, Operation: f.Operation}
			}
		}
		entry.NewCalls = len(report.RouteScan.NewCalls)
		if entry.NewCalls > 0 {
			if entry.Summary == "" {
				entry.Summary = "Updated client calls a newly registered HTTP route"
			}
			if entry.Example.FindingID == "" {
				var sample Brief
				sample.newRouteCall(report.RouteScan.NewCalls[0])
				f := sample.Findings[0]
				entry.Example = HistoryExample{FindingID: f.ID, Rule: f.Rule, Operation: f.Operation}
			}
		}
		for _, change := range report.RouteScan.Responses {
			entry.RemovedKeys += len(change.Removed)
			entry.ChangedTypes += len(change.ChangedTypes)
			entry.OptionalKeys += len(change.MadeOptional)
			entry.NewReads += len(change.NewReads)
			if change.Unresolved {
				entry.ResponsesUnresolved++
			}
			if entry.Summary == "" {
				entry.Summary = "Go HTTP response changed"
			}
			if entry.Example.FindingID == "" {
				var sample Brief
				change.Callers = nil
				sample.responseMap(change, nil)
				f := sample.Findings[0]
				entry.Example = HistoryExample{FindingID: f.ID, Rule: f.Rule, Field: f.Field}
				if safeContextHit(ContextHit{Producer: change.ServiceName, Operation: f.Operation}) {
					entry.Example.Operation = f.Operation
				}
			}
		}
	}
	search.Limited = search.Checked < search.Candidates
	return search, pending
}

type registrationFile struct{ id, name string }

// Compare within one file first. A second service can still register the
// same method and path in the same commit. Moved routes are checked later.
func (b *historyBatch) routeCandidates(ctx context.Context, dir string, entries []HistoryEntry) ([]int, error) {
	files := map[registrationFile][]string{}
	read := map[string][]string{}
	for _, entry := range entries {
		for _, e := range b.edits[entry.Head] {
			if e.before == "" || !discovery.RegistrationFile(e.oldName) {
				continue
			}
			for _, f := range []registrationFile{{e.before, e.oldName}, {e.after, e.name}} {
				if _, seen := files[f]; seen || f.id == "" || !discovery.RegistrationFile(f.name) {
					continue
				}
				if len(files) >= 4096 {
					return nil, errHistoryBatch
				}
				files[f] = nil
				read[f.id] = append(read[f.id], f.name)
			}
		}
	}
	if len(files) == 0 {
		return nil, nil
	}
	var budget = 64 << 20
	analyze := func(id string, raw []byte) {
		for _, name := range read[id] {
			budget -= len(raw)
			if budget < 0 || len(raw) > 2<<20 || ctx.Err() != nil {
				budget = -1
				return
			}
			files[registrationFile{id, name}] = discovery.HistoryHTTPKeys(name, string(raw))
		}
	}
	for id := range read {
		if raw, ok := b.blobs[id]; ok {
			analyze(id, raw)
			delete(read, id)
		}
	}
	if len(read) > 0 {
		if err := readHistoryBlobs(ctx, dir, slices.Sorted(maps.Keys(read)), analyze); err != nil {
			return nil, err
		}
	}
	if budget < 0 || ctx.Err() != nil {
		return nil, errHistoryBatch
	}
	var candidates []int
	for i, entry := range entries {
		// Added keys and routes need a client edit before checking rollout order.
		// Confirm the specific read on the complete snapshots.
		clientEdit := false
		for _, e := range b.edits[entry.Head] {
			if e.after != "" && discovery.RegistrationFile(e.name) {
				switch strings.ToLower(path.Ext(e.name)) {
				case ".ts", ".tsx", ".js", ".jsx", ".mjs", ".cjs", ".vue":
					clientEdit = true
				}
			}
		}
		for _, e := range b.edits[entry.Head] {
			before := files[registrationFile{e.before, e.oldName}]
			after := files[registrationFile{e.after, e.name}]
			newKey := slices.ContainsFunc(after, func(key string) bool {
				_, found := slices.BinarySearch(before, key)
				return !found && (strings.HasPrefix(key, "branch:") || clientEdit && (strings.HasPrefix(key, "key:") || strings.Contains(key, " /")))
			})
			if newKey || slices.ContainsFunc(before, func(route string) bool { _, ok := slices.BinarySearch(after, route); return !ok }) {
				candidates = append(candidates, i)
				break
			}
		}
	}
	return candidates, nil
}
