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

type routeComparison struct{ before, after HistoryEntry }

type HistoryRouteSearch struct {
	Reused      int                `json:"reused_pairs,omitempty"`
	ScreenedOut int                `json:"screened_out_pairs,omitempty"`
	Unscreened  int                `json:"unscreened_pairs,omitempty"`
	Audit       *RouteContinuation `json:"audit_arguments,omitempty"`
	Candidates  int                `json:"candidate_pairs"`
	Checked     int                `json:"checked_pairs"`
	Limited     bool               `json:"limited"`
}

// A literal edit is a reason to inspect a commit, never evidence of a
// service-level removal. Check both complete trees before listing a result.
func reviewHistoryRoutes(ctx context.Context, dir string, batch *historyBatch, entries []HistoryEntry, completed map[string]routeComparison) (HistoryRouteSearch, []RouteReplay) {
	search := HistoryRouteSearch{Limited: true, Unscreened: len(entries)}
	if batch == nil {
		return search, nil
	}
	ctx, cancel := context.WithTimeout(ctx, 18*time.Second)
	defer cancel()
	candidates, err := batch.routeCandidates(ctx, dir, entries)
	if err != nil {
		return search, nil
	}
	search.Unscreened = 0
	search.ScreenedOut = len(entries) - len(candidates)
	search.Candidates = len(candidates)
	var pending []RouteReplay
	for pos, index := range candidates {
		entry := &entries[index]
		entry.routeCandidate = true
		pair := RouteReplay{Commit: entry.Head, ExpectedBase: entry.Base}
		before := *entry
		if last, ok := completed[entry.Head]; ok && last.before == before {
			*entry = last.after
			search.Reused++
			search.Checked++
			continue
		}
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
		entry.NewSDKRoutes = len(report.RouteScan.NewSDKRoutes)
		if entry.NewSDKRoutes > 0 {
			if entry.Summary == "" {
				entry.Summary = "Updated SDK matches a newly registered HTTP route"
			}
			if entry.Example.FindingID == "" {
				var sample Brief
				sample.newSDKRoute(report.RouteScan.NewSDKRoutes[0])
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
		completed[entry.Head] = routeComparison{before, *entry}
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
	// Full review requires a changed registration and a changed caller in
	// two distinct files. Either file may be entirely new. Avoid reading
	// standalone additions that cannot satisfy that check.
	possibleCall := make([]bool, len(entries))
	for i, entry := range entries {
		edits := 0
		for _, e := range b.edits[entry.Head] {
			if e.name == e.oldName && e.after != "" && e.after != e.before && (discovery.RegistrationFile(e.name) || discovery.SDKRequestFile(e.name)) {
				edits++
			}
		}
		possibleCall[i] = edits >= 2
		for _, e := range b.edits[entry.Head] {
			if !discovery.RegistrationFile(e.oldName) || (e.before == "" && !possibleCall[i]) {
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
		// Added response keys currently have a narrower set of supported
		// readers than route calls. Confirm both on the full snapshots.
		scriptEdit := false
		for _, e := range b.edits[entry.Head] {
			if e.after != "" && discovery.RegistrationFile(e.name) {
				switch strings.ToLower(path.Ext(e.name)) {
				case ".ts", ".tsx", ".js", ".jsx", ".mjs", ".cjs", ".vue":
					scriptEdit = true
				}
			}
		}
		for _, e := range b.edits[entry.Head] {
			before := files[registrationFile{e.before, e.oldName}]
			after := files[registrationFile{e.after, e.name}]
			newKey := slices.ContainsFunc(after, func(key string) bool {
				_, found := slices.BinarySearch(before, key)
				if found {
					return false
				}
				if possibleCall[i] && strings.Contains(key, " /") {
					return true
				}
				return e.before != "" && (strings.HasPrefix(key, "branch:") || scriptEdit && strings.HasPrefix(key, "key:"))
			})
			if newKey || slices.ContainsFunc(before, func(route string) bool { _, ok := slices.BinarySearch(after, route); return !ok }) {
				candidates = append(candidates, i)
				break
			}
		}
	}
	return candidates, nil
}
