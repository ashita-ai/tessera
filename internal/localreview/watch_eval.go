package localreview

import (
	"cmp"
	"fmt"
	"io/fs"
	"path"
	"regexp"
	"slices"
	"strings"
	"unicode"

	"github.com/ashita-ai/tessera/internal/domain"
)

// Evaluate the full report, independent of its aggregate gate and any brief
// pagination. Discovery has already checked the owner and operation of each
// watched file. A gap in an unrelated contract must not trip this watch.
func evaluateWatch(report *Report, rule OperationWatch, baseEvidence bool, callers []domain.InferredDepInfo) WatchResult {
	w := watchEvaluation{WatchResult: WatchResult{Watch: rule}, baseEvidence: baseEvidence}
	if report == nil {
		w.gap("Review unavailable")
		return w.result(nil)
	}
	w.contract(report)
	w.registration(report)
	if baseEvidence && rule.Mode != "breaking" {
		w.queuePayload(report)
	}
	if baseEvidence && rule.Mode != "breaking" && strings.Contains(rule.Operation, " /") {
		w.wire(report)
	}
	return w.result(callers)
}

type watchEvaluation struct {
	WatchResult
	baseEvidence        bool
	missing             bool
	breaks, hints, gaps []string
}

func (w *watchEvaluation) gap(reason string) {
	w.gaps = append(w.gaps, briefText(reason))
}

func (w *watchEvaluation) result(callers []domain.InferredDepInfo) WatchResult {
	// Keep a structured distinction between engine verdicts and static
	// hints. Agents should not need to parse a display string to tell.
	switch {
	case len(w.breaks) > 0:
		w.Signal = "breaking_contract"
		if w.missing && len(w.breaks) == 1 {
			w.Signal = "missing_registration"
		}
	case len(w.Reasons) > 0:
		w.Signal = "contract_change"
		if w.Watch.registrationAdded && len(w.Reasons) == 1 {
			w.Signal = "new_registration"
		}
	case len(w.hints) > 0:
		w.Signal = "source_hint"
	case len(w.gaps) > 0:
		w.Signal = "incomplete"
	default:
		w.Signal = "none"
	}
	// Notifications show the first reason. Lead with a concrete break or
	// missing registration before compatible changes and source hints.
	distinct := func(values []string) []string {
		slices.Sort(values)
		return slices.Compact(values)
	}
	w.Reasons = append(distinct(w.breaks), distinct(w.Reasons)...)
	w.Reasons = append(w.Reasons, distinct(w.hints)...)
	// A definite change remains actionable even if another check failed.
	switch {
	case len(w.Reasons) != 0:
		w.Status = "changed"
		if w.baseEvidence && !w.Watch.ambiguousWire && len(w.Callers) == 0 {
			for _, d := range callers {
				w.caller(d.Consumer)
			}
		}
	case len(w.gaps) != 0:
		w.Status = "incomplete"
	default:
		w.Status = "unchanged"
	}
	w.Reasons = append(w.Reasons, distinct(w.gaps)...)
	w.Callers = distinct(w.Callers)
	const limit = 10
	if len(w.Reasons) > limit || len(w.Callers) > limit {
		n := min(len(w.Reasons), limit-1)
		summary := fmt.Sprintf("Omitted %d additional reasons and %d additional callers", len(w.Reasons)-n, max(0, len(w.Callers)-limit))
		w.Reasons = append(w.Reasons[:n], summary)
		w.Callers = w.Callers[:min(len(w.Callers), limit)]
	}
	return w.WatchResult
}

// Never forward raw diagnostics, messages, schema values or patch text.
// Use only engine codes, simple field identifiers and relative evidence.
var watchField = regexp.MustCompile(`^[A-Za-z0-9_.*\[\]-]{1,100}$`)

func watchReason(code, field, location string) string {
	if watchField.MatchString(field) {
		code += " " + field
	}
	if fs.ValidPath(location) && location != "." && !strings.ContainsAny(location, "?#@") && strings.IndexFunc(location, unicode.IsControl) < 0 {
		code += " at " + location
	}
	return briefText(code)
}

func (w *watchEvaluation) caller(name string) {
	if name != w.Watch.Service && watchLabel(name, 200) {
		w.Callers = append(w.Callers, name)
	}
}

func (w *watchEvaluation) contract(r *Report) {
	rule := w.Watch
	if rule.SpecPath == "" {
		return
	}
	for _, g := range r.SharedComponents {
		if _, ok := g.uses[rule.SpecPath][rule.Operation]; ok {
			w.gap("A shared OpenAPI file referenced by this operation changed. Bundle both revisions before comparing.")
		}
	}
	found := false
	for _, f := range r.Files {
		if f.beforeName != rule.SpecPath && f.Path != rule.SpecPath {
			continue
		}
		found = true
		if f.Error != "" || f.Diff == nil {
			w.gap("Cannot compare the watched contract")
			continue
		}
		matched := false
		for _, ch := range f.Diff.Changes {
			if rule.Mode == "breaking" && ch.Severity != domain.SeverityBreaking {
				continue
			}
			switch ch.Code {
			case "CONTRACT_ADDED", "CONTRACT_REMOVED", "GRPC_PACKAGE_CHANGED":
				// The entire file is new, gone, or served under new RPC paths.
			default:
				if ch.Operation != rule.Operation && !slices.Contains(ch.AffectedOperations, rule.Operation) &&
					!slices.ContainsFunc(ch.Locations, func(l domain.DiffLocation) bool { return l.Operation == rule.Operation }) {
					// Unused declarations can be added without changing any
					// existing operation. Unknown breaking scope needs review.
					if ch.Operation == "" && len(ch.AffectedOperations)+len(ch.Locations) == 0 && ch.Severity != domain.SeverityInfo {
						w.gap(ch.Code + " has unknown operation scope in the watched contract")
					}
					continue
				}
			}
			matched = true
			reason := watchReason(ch.Code, ch.FieldPath, f.Path)
			if ch.Severity == domain.SeverityBreaking {
				w.breaks = append(w.breaks, reason)
			} else {
				w.Reasons = append(w.Reasons, reason)
			}
		}
		if matched && w.baseEvidence {
			for _, d := range f.Callers {
				if d.Producer == rule.Service && d.OperationKey == rule.Operation {
					w.caller(d.Consumer)
				}
			}
		}
	}
	if !found && watchFileEdited(r, rule.SpecPath) {
		w.gap("Tracked contract edit could not be compared")
	}
}

func watchFileEdited(r *Report, file string) bool {
	return slices.ContainsFunc(r.edits, func(e gitEdit) bool { return e.oldName == file || e.name == file })
}

// Evidence locations refer to the base. The watch may have been created
// from the candidate, so also accept the exact rename recorded by Git.
func watchPathMatches(r *Report, file, watched string) bool {
	return file != "" && (file == watched || slices.ContainsFunc(r.edits, func(e gitEdit) bool {
		return e.oldName == file && e.name == watched
	}))
}

func (w *watchEvaluation) registrationMatches(r *Report, location string) bool {
	file, _ := routeLocation(location)
	return watchPathMatches(r, file, w.Watch.RegistrationFile)
}

func (w *watchEvaluation) registration(r *Report) {
	rule, scan := w.Watch, r.RouteScan
	if scan != nil && strings.HasPrefix(scan.Error, "git ls-files:") {
		// Hidden tracked changes can also omit spec edits from Git diff.
		w.gap("Cannot verify the tracked working tree")
	}
	if rule.RegistrationFile == "" {
		return
	}
	edited := watchFileEdited(r, rule.RegistrationFile)
	if rule.registrationAdded && rule.Mode != "breaking" {
		w.Reasons = append(w.Reasons, watchReason("REGISTRATION_ADDED", "", rule.RegistrationFile))
	} else if edited && rule.Mode == "source" {
		w.hints = append(w.hints, watchReason("REGISTRATION_FILE_EDITED", "", rule.RegistrationFile))
	}
	if scan == nil || scan.Error != "" {
		w.gap("Cannot compare HTTP registrations")
		return
	}
	if rule.registrationAdded && rule.Mode != "breaking" {
		for _, route := range scan.NewSDKRoutes {
			if route.Producer == rule.Service && route.Operation == rule.Operation && w.registrationMatches(r, route.Registration) {
				w.hints = append(w.hints, watchReason("NEW_SDK_ROUTE", "", requestLocation(route.Sites[0])))
			}
		}
		for _, call := range scan.NewCalls {
			if call.Producer == rule.Service && call.Operation == rule.Operation && w.registrationMatches(r, call.Registration) {
				w.hints = append(w.hints, watchReason("NEW_ROUTE_CALL", "", call.Call))
				w.caller(call.Consumer)
			}
		}
	}
	if !w.baseEvidence {
		return
	}
	key := cmp.Or(rule.registrationOperation, rule.Operation)
	for _, route := range scan.Removed {
		if route.ServiceName != rule.Service {
			continue
		}
		// With no authored spec the rule names the registration itself.
		// Its mounted path may differ from a newly matched operation.
		if rule.SpecPath != "" && route.Operation != "" {
			if route.Operation != rule.Operation || rule.registrationOperation != "" && route.Route != key {
				continue
			}
		} else if route.Route != key {
			continue
		}
		if !w.registrationMatches(r, route.Location) {
			continue
		}
		if route.SpecPath != "" && rule.SpecPath != "" && !watchPathMatches(r, route.SpecPath, rule.SpecPath) {
			continue
		}
		w.missing = true
		w.possibleMove = route.PossibleMove
		w.breaks = append(w.breaks, watchReason("REGISTRATION_MISSING", "", route.Location))
		for _, d := range route.Callers {
			if d.Producer == rule.Service {
				w.caller(d.Consumer)
			}
		}
	}
	if rule.Mode == "breaking" {
		return
	}
	for _, change := range scan.Branches {
		if change.ServiceName != rule.Service || change.Route != key || !w.registrationMatches(r, change.Location) ||
			change.SpecPath != "" && rule.SpecPath != "" && !watchPathMatches(r, change.SpecPath, rule.SpecPath) {
			continue
		}
		branch := change.After
		if branch == nil {
			branch = change.Before
		}
		code, _ := branchRule(change)
		w.hints = append(w.hints, watchReason(code, branch.Error, fmt.Sprintf("%s:%d", change.File, branch.Line)))
		for _, d := range change.Callers {
			w.caller(d.Consumer)
		}
	}
	for _, change := range scan.Responses {
		if change.ServiceName != rule.Service || change.Route != key || !w.registrationMatches(r, change.Location) {
			continue
		}
		if change.SpecPath != "" && rule.SpecPath != "" && !watchPathMatches(r, change.SpecPath, rule.SpecPath) {
			continue
		}
		if change.Unresolved {
			w.gap("Cannot trace the previously identified Go response keys")
			continue
		}
		for _, key := range change.ChangedTypes {
			w.hints = append(w.hints, watchReason("GO_RESPONSE_TYPE_CHANGED", key.Field, key.Target))
		}
		for _, key := range change.MadeOptional {
			w.hints = append(w.hints, watchReason("GO_RESPONSE_KEY_MADE_OPTIONAL", key.Field, key.Target))
		}
		for _, key := range change.Removed {
			w.hints = append(w.hints, watchReason("GO_RESPONSE_KEY_REMOVED", key.Field, key.Location))
		}
		for _, read := range change.NewReads {
			w.hints = append(w.hints, watchReason("GO_RESPONSE_READER_FIRST", read.Key.Field, read.Read.Location))
			w.caller(read.Consumer)
			if len(w.candidateReads) < 5 {
				w.candidateReads = append(w.candidateReads, read)
			} else {
				w.omittedReads++
			}
		}
		for _, d := range change.Callers {
			w.caller(d.Consumer)
		}
	}
	if scan.skippedCallers && edited && rule.SpecPath == "" {
		w.gap("Cannot check changes to caller lines alongside the registration file")
	}
	for _, route := range scan.editedCallers {
		if route.ServiceName != rule.Service || route.Route != key || !w.registrationMatches(r, route.Location) {
			continue
		}
		for _, d := range route.Callers {
			if d.Producer == rule.Service {
				w.hints = append(w.hints, watchReason("CALLER_AND_ROUTE_FILE_EDITED", "", d.Evidence))
				w.caller(d.Consumer)
			}
		}
	}
}

func (w *watchEvaluation) wire(r *Report) {
	rule, scan := w.Watch, r.WireScan
	if scan == nil {
		return // No tracked Go packages changed.
	}
	if scan.Error != "" || r.CallerScan != nil && r.CallerScan.Error != "" && scan.hasDecoders() {
		w.gap("Cannot verify Go JSON links to HTTP operations")
	}
	for _, issue := range scan.Issues {
		if slices.ContainsFunc(scan.codecLinks[wireGapID(issue)], func(link codecLink) bool { return link.matches(r, rule) }) {
			w.gap("A referenced Go type has custom encoding methods. Test the decoded values in both rollout orders")
			continue
		}
		dir := issue.Location
		if file, _ := routeLocation(dir); file != "" {
			dir = path.Dir(file)
		}
		if issue.Location == "." || strings.HasSuffix(rule.RegistrationFile, ".go") && dir == path.Dir(rule.RegistrationFile) {
			w.gap("Go JSON comparison incomplete for the registration package or its references")
		}
	}
	for _, group := range scan.Groups {
		for _, site := range group.Changes {
			for _, call := range site.Calls {
				if call.Producer != rule.Service || call.Operation == "" || call.Operation != rule.Operation && call.Operation != rule.registrationOperation {
					continue
				}
				if call.Registration != "" && rule.RegistrationFile != "" && !w.registrationMatches(r, call.Registration) {
					continue
				}
				// Only a decoder inside a verified handler can disambiguate
				// versions. A response link gets its registration by key alone.
				if rule.ambiguousWire && (call.Role != "handler" || call.Registration == "" || rule.RegistrationFile == "" || call.Operation != rule.registrationOperation) {
					w.gap("Cannot link a Go JSON decoder to one of several contracts for this operation")
					continue
				}
				code := "JSON_" + strings.ToUpper(group.Kind)
				if site.Candidate {
					code = "POSSIBLE_" + code
				}
				if call.Role == "handler" {
					code += " in handler decoder"
				} else if call.Role == "response" {
					code += " in response decoder"
				}
				w.hints = append(w.hints, watchReason(code, cmp.Or(group.Before, group.After, site.Field), call.Decode))
				if !rule.ambiguousWire {
					w.caller(call.Consumer)
				}
			}
		}
	}
}
