package localreview

import (
	"cmp"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"regexp"
	"slices"
	"strings"
	"unicode/utf8"

	"github.com/ashita-ai/tessera/internal/discovery"
	"github.com/ashita-ai/tessera/internal/domain"
	"github.com/ashita-ai/tessera/internal/mcp"
	"github.com/ashita-ai/tessera/internal/wire"
)

// Gate failures and review priorities answer different questions. Always
// compute both over the full report before limiting the agent's context.
type BriefPage struct {
	historyCommit  string
	Limit, Offset  int
	ID             string
	ExpectedReview string
}

type Brief struct {
	page          BriefPage
	evidenceHash  *json.Encoder
	ReviewID      string             `json:"review_id,omitempty"`
	NextArguments *mcp.ReviewRequest `json:"next_arguments,omitempty"`
	Version       int                `json:"version"`
	Status        string             `json:"status"`
	Gate          string             `json:"gate"`
	Freeze        bool               `json:"freeze,omitempty"`
	GateReason    string             `json:"gate_reason,omitempty"`
	Base          string             `json:"base_commit"`
	Head          string             `json:"head_commit,omitempty"`
	Scope         string             `json:"scope"`
	Coverage      BriefCoverage      `json:"coverage"`
	Unknowns      []string           `json:"unknowns"`
	Findings      []BriefFinding     `json:"findings"`
	BreakingRules []BriefRule        `json:"breaking_rules,omitempty"`
	OtherRules    int                `json:"other_breaking_rules,omitempty"`
	Total         int                `json:"total_findings"`
	Omitted       int                `json:"omitted"`
	Next          int                `json:"next_offset,omitempty"`
	NextAction    string             `json:"next_action"`
}

// Counts describe the full comparison. The example points to the first
// ranked finding for a rule, even when it falls outside the requested page.
type BriefRule struct {
	Rule      string `json:"rule"`
	Count     int    `json:"count"`
	FindingID string `json:"finding_id"`
}

func (b *Brief) summarizeRules() {
	// Keep small reports and single-finding evidence requests compact.
	const maxRules = 5
	if b.page.ID != "" || b.Coverage.Breaking <= maxRules {
		return
	}
	byRule := make(map[string]int)
	for _, f := range b.Findings {
		if f.Kind != "breaking" || f.Rule == "" {
			continue
		}
		i, ok := byRule[f.Rule]
		if !ok {
			i = len(b.BreakingRules)
			byRule[f.Rule] = i
			b.BreakingRules = append(b.BreakingRules, BriefRule{Rule: f.Rule, FindingID: f.ID})
		}
		b.BreakingRules[i].Count++
	}
	slices.SortFunc(b.BreakingRules, func(a, z BriefRule) int {
		return cmp.Or(cmp.Compare(z.Count, a.Count), strings.Compare(a.Rule, z.Rule))
	})
	if len(b.BreakingRules) > maxRules {
		b.OtherRules = len(b.BreakingRules) - maxRules
		b.BreakingRules = b.BreakingRules[:maxRules]
	}
}

type BriefCoverage struct {
	NewSDKRoutes        int    `json:"new_sdk_routes,omitempty"`
	SQLFiles            int    `json:"sql_files,omitempty"`
	SQLChanges          int    `json:"sql_column_changes,omitempty"`
	SQLFindings         int    `json:"sql_advisories,omitempty"`
	SQLPartial          bool   `json:"sql_partial,omitempty"`
	ErrorBranches       int    `json:"go_error_branch_changes,omitempty"`
	HandlersCompared    int    `json:"go_handlers_compared,omitempty"`
	SharedComponents    int    `json:"shared_component_gaps,omitempty"`
	NewCalls            int    `json:"new_route_calls,omitempty"`
	NewReads            int    `json:"new_response_reads,omitempty"`
	ChangedTypes        int    `json:"changed_response_types,omitempty"`
	OptionalKeys        int    `json:"response_keys_made_optional,omitempty"`
	ResponsesCompared   int    `json:"response_maps_compared,omitempty"`
	ResponsesUnresolved int    `json:"response_maps_unresolved,omitempty"`
	RemovedKeys         int    `json:"removed_response_keys,omitempty"`
	TrackedEdits        bool   `json:"tracked_edits"`
	Contracts           int    `json:"contracts"`
	ContractsCompared   int    `json:"contracts_compared"`
	ContractsAdded      int    `json:"contracts_added,omitempty"`
	ContractsRemoved    int    `json:"contracts_removed,omitempty"`
	Breaking            int    `json:"breaking_changes"`
	Invalid             int    `json:"invalid_contracts"`
	GoPackages          int    `json:"go_packages"`
	Groups              int    `json:"go_json_groups"`
	WireGaps            int    `json:"go_json_gaps"`
	Routes              string `json:"route_check"`
	Missing             int    `json:"missing_registrations"`
	Callers             string `json:"caller_check"`
	ServerConsumers     string `json:"server_consumers,omitempty"`
}

// Coverage is always reported separately, even if the agent reads only
// one item. A skipped check should not bury a more specific test it can run.
const (
	declaredFieldBreak = iota
	knownCallerBreak
	unlinkedBreak
	invalidCandidate
	linkedOperation
	handlerMatch
	invalidBaseline
	codecMatch
	advisory
	unlinkedField
	skippedPackage
	routeEditHint
)

type BriefFinding struct {
	targetSDK      *SDKRequests
	baseSDK        *SDKRequests
	OtherOrderPath string   `json:"other_order_path,omitempty"`
	SQLDefinitions []string `json:"possible_sql_declarations,omitempty"`
	sql            *SQLFinding
	queueUses      map[reviewOperation]bool
	testLiteral    string
	enumStatus     string
	codecLinks     []codecLink
	goIssue        *wire.Issue
	PossibleMove   *discovery.RouteMove `json:"possible_move,omitempty"`
	Watch          *WatchArguments      `json:"watch_arguments,omitempty"`
	Reference      *ReferenceSites      `json:"unresolved_reference,omitempty"`
	Partial        *PartialReview       `json:"partial_review,omitempty"`
	FieldTest      *wire.Witness        `json:"field_test,omitempty"`
	priority       int
	ID             string          `json:"id"`
	Kind           string          `json:"kind"`
	Rule           string          `json:"rule"`
	Summary        string          `json:"summary"`
	Action         string          `json:"action"`
	Path           string          `json:"path,omitempty"`
	Operation      string          `json:"operation,omitempty"`
	Direction      string          `json:"direction,omitempty"`
	Field          string          `json:"field_path,omitempty"`
	Evidence       []BriefEvidence `json:"evidence,omitempty"`
	More           int             `json:"other_evidence,omitempty"`
}

// Target and CandidateRead refer to the candidate (including its deployment probes).
// Registration, call and decode locations refer to the base revision.
type BriefEvidence struct {
	Trigger       domain.ReleaseTrigger      `json:"review_trigger,omitempty"`
	InterfaceID   string                     `json:"interface_id,omitempty"`
	InterfaceName string                     `json:"interface_name,omitempty"`
	Embedded      *wire.EmbeddedTag          `json:"embedded,omitempty"`
	BaseType      string                     `json:"base_type,omitempty"`
	TargetType    string                     `json:"target_type,omitempty"`
	JSONKey       string                     `json:"json_key,omitempty"`
	Changed       bool                       `json:"changed,omitempty"`
	Ambiguous     bool                       `json:"ambiguous,omitempty"`
	CandidateCall *NewRouteCall              `json:"candidate_call,omitempty"`
	CandidateRead *discovery.NewResponseRead `json:"candidate_read,omitempty"`
	PossibleRead  discovery.ResponseRead     `json:"possible_read,omitzero"`
	FieldUsage    string                     `json:"field_usage,omitempty"`
	Declaration   string                     `json:"declaration,omitempty"`
	Provenance    string                     `json:"provenance,omitempty"`
	UsedFields    []string                   `json:"used_fields,omitempty"`
	ObservedCalls int64                      `json:"observed_calls,omitempty"`
	Kind          string                     `json:"kind"`
	Base          string                     `json:"base,omitempty"`
	Target        string                     `json:"target,omitempty"`
	Symbol        string                     `json:"symbol,omitempty"`
	Operation     string                     `json:"operation,omitempty"`
	Producer      string                     `json:"producer,omitempty"`
	Consumer      string                     `json:"consumer,omitempty"`
	Call          string                     `json:"call,omitempty"`
	Registration  string                     `json:"registration,omitempty"`
	Decode        string                     `json:"decode,omitempty"`
	Helper        string                     `json:"helper,omitempty"`
	StrictAt      string                     `json:"strict_at,omitempty"`
	Encode        string                     `json:"encode,omitempty"`
}

func briefText(s string) string {
	const limit = 220
	if len(s) <= limit {
		return s
	}
	end := limit
	for end > 0 && !utf8.RuneStart(s[end]) {
		end--
	}
	return s[:end] + "…"
}

func (b *Brief) evidence(f *BriefFinding, e BriefEvidence) {
	// Include rows beyond the preview without retaining them in memory.
	if b.evidenceHash != nil {
		_ = b.evidenceHash.Encode(e)
	}
	limit, offset := 3, 0
	if b.page.ID != "" {
		limit, offset = b.page.Limit, b.page.Offset
	}
	if f.More < offset || len(f.Evidence) >= limit {
		f.More++
		return
	}
	e.Base, e.Target, e.Symbol = briefText(e.Base), briefText(e.Target), briefText(e.Symbol)
	e.Operation, e.Producer, e.Consumer = briefText(e.Operation), briefText(e.Producer), briefText(e.Consumer)
	e.Call, e.Registration, e.Decode = briefText(e.Call), briefText(e.Registration), briefText(e.Decode)
	e.Encode = briefText(e.Encode)
	e.StrictAt, e.Helper = briefText(e.StrictAt), briefText(e.Helper)
	f.Evidence = append(f.Evidence, e)
}

// Show one example per consumer before repeating a consumer in the short
// preview. Keep the same order when paging through all the evidence.
func consumerFirst[T any](rows []T, name func(T) string, emit func(T)) {
	first := map[string]int{}
	for i, row := range rows {
		consumer := name(row)
		if _, seen := first[consumer]; !seen {
			first[consumer] = i
			emit(row)
		}
	}
	if len(first) < len(rows) {
		for i, row := range rows {
			if first[name(row)] != i {
				emit(row)
			}
		}
	}
}

func (b *Brief) routeCallers(f *BriefFinding, calls []domain.InferredDepInfo, registration string, reads map[string][]discovery.ResponseRead) {
	// Put a field-specific lead before other sites for that operation.
	// Keep the first lead stable when a caller requests another page.
	type site struct {
		call domain.InferredDepInfo
		read discovery.ResponseRead
	}
	var matched, other []site
	for _, d := range calls {
		before := len(matched)
		if f.Field != "" {
			for _, read := range reads[d.Evidence] {
				if read.Field == f.Field && safeResponseRead(read) {
					matched = append(matched, site{d, read})
				}
			}
		}
		if len(matched) == before {
			other = append(other, site{call: d})
		}
	}
	if len(matched) > 0 && f.Rule == "GO_RESPONSE_KEY_REMOVED" {
		f.Action = fmt.Sprintf("Test the base client at %s against the updated handler. Omit %q from a complete response and assert the result.", matched[0].read.Location, f.Field)
	}
	consumerFirst(append(matched, other...), func(s site) string { return s.call.Consumer }, func(s site) {
		d := s.call
		row := BriefEvidence{Kind: "caller", Provenance: ProvenanceLocalStatic, Operation: d.OperationKey, Consumer: d.Consumer, Producer: d.Producer, Call: d.Evidence, Registration: registration, PossibleRead: s.read}
		if f.Field != "" {
			row.FieldUsage = "unverified"
		}
		b.evidence(f, row)
	})
}

func (b *Brief) add(f BriefFinding, key ...string) {
	b.appendFinding(f, findingID(f.Kind, f.Rule, f.Path, f.Operation, key...))
}

func contractFindingID(path string, ch domain.DiffChange) string {
	return findingID(string(ch.Severity), ch.Code, path, ch.Operation, ch.Direction, ch.Path, ch.Message)
}

func findingID(kind, rule, path, operation string, key ...string) string {
	// Keep IDs stable across pages, independent of ranking and caller count.
	hash := sha256.New()
	for _, part := range append([]string{kind, rule, path, operation}, key...) {
		fmt.Fprintf(hash, "%d:%s", len(part), part)
	}
	return fmt.Sprintf("%x", hash.Sum(nil)[:10])
}

func (b *Brief) appendFinding(f BriefFinding, id string) {
	f.ID = id
	f.Summary, f.Action = briefText(f.Summary), briefText(f.Action)
	f.Path, f.Operation = briefText(f.Path), briefText(f.Operation)
	b.Findings = append(b.Findings, f)
}

// Never copy parser diagnostics into a brief. They can contain document
// contents, local paths and URLs. Retain only recognized phases and line numbers.
var duplicateLines = regexp.MustCompile(`(?m)^  line ([1-9][0-9]{0,8}): mapping key .* already defined at line ([1-9][0-9]{0,8})$`)

func invalidContract(file File) BriefFinding {
	f := BriefFinding{priority: invalidCandidate, Kind: "incomplete", Rule: "INVALID_CONTRACT", Path: file.Path,
		Action: "Validate the contract and its imports in both revisions. Re-run the comparison."}
	phase := "contract"
	msg := file.Error
	switch {
	case strings.HasPrefix(msg, "parse old "), strings.HasPrefix(msg, "compile old proto:"), strings.HasPrefix(msg, "baseline:"):
		phase = "baseline"
		f.priority = invalidBaseline
		f.Path = cmp.Or(file.beforeName, file.Path)
		f.Action = "Inspect the base commit and its imports. Use a valid baseline before judging the candidate."
	case strings.HasPrefix(msg, "parse new "), strings.HasPrefix(msg, "compile new proto:"):
		phase = "candidate"
		f.Action = "Validate the candidate and its imports, then repeat this comparison."
	}
	problem := "could not parse"
	switch {
	case strings.Contains(msg, "yaml: unmarshal errors:"):
		if lines := duplicateLines.FindStringSubmatch(msg); lines != nil {
			problem = fmt.Sprintf("duplicate key on lines %s and %s", lines[2], lines[1])
		}
	case strings.Contains(msg, "cannot resolve ") && strings.Contains(msg, "Bundle references into a single OpenAPI document"):
		problem = "unresolved OpenAPI reference"
	}
	if limits := file.emptyRange; limits != nil {
		if phase == "contract" {
			phase = "candidate"
		}
		keys := limits.Lower + " and " + limits.Upper
		if limits.Step {
			keys = limits.Lower + ", " + limits.Upper + " and multipleOf"
		}
		problem = "empty range for " + keys
		f.Action = fmt.Sprintf("Check %s in the %s. Choose a range that admits at least one value of the declared type, then repeat the comparison.", keys, phase)
	}
	if ref := file.Reference; ref != nil {
		f.Reference = ref
		phase = ref.Side
		problem = fmt.Sprintf("unresolved schema reference at line %d", ref.Lines[0])
		f.Action = fmt.Sprintf("Check the $ref at line %d of the %s against components.schemas. Restore the missing definition or repair the pointer, then repeat the comparison.", ref.Lines[0], ref.Side)
		if ref.sibling != "" {
			problem = fmt.Sprintf("sibling OpenAPI component at line %d", ref.Lines[0])
			f.Action = "Inspect the sibling $ref. Bundle each revision separately with its own dependencies and repeat the full comparison. Tessera did not follow the reference."
		}
	}
	f.Summary = fmt.Sprintf("Cannot compare %s · %s · %s", phase, problem, f.Path)
	if file.Partial != nil {
		f.Partial = file.Partial
		if file.Reference == nil {
			f.Action = "Resolve the duplicate paths and rerun the full comparison. Check existing clients for the possible changes below."
		}
	}
	return f
}

func evidenceRank(e BriefEvidence) int {
	if e.FieldUsage == "declared" {
		return 0
	}
	if e.Provenance == ProvenanceServerObserved || e.PossibleRead.Location != "" {
		return 1
	}
	return 2
}

// A call proves neither that the client reads a response property nor
// that it can tolerate its absence. Join positive, exact declarations only.
// Wildcards, projections of parent objects and stale field lists must never
// suppress a finding. The shared coordinator handles full projection checks.
func (b *Brief) contractEvidence(file File, ch domain.DiffChange, f *BriefFinding, linked map[string]bool) {
	type key struct{ consumer, producer, operation string }
	rows := map[key]BriefEvidence{}
	usage := ""
	if ch.Direction == "response" && ch.FieldPath != "" && ch.Path != ch.Operation {
		usage = "unverified"
	}
	add := func(d domain.InferredDepInfo, declared bool) {
		if ch.Code != "CONTRACT_REMOVED" && ch.Operation != d.OperationKey && !slices.Contains(ch.AffectedOperations, d.OperationKey) {
			return
		}
		k := key{d.Consumer, d.Producer, d.OperationKey}
		row := rows[k]
		if !declared && row.Kind == "caller" {
			if row.PossibleRead.Location != "" || file.possibleRead(d, ch).Location == "" {
				return
			}
		}
		row.Operation, row.Consumer, row.Producer = d.OperationKey, d.Consumer, d.Producer
		row.Provenance = ProvenanceLocalStatic
		if row.FieldUsage == "" {
			row.FieldUsage = usage
		}
		if declared {
			row.Kind, row.Declaration = "declaration", briefText(d.Evidence)
			if usage != "" && slices.Contains(d.UsedFields, ch.FieldPath) {
				row.FieldUsage = "declared"
			}
		} else {
			row.Kind, row.Call = "caller", d.Evidence
			row.PossibleRead = file.possibleRead(d, ch)
		}
		rows[k] = row
		linked[d.OperationKey] = true
	}
	for _, d := range file.declarations {
		add(d, true)
	}
	for _, d := range file.Callers {
		add(d, false)
	}

	// Server consumers stay separate from local static evidence and from each
	// other by provenance so agents can distinguish declared, observed and static signals.
	type serverKey struct {
		consumer, producer, operation, provenance, interfaceID, interfaceName string
		trigger                                                               domain.ReleaseTrigger
	}
	serverRows := map[serverKey]BriefEvidence{}
	targetOps := make([]string, 0, 1+len(ch.AffectedOperations))
	if ch.Operation != "" {
		targetOps = append(targetOps, ch.Operation)
	}
	for _, op := range ch.AffectedOperations {
		if op != "" && !slices.Contains(targetOps, op) {
			targetOps = append(targetOps, op)
		}
	}
	for _, sc := range file.ServerConsumers {
		var matchedOp string
		var declaredWildcard bool
		var unmatchedWildcard bool
		if ch.Code == "CONTRACT_REMOVED" {
			if sc.OperationKey == "*" {
				if sc.Provenance == ProvenanceServerDeclared {
					matchedOp = "*"
					declaredWildcard = true
				} else {
					unmatchedWildcard = true
				}
			} else {
				matchedOp = cmp.Or(sc.ContractOperationKey, sc.OperationKey)
			}
		} else {
			for _, op := range targetOps {
				ok, dw, uw := serverConsumerMatchesOp(sc, op)
				if ok {
					if dw {
						matchedOp = "*"
						declaredWildcard = true
					} else {
						matchedOp = op
						declaredWildcard = false
					}
					break
				}
				if uw {
					unmatchedWildcard = true
				}
			}
		}
		if unmatchedWildcard && matchedOp == "" {
			b.Unknowns = appendUnique(b.Unknowns, serverWildcardUnknownNote)
			continue
		}
		if matchedOp == "" {
			continue
		}
		sk := serverKey{sc.Consumer, sc.Producer, matchedOp, sc.Provenance, sc.InterfaceID, sc.InterfaceName, sc.Trigger}
		row := serverRows[sk]
		row.InterfaceID, row.InterfaceName, row.Trigger = sc.InterfaceID, sc.InterfaceName, sc.Trigger
		if sc.Provenance == ProvenanceServerDeclared {
			row.Kind = "declaration"
		} else {
			row.Kind = "caller"
		}
		row.Provenance = sc.Provenance
		row.Operation, row.Consumer, row.Producer = matchedOp, sc.Consumer, sc.Producer
		if sc.CallSite != "" && row.Call == "" {
			row.Call = sc.CallSite
		}
		if sc.Provenance == ProvenanceServerObserved && sc.CallCount > row.ObservedCalls {
			row.ObservedCalls = sc.CallCount
		}
		if row.FieldUsage == "" {
			row.FieldUsage = usage
		}
		if sc.Provenance == ProvenanceServerDeclared && len(sc.UsedFields) > 0 {
			row.UsedFields = slices.Clone(sc.UsedFields)
			// Positive used_fields match only for exact operation server_declared on response field removals.
			if !declaredWildcard && usage != "" && serverUsedFieldMatches(sc.UsedFields, ch.FieldPath) {
				row.FieldUsage = "declared"
			}
		}
		serverRows[sk] = row
		if matchedOp != "*" {
			linked[matchedOp] = true
		}
	}

	ordered := make([]BriefEvidence, 0, len(rows)+len(serverRows))
	for _, row := range rows {
		ordered = append(ordered, row)
	}
	for _, row := range serverRows {
		ordered = append(ordered, row)
	}
	if subscribers := file.subscribers[changedQueueMessage(ch)]; len(subscribers) > 0 {
		f.queueUses = map[reviewOperation]bool{}
		for _, sub := range subscribers {
			f.queueUses[reviewOperation{sub.Producer, sub.Operation}] = true
			file.queueRead(&sub, ch.FieldPath)
			ordered = append(ordered, sub)
		}
		b.Unknowns = appendUnique(b.Unknowns, queuePayloadNote)
	}
	slices.SortFunc(ordered, func(a, d BriefEvidence) int {
		return cmp.Or(
			cmp.Compare(evidenceRank(a), evidenceRank(d)),
			cmp.Compare(d.ObservedCalls, a.ObservedCalls),
			cmp.Compare(a.FieldUsage, d.FieldUsage),
			cmp.Compare(a.Operation, d.Operation),
			cmp.Compare(a.Consumer, d.Consumer),
			cmp.Compare(a.Producer, d.Producer),
			cmp.Compare(a.InterfaceID, d.InterfaceID), cmp.Compare(a.InterfaceName, d.InterfaceName),
			cmp.Compare(a.Provenance, d.Provenance), cmp.Compare(a.Trigger, d.Trigger), cmp.Compare(a.Call, d.Call),
		)
	})
	f.priority = unlinkedBreak
	consumerFirst(ordered, func(row BriefEvidence) string { return row.Consumer }, func(row BriefEvidence) {
		if row.FieldUsage == "declared" {
			f.priority = declaredFieldBreak
		} else if f.priority == unlinkedBreak {
			f.priority = knownCallerBreak
		}
		b.evidence(f, row)
	})
	// Show one lead per consumer first, then page through additional
	// request sites and readers. Only the lead carries any declaration.
	for _, d := range file.Callers {
		row, ok := rows[key{d.Consumer, d.Producer, d.OperationKey}]
		if !ok {
			continue
		}
		primary := row.Call == d.Evidence
		row.Call, row.Declaration, row.FieldUsage = d.Evidence, "", usage
		if !primary {
			row.PossibleRead = file.possibleRead(d, ch)
			b.evidence(f, row)
		}
		// possibleRead validates the operation, status and JSON path.
		if first := row.PossibleRead; first.Location != "" {
			for _, read := range file.reads[d.Evidence] {
				if read.Field == first.Field && read != first {
					row.PossibleRead = read
					b.evidence(f, row)
				}
			}
		}
	}
	if len(ordered) > 0 && ch.Code == "RESPONSE_FIELD_REMOVED" && ch.FieldPath != "" {
		if ordered[0].FieldUsage == "declared" && ordered[0].Provenance == ProvenanceServerDeclared {
			f.Action = fmt.Sprintf("Consumer %s declares usage of %q on the Tessera server. Coordinate migration or keep %q populated until %s updates.", ordered[0].Consumer, ch.FieldPath, ch.FieldPath, ordered[0].Consumer)
			return
		}
		if ordered[0].PossibleRead.Location != "" {
			f.Action = fmt.Sprintf("Omit %q from an otherwise complete response. Verify that %s handles the missing value before removing the field.", ch.FieldPath, ordered[0].Consumer)
			return
		}
		f.Action = fmt.Sprintf("Check whether %s reads %q. Test the consumer with a complete response missing that field and verify the result.", ordered[0].Consumer, ch.FieldPath)
	}
}

func (b *Brief) contracts(files []File) {
	for _, file := range files {
		if file.Error != "" {
			b.add(invalidContract(file))
			continue
		}
		if file.Diff == nil {
			continue
		}
		// reviewSpec reports additions and deletions as one file-level
		// change. Neither went through a two-revision engine comparison.
		changes := file.Diff.Changes
		switch {
		case len(changes) == 1 && changes[0].Code == "CONTRACT_ADDED":
			b.Coverage.ContractsAdded++
		case len(changes) == 1 && changes[0].Code == "CONTRACT_REMOVED":
			b.Coverage.ContractsRemoved++
		default:
			b.Coverage.ContractsCompared++
		}
		for _, ch := range file.Diff.Changes {
			linked := map[string]bool{}
			f := BriefFinding{Rule: ch.Code, Direction: ch.Direction, Field: briefText(ch.FieldPath), Path: file.Path, Operation: ch.Operation, Summary: ch.Message, Action: ch.Suggestion}
			if ch.Code == "RESPONSE_ENUM_VALUE_ADDED" && len(ch.NewValue) <= 128 {
				f.testLiteral = ch.NewValue
				if suffix, ok := strings.CutPrefix(ch.Path, ch.Operation+".response."); ok && ch.Direction == "response" && len(ch.AffectedOperations) <= 1 {
					if status, ok := strings.CutSuffix(suffix, ".body."+ch.FieldPath); ok && f.Field == ch.FieldPath {
						f.enumStatus = status
					}
				}
			}
			switch ch.Severity {
			case domain.SeverityBreaking:
				f.Kind = "breaking"
				f.Watch = file.watches[watchOperation(ch)]
				b.contractEvidence(file, ch, &f, linked)
				if test := boundaryTest(ch); test != "" {
					f.Action = test
				}
				if f.Action == "" {
					f.Action = "Keep the previous contract available until affected consumers have migrated."
				}
			case domain.SeverityWarning:
				f.Kind = "warning"
				f.priority = advisory
				if f.Action == "" {
					f.Action = "Check whether existing clients rely on this behavior."
				}
			default:
				continue
			}
			for _, op := range ch.AffectedOperations {
				if op != ch.Operation && !linked[op] {
					b.evidence(&f, BriefEvidence{Kind: "operation", Operation: op})
					linked[op] = true
				}
			}
			b.appendFinding(f, contractFindingID(file.Path, ch))
		}
	}
}

func wirePriority(s WireSite) int {
	for _, c := range s.Calls {
		if c.Role == "response" {
			return linkedOperation
		}
	}
	if len(s.Calls) > 0 {
		return handlerMatch
	}
	for _, u := range s.Uses {
		if u.Kind == "JSON encode" || u.Kind == "JSON decode" {
			return codecMatch
		}
	}
	return unlinkedField
}

func (b *Brief) wire(g WireGroup) {
	if len(g.Changes) == 0 {
		return
	}
	sites := slices.Clone(g.Changes)
	slices.SortStableFunc(sites, func(a, b WireSite) int { return cmp.Compare(wirePriority(a), wirePriority(b)) })
	first := sites[0]
	f := BriefFinding{priority: wirePriority(first), Kind: "go_json", Rule: "JSON_" + strings.ToUpper(g.Kind),
		Summary: fmt.Sprintf("JSON key %q is no longer exposed", g.Before),
		Action:  "Test a complete old payload with the new reader and the reverse. Assert the decoded value in both directions."}
	switch g.Kind {
	case "strict_addition":
		f.Summary = fmt.Sprintf("Older strict Go reader can reject new JSON key %q", g.After)
		f.Action = "Send a full candidate payload with this key present to the baseline decoder. Check the error path and update readers before writers."
	case "renamed":
		label := "JSON key renamed"
		if g.Candidate {
			label = "Possible JSON key rename"
		}
		f.Summary = fmt.Sprintf("%s %q → %q", label, g.Before, g.After)
	case "shape_changed":
		f.Summary = fmt.Sprintf("JSON type for %q changed from %s to %s", g.Before, first.BeforeShape, first.AfterShape)
	}
	if g.Example != nil && len(g.Example.Payload) <= 220 {
		f.FieldTest = g.Example
		if g.Example.Direction == "new_to_old" && g.Kind != "strict_addition" {
			f.Action = "Test a complete message from the new writer against an old reader before switching writers."
		}
	}
	if g.Kind == "shape_changed" && strings.HasPrefix(first.AfterShape, "array[") {
		f.Action = "Send more elements than the new array holds. Check the final length and values even when decoding succeeds."
	}
	if f.priority == handlerMatch {
		f.Action = "Verify the handler decodes the request body. " + f.Action
	}
	// Prefer complete cross-service paths. Every other codec location
	// remains reachable by paging the same finding.
	field := func(s WireSite) BriefEvidence {
		return BriefEvidence{Kind: "field", Symbol: s.Package + "." + s.Type + "." + s.Field, Base: s.PreviousLocation, Target: s.Location}
	}
	for _, s := range sites {
		for _, c := range s.Calls {
			e := field(s)
			e.Kind, e.Operation, e.Consumer, e.Producer = c.Role, c.Operation, c.Consumer, c.Producer
			e.Call, e.Registration, e.Decode = c.Call, c.Registration, c.Decode
			e.StrictAt, e.Helper = c.StrictAt, c.Helper
			b.evidence(&f, e)
		}
	}
	for _, s := range sites {
		seen := map[[2]string]bool{}
		for _, c := range s.Calls {
			seen[[2]string{"JSON decode", c.Decode}] = true
		}
		for _, u := range s.Uses {
			k := [2]string{u.Kind, u.Location}
			if seen[k] {
				continue
			}
			e := field(s)
			switch u.Kind {
			case "JSON decode":
				e.Kind, e.Decode, e.StrictAt, e.Helper = "decode", u.Location, u.StrictAt, u.Helper
			case "JSON encode":
				e.Kind, e.Encode = "encode", u.Location
			default:
				continue
			}
			seen[k] = true
			b.evidence(&f, e)
		}
		if len(seen) == 0 {
			b.evidence(&f, field(s))
		}
	}
	b.appendFinding(f, g.findingID())
}

// History compares declarations before tracing decoders. Hash the first
// declaration in source order, independent of the order of caller evidence.
func (g WireGroup) findingID() string {
	first := g.Changes[0]
	return findingID("go_json", "JSON_"+strings.ToUpper(g.Kind), "", "", g.Before, g.After, first.BeforeShape, first.AfterShape)
}

func wireGapID(issue wire.Issue) string {
	return findingID("incomplete", "GO_JSON_GAP", issue.Location, "", issue.Message)
}

func (b *Brief) wireScan(r *Report) {
	c := &b.Coverage
	if w := r.WireScan; w != nil {
		c.GoPackages, c.Groups, c.WireGaps = w.Packages, len(w.Groups), len(w.Issues)
		if w.Error != "" {
			c.WireGaps++
		}
		for _, issue := range w.Issues {
			f := BriefFinding{priority: skippedPackage, Kind: "incomplete", Rule: "GO_JSON_GAP", Path: issue.Location, Summary: issue.Message, Action: "Inspect this Go package manually before relying on its JSON compatibility."}
			if len(issue.Codecs) > 0 {
				f.goIssue = &issue
				f.Action = "Inspect the custom encoding methods. Send full requests in both rollout orders and assert decoded values, including missing and null fields."
				for _, method := range issue.Codecs {
					b.evidence(&f, BriefEvidence{Kind: "custom_codec", Symbol: method.Method, Base: method.Base, Target: method.Target, Changed: method.Changed, Ambiguous: method.Ambiguous})
				}
				f.codecLinks = w.codecLinks[wireGapID(issue)]
				if len(f.codecLinks) == 1 {
					f.Watch = &f.codecLinks[0].watch
				}
				for _, link := range f.codecLinks {
					b.evidence(&f, BriefEvidence{Kind: "type_reference", Provenance: ProvenanceLocalStatic, Producer: link.watch.Service, Operation: link.watch.Operation, Target: link.registration})
				}
			}
			if len(issue.RemovedTags) > 0 {
				f.goIssue = &issue
				f.Action = "Check whether embedded fields or encoding methods still supply these keys. Test both rollout orders and assert decoded values."
				for _, tag := range issue.RemovedTags {
					if tag.Embedded != nil {
						f.Action = "A matching tag exists on an embedded type. Check promotion, collisions and nil pointers. Verify the decoded value with both reader and writer versions."
					}
					b.evidence(&f, BriefEvidence{Kind: "removed_json_tag", Provenance: ProvenanceLocalStatic, Base: tag.Base, Symbol: tag.Symbol, JSONKey: briefText(tag.Key), FieldUsage: "unverified", Embedded: tag.Embedded})
				}
			}
			b.appendFinding(f, wireGapID(issue))
		}
		for _, g := range w.Groups {
			b.wire(g)
		}
	}
	if c.WireGaps > 0 {
		b.Unknowns = append(b.Unknowns, "Go JSON review has gaps. Inspect affected packages manually.")
	}
}

func (b *Brief) callerCoverage(r *Report) {
	c := &b.Coverage
	c.Callers = "not_applicable"
	if r.Breaking > 0 || r.WireScan.hasDecoders() {
		c.Callers = "not_requested"
	}
	if s := r.CallerScan; s != nil {
		c.Callers = "base_revision"
		for _, file := range r.Files {
			if file.callerIncomplete {
				c.Callers = "partial"
				b.Unknowns = append(b.Unknowns, "Could not map every affected contract to a unique set of base operations.")
				break
			}
		}
		if s.Error != "" {
			c.Callers = "failed"
			b.Unknowns = append(b.Unknowns, "Caller lookup failed. Inspect consumers manually.")
		}
	}
}

func registrationFindingID(route discovery.RouteRemoval) string {
	return findingID("http_route", "REGISTRATION_MISSING", route.Location, route.Route, route.ServiceName)
}

func (b *Brief) responseMap(change discovery.ResponseMapChange, watch *WatchArguments) {
	evidence := BriefEvidence{Kind: "encode", Provenance: ProvenanceLocalStatic, Producer: change.ServiceName,
		Operation: change.Route, Registration: change.Location, Base: change.Base, Target: change.Target}
	if change.Unresolved {
		b.Coverage.ResponsesUnresolved++
		f := BriefFinding{priority: skippedPackage, Kind: "incomplete", Rule: "GO_RESPONSE_MAP_UNRESOLVED",
			Path: change.Base, Operation: change.Route, Direction: "response", Watch: watch,
			Summary: "The previous Go response map could not be traced in the updated handler.",
			Action:  "Compare complete responses from both handler versions. A missing source match cannot establish key loss."}
		if change.BaseDeclared {
			f.Rule = "GO_RESPONSE_TYPE_UNRESOLVED"
			f.Summary = "The previous Go response type could not be traced in the updated handler."
		}
		b.evidence(&f, evidence)
		b.routeCallers(&f, change.Callers, change.Location, change.PossibleReads)
		b.add(f, change.ServiceName)
		return
	}
	b.Coverage.ChangedTypes += len(change.ChangedTypes)
	for _, key := range change.ChangedTypes {
		f := BriefFinding{priority: advisory, Kind: "http_route", Rule: "GO_RESPONSE_TYPE_CHANGED",
			Path: key.Location, Operation: change.Route, Field: key.Field, Direction: "response", Watch: watch,
			Summary: fmt.Sprintf("Go response for %s changed %q from %s to %s", change.Route, key.Field, key.JSONType, key.TargetType),
			Action:  fmt.Sprintf("Test both rollout orders. Assert the decoded value of %q and check for a decoder error even on HTTP 200.", key.Field)}
		e := evidence
		e.Base, e.Target, e.Encode = key.Location, key.Target, key.Encode
		e.BaseType, e.TargetType = key.JSONType, key.TargetType
		b.evidence(&f, e)
		b.routeCallers(&f, change.Callers, change.Location, change.PossibleReads)
		b.add(f, change.ServiceName, key.Field, key.JSONType, key.TargetType)
	}
	b.Coverage.OptionalKeys += len(change.MadeOptional)
	for _, key := range change.MadeOptional {
		f := BriefFinding{priority: advisory, Kind: "http_route", Rule: "GO_RESPONSE_KEY_MADE_OPTIONAL",
			Path: key.Location, Operation: change.Route, Field: key.Field, Direction: "response", Watch: watch,
			Summary: fmt.Sprintf("Go response for %s can now omit %q", change.Route, key.Field),
			Action:  fmt.Sprintf("Send responses with zero and nonzero values of %q. Assert what the base client receives when the key is absent.", key.Field)}
		e := evidence
		e.Base, e.Target, e.Encode = key.Location, key.Target, key.Encode
		b.evidence(&f, e)
		b.routeCallers(&f, change.Callers, change.Location, change.PossibleReads)
		b.add(f, change.ServiceName, key.Field)
	}
	b.Coverage.RemovedKeys += len(change.Removed)
	for _, key := range change.Removed {
		f := BriefFinding{priority: advisory, Kind: "http_route", Rule: "GO_RESPONSE_KEY_REMOVED",
			Path: key.Location, Operation: change.Route, Field: key.Field, Direction: "response", Watch: watch,
			Summary: fmt.Sprintf("Go response map for %s no longer includes %q", change.Route, key.Field),
			Action:  fmt.Sprintf("Run the old client against the updated handler. Check whether it reads %q and assert the value it receives.", key.Field)}
		if key.Declared {
			f.Summary = fmt.Sprintf("Go response for %s no longer declares %q", change.Route, key.Field)
		}
		evidence.Base, evidence.Encode = key.Location, key.Encode
		b.evidence(&f, evidence)
		b.routeCallers(&f, change.Callers, change.Location, change.PossibleReads)
		b.add(f, change.ServiceName, key.Field)
	}
	b.Coverage.NewReads += len(change.NewReads)
	for _, read := range change.NewReads {
		f := BriefFinding{priority: advisory, Kind: "http_route", Rule: "GO_RESPONSE_READER_FIRST",
			Path: read.Read.Location, Operation: change.Route, Field: read.Key.Field, Direction: "response", Watch: watch,
			Summary: fmt.Sprintf("The updated %s client may read %q before %s serves it", read.Consumer, read.Key.Field, change.ServiceName),
			Action:  fmt.Sprintf("Run the updated client against the base response without %q. Verify its fallback or deploy the provider first. Test rollback too.", read.Key.Field)}
		b.evidence(&f, BriefEvidence{Kind: "candidate_read", Provenance: ProvenanceLocalStatic, FieldUsage: "unverified",
			Producer: change.ServiceName, Consumer: read.Consumer, Operation: change.Route, Registration: change.Location,
			Base: change.Base, Target: read.Key.Location, CandidateRead: &read})
		b.add(f, change.ServiceName, read.Consumer, read.Key.Field)
	}
}

func (b *Brief) routes(r *Report) {
	c := &b.Coverage
	c.Routes = "not_requested"
	if r.freeze && r.RouteScan == nil {
		c.Routes = "failed"
		b.Unknowns = append(b.Unknowns, "The required HTTP route comparison did not run.")
	}
	if s := r.RouteScan; s != nil {
		c.Routes = "compared"
		if len(r.edits) == 0 {
			c.Routes = "no_edits"
		}
		if s.Error != "" {
			c.Routes = "failed"
			if strings.HasPrefix(s.Error, "review snapshot exceeds") {
				b.Unknowns = append(b.Unknowns, "Git snapshot exceeds the review size limit. Retry on a smaller directory and check dependencies outside it separately.")
			} else if r.freeze && strings.HasPrefix(s.Error, "git ls-files: Git marks ") {
				b.Unknowns = append(b.Unknowns, "Git may hide tracked changes. Check a complete working tree without skip-worktree or assume-unchanged entries, or compare commits with --head.")
			} else {
				b.Unknowns = append(b.Unknowns, "HTTP route comparison failed. Check the registrations manually.")
			}
		}
		c.Missing = len(s.Removed)
		c.ResponsesCompared = s.ResponsesCompared
		c.ErrorBranches = len(s.Branches)
		c.HandlersCompared = s.HandlersCompared
		if s.BranchesSkipped {
			b.Unknowns = appendUnique(b.Unknowns, "Some Go handler error branches could not be checked or displayed.")
		}
		for _, change := range s.Branches {
			b.errorBranch(change, s.watches[reviewOperation{change.ServiceName, change.Route}])
		}
		if (c.Missing > 0 || len(s.Responses) > 0 || c.ErrorBranches > 0) && c.Callers == "not_applicable" {
			c.Callers = "base_revision"
		}
		for _, change := range s.Responses {
			b.responseMap(change, s.watches[reviewOperation{change.ServiceName, change.Route}])
		}
		for _, route := range s.Removed {
			f := BriefFinding{priority: advisory, Kind: "http_route", Rule: "REGISTRATION_MISSING", Path: route.Location, Operation: route.Route, Summary: "Registration missing from tracked source for " + route.ServiceName + " · " + route.Route,
				Action: "Check for a moved or dynamic registration. Verify that existing callers can still reach the service."}
			if route.PossibleMove != nil {
				f.PossibleMove = route.PossibleMove
				f.Action = routeMoveAction(route.PossibleMove)
			}
			f.Watch = s.watches[reviewOperation{route.ServiceName, route.Route}]
			var serverRows []BriefEvidence
			for _, sc := range s.serverConsumers[reviewOperation{route.ServiceName, route.Route}] {
				ok, dw, uw := serverConsumerMatchesOp(sc, route.Route)
				matchedOp := route.Route
				if !ok && route.Operation != "" && route.Operation != route.Route {
					ok2, dw2, uw2 := serverConsumerMatchesOp(sc, route.Operation)
					if ok2 {
						ok, dw = true, dw2
						matchedOp = route.Operation
					} else if uw2 {
						uw = true
					}
				}
				if !ok {
					if uw {
						b.Unknowns = appendUnique(b.Unknowns, serverWildcardUnknownNote)
					}
					continue
				}
				if dw {
					matchedOp = "*"
				}
				kind := "caller"
				if sc.Provenance == ProvenanceServerDeclared {
					kind = "declaration"
				}
				ev := BriefEvidence{
					Kind:       kind,
					Provenance: sc.Provenance,
					Operation:  matchedOp,
					Consumer:   sc.Consumer,
					Producer:   sc.Producer,
					Call:       sc.CallSite,
				}
				if sc.Provenance == ProvenanceServerObserved && sc.CallCount > 0 {
					ev.ObservedCalls = sc.CallCount
				}
				serverRows = append(serverRows, ev)
			}
			slices.SortFunc(serverRows, func(a, d BriefEvidence) int {
				return cmp.Or(
					cmp.Compare(evidenceRank(a), evidenceRank(d)),
					cmp.Compare(d.ObservedCalls, a.ObservedCalls),
					cmp.Compare(a.Consumer, d.Consumer),
					cmp.Compare(a.Provenance, d.Provenance),
				)
			})
			if len(route.Probes)+len(route.Callers)+len(serverRows) > 0 {
				f.priority = linkedOperation
			}
			for _, p := range route.Probes {
				b.evidence(&f, BriefEvidence{Kind: p.Kind, Target: p.Location, Symbol: cmp.Or(p.Workload, p.Chart)})
			}
			b.routeCallers(&f, route.Callers, "", nil)
			consumerFirst(serverRows, func(row BriefEvidence) string { return row.Consumer }, func(row BriefEvidence) {
				b.evidence(&f, row)
			})
			if route.Guidance != "" {
				f.Action = route.Guidance
				if route.PossibleMove != nil {
					f.Action += " " + routeMoveAction(route.PossibleMove)
				}
			}
			if len(route.TestReferences) > 0 {
				for _, site := range route.TestReferences {
					b.evidence(&f, BriefEvidence{Kind: "test_reference", Target: site})
				}
				f.Action += " Inspect changed tests for the same method and path to verify service and intent."
			}
			f.baseSDK = appendRequests(nil, route.ServiceName, route.SDKRequests)
			if f.baseSDK != nil {
				for _, site := range f.baseSDK.Sites {
					b.evidence(&f, BriefEvidence{Kind: "possible_sdk_request", Base: requestLocation(site), Symbol: site.Name})
				}
				f.Action += " Replay the base SDK against both servers. Check the destination, usage and decoded result."
			}
			b.appendFinding(f, registrationFindingID(route))
		}
		if s.skippedNewCalls {
			b.Unknowns = appendUnique(b.Unknowns, "Could not verify caller and registration lines for new routes. Check client-first deployments manually.")
		}
		c.NewSDKRoutes = len(s.NewSDKRoutes)
		for _, route := range s.NewSDKRoutes {
			b.newSDKRoute(route)
		}
		c.NewCalls = len(s.NewCalls)
		for _, call := range s.NewCalls {
			b.newRouteCall(call)
		}
		if s.skippedCallers {
			b.Unknowns = append(b.Unknowns, "Could not check which base caller lines changed alongside route files. This optional check does not affect the freeze gate.")
		}
		if len(s.editedCallers) > 0 && c.Callers == "not_applicable" {
			c.Callers = "base_revision"
		}
		for _, route := range s.editedCallers {
			f := BriefFinding{priority: routeEditHint, Kind: "http_route", Rule: "CALLER_AND_ROUTE_FILE_EDITED", Path: route.Location, Operation: route.Route,
				Summary: "A caller line changed or was deleted and the file containing the base route registration changed. No base spec matched this route.",
				Action:  "Test the old caller against the updated service. A registration still appears in source. File edits alone do not establish a change in handler behavior."}
			b.routeCallers(&f, route.Callers, route.Location, nil)
			b.add(f, route.ServiceName)
		}
	}
}

func (r *Report) fullBrief(page BriefPage, failWire bool) (Brief, bool) {
	b := Brief{page: page, Version: 1, Base: r.BaseCommit, Head: r.HeadCommit, Scope: "tracked working tree (excludes untracked files)", Gate: "pass", Freeze: r.freeze, Findings: []BriefFinding{},
		Unknowns: []string{"Static evidence only. External callers, deployed versions and live usage are unknown."}}
	if r.HeadCommit != "" {
		b.Scope = "committed files only"
	}
	h := sha256.New()
	b.evidenceHash = json.NewEncoder(h)
	if err := r.GateError(failWire); err != nil {
		b.Gate = "fail"
		b.GateReason = err.Error()
	}
	c := &b.Coverage
	c.TrackedEdits, c.Contracts, c.Breaking, c.Invalid = len(r.edits) > 0, len(r.Files), r.Breaking, r.Invalid
	b.contracts(r.Files)
	c.SharedComponents = len(r.SharedComponents)
	for _, gap := range r.SharedComponents {
		b.add(BriefFinding{priority: invalidCandidate, Kind: "incomplete", Rule: "SHARED_COMPONENT_CHANGED", Path: gap.Path,
			Summary: gap.summary(), Action: "Trace the edited definition with tessera_impact. Bundle both revisions with their own dependencies and compare the referring contracts."})
	}
	if c.Invalid > 0 {
		for _, f := range b.Findings {
			if f.Rule == "INVALID_CONTRACT" {
				b.Unknowns = append(b.Unknowns, f.Summary)
				break
			}
		}
	}
	b.wireScan(r)
	b.sqlReview(r.SQL)
	b.callerCoverage(r)
	b.routes(r)
	if s := r.ServerScan; s != nil {
		c.ServerConsumers = s.Status
		if s.Status == "ok" && s.ProducersMatched > 0 && len(b.Unknowns) > 0 {
			b.Unknowns[0] = "Local static evidence enriched with read-only Tessera server dependencies. Unregistered services, uninstrumented traffic and undeclared field reads may still be missing."
		}
		for _, g := range s.Gaps {
			b.Unknowns = appendUnique(b.Unknowns, g)
		}
	}
	incomplete := c.SharedComponents+c.Invalid+c.WireGaps+c.ResponsesUnresolved > 0 || c.Callers == "failed" || c.Callers == "partial" || c.Routes == "failed"
	slices.SortStableFunc(b.Findings, func(a, d BriefFinding) int { return cmp.Compare(a.priority, d.priority) })
	b.Total = len(b.Findings)
	b.summarizeRules()
	switch {
	case r.Breaking > 0:
		b.Status = "breaking"
	case incomplete:
		b.Status = "incomplete"
	case b.Total > 0:
		b.Status = "needs_review"
	default:
		b.Status = "no_findings"
	}
	// A finding ID intentionally survives caller edits. Pagination needs
	// a separate identity for the entire ranked comparison, including
	// evidence, partial hints and the gate, independent of page selection.
	b.hashReview()
	b.ReviewID = fmt.Sprintf("%x", h.Sum(nil)[:16])
	return b, incomplete
}

func (b *Brief) hashReview() {
	enc := b.evidenceHash
	b.evidenceHash = nil
	header := *b
	header.Findings, header.BreakingRules, header.OtherRules = nil, nil, 0
	_ = enc.Encode(header)
	for _, f := range b.Findings {
		// Evidence has already been streamed in full. Keep its count
		// to distinguish different groupings of the same ordered rows.
		f.More += len(f.Evidence)
		f.Evidence = nil
		_ = enc.Encode(f)
		if f.Reference != nil && f.Reference.sibling != "" {
			// A pointer edit can split a repair group without moving a line.
			_ = enc.Encode(f.Reference.sibling)
		}
		if f.Partial != nil {
			_ = enc.Encode(f.Partial.all)
		}
	}
}

func (r *Report) Brief(page BriefPage, failWire bool) (Brief, error) {
	b, incomplete := r.fullBrief(page, failWire)
	if page.ExpectedReview != "" && b.ReviewID != page.ExpectedReview {
		return Brief{}, fmt.Errorf("expected_review mismatch. The comparison, gate or evidence changed. Restart at offset zero without expected_review and discard earlier pages")
	}
	if page.ID != "" {
		i := slices.IndexFunc(b.Findings, func(f BriefFinding) bool { return f.ID == page.ID })
		if i < 0 {
			return Brief{}, fmt.Errorf("finding missing from this comparison. Refresh the review and use a current finding ID")
		}
		f := b.Findings[i]
		if f.Partial != nil {
			f.Partial = f.Partial.page(page.Limit, page.Offset)
			b.Next = f.Partial.Next
		} else if f.More > page.Offset {
			b.Next = page.Offset + len(f.Evidence)
		}
		b.Findings = []BriefFinding{f}
	} else {
		b.Findings, b.Next = reviewPage(b.Findings, page.Limit, page.Offset)
	}
	switch {
	case len(b.Findings) > 0:
		b.NextAction = b.Findings[0].Action
	case b.Total > 0:
		b.NextAction = "The requested page has no findings. Retry from offset zero."
	case incomplete:
		b.NextAction = "Resolve the coverage gaps before relying on this review."
	case !b.Coverage.TrackedEdits && r.HeadCommit == "":
		b.NextAction = "Stage new files for review, or inspect recent Git history for a committed change."
	case b.Coverage.ContractsAdded > 0 && b.Coverage.ContractsCompared == 0:
		b.NextAction = "Only new contracts were validated. Check for an existing deployed version before assuming this is a first release."
	case b.Coverage.TrackedEdits && b.Coverage.Contracts == 0:
		b.NextAction = "No API contracts were compared. If behavior changed, check the specification and test existing clients."
	default:
		b.NextAction = "Run the affected integration tests. Dynamic behavior and unobserved consumers can still break."
	}
	scopeFindingWatches(b.Findings, b.Base, b.Head, page.historyCommit)
	b.Omitted = b.Total - len(b.Findings)
	return b, nil
}
