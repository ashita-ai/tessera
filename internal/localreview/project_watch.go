package localreview

import (
	"cmp"
	"context"
	"errors"
	"slices"
	"strings"

	"github.com/ashita-ai/tessera/internal/discovery"
	"github.com/ashita-ai/tessera/internal/mcp"
)

// A control is evidence about the comparison, never another subscription.
type AgentWatchReport struct {
	BaseCommit string              `json:"base_commit"`
	HeadCommit string              `json:"head_commit,omitempty"`
	Scope      string              `json:"scope"`
	Target     AgentWatchCheck     `json:"target"`
	Control    *AgentWatchCheck    `json:"control,omitempty"`
	WatchFile  WatchFile           `json:"watch_file"`
	Preview    []WatchNotification `json:"notification_preview"`
	NextAction string              `json:"next_action"`
}

type AgentWatchCheck struct {
	PossibleMove          *discovery.RouteMove        `json:"possible_move,omitempty"`
	OmittedCandidateReads int                         `json:"omitted_candidate_reads,omitempty"`
	CandidateReads        []discovery.NewResponseRead `json:"candidate_reads,omitempty"`
	Signal                string                      `json:"signal"`
	Operation             string                      `json:"operation"`
	Status                string                      `json:"status"`
	Reasons               []string                    `json:"reasons"`
	EvidenceFrom          string                      `json:"evidence_from"`
	Registration          string                      `json:"registration,omitempty"`
	SpecPath              string                      `json:"spec_path,omitempty"`
	Calls                 []AgentCall                 `json:"call_sites"`
	Omitted               int                         `json:"omitted_sites,omitempty"`
	Unknown               string                      `json:"unknown,omitempty"`
}

func (c AgentCall) readMatches(q impactQuery) bool {
	matches := func(read discovery.ResponseRead) bool {
		return read.Location != "" && (q.matches(read.Location) || q.matches(read.Body) || read.ClientCall != "" && q.matches(read.ClientCall))
	}
	return matches(c.Read) || slices.ContainsFunc(c.AdditionalReads, matches)
}

func (c AgentCall) requestMatches(q impactQuery) bool {
	if c.requestBody == nil || q.line == 0 {
		return false
	}
	file, _ := routeLocation(c.Location)
	return file == q.file && c.requestBody.MatchesLine(q.line)
}

func (c AgentCall) matches(q impactQuery) bool {
	kind, _ := c.queueMatch(q)
	return kind != "" || c.matchesSite(q) || c.requestMatches(q) || c.readMatches(q) || slices.ContainsFunc(c.ClientCalls, q.matches)
}

func (c AgentCall) matchesSite(q impactQuery) bool {
	file, line := routeLocation(c.Location)
	return q.file == file && (q.line == 0 || q.line == line || q.line == c.URLLine)
}

type AgentCall struct {
	URLLine            int                     `json:"url_line,omitempty"`
	Decoder            *discovery.QueueDecoder `json:"possible_decoder,omitempty"`
	requestBody        *discovery.RequestLiteral
	ClientCalls        []string                 `json:"client_calls,omitempty"`
	OmittedClientCalls int                      `json:"omitted_client_calls,omitempty"`
	AdditionalReads    []discovery.ResponseRead `json:"additional_reads,omitempty"`
	OmittedReads       int                      `json:"omitted_reads,omitempty"`
	Read               discovery.ResponseRead   `json:"possible_read,omitzero"`
	Provenance         string                   `json:"provenance,omitempty"`
	Consumer           string                   `json:"consumer"`
	Location           string                   `json:"location"`
}

func (p *Project) Watch(ctx context.Context, request mcp.WatchRequest) (any, error) {
	base, head, err := p.checkedComparison(ctx, request.Commit, request.ExpectedBase, false)
	if err != nil {
		return nil, err
	}
	if expected := request.ExpectedHead; expected != "" {
		if expected != "working_tree" && !reviewObjectID.MatchString(expected) {
			return nil, errors.New("expected_head requires a full Git commit SHA or working_tree")
		}
		if !strings.EqualFold(expected, cmp.Or(head, "working_tree")) {
			return nil, errors.New("expected_head mismatch. Check the selected commit or configured range and repeat the review")
		}
	}
	if request.Operation == request.ControlOperation {
		return nil, errors.New("control_operation must differ from operation")
	}
	if !contextName.MatchString(request.Service) || !watchDestination.MatchString(cmp.Or(request.Destination, "preview")) ||
		!safeContextHit(ContextHit{Producer: request.Service, Operation: request.Operation, Route: request.ControlOperation, SpecPath: request.SpecPath}) ||
		strings.ContainsAny(request.Operation+request.ControlOperation, "*") {
		return nil, errors.New("use exact producer and operation names from tessera_context and a lowercase destination name")
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	// Reuse both source indexes when checking multiple operations in the
	// same committed range. A review has no candidate index. The policy,
	// control, destination and preview are evaluated for every request.
	p.retainPair(base, head)
	report := p.pinnedWatch
	if report == nil || p.callers.commit != base {
		p.pinnedWatch = nil
		report, err = p.callers.watchComparison(ctx, p.dir, base, head)
		if err == nil && report.reusableForPages() && p.callers.commit == report.BaseCommit {
			p.pinnedWatch = report
		}
	}
	if err != nil || report.RouteScan == nil || report.RouteScan.Error != "" || p.callers.commit != report.BaseCommit {
		return nil, errors.New("could not verify tracked files. Check the Git comparison with tessera_review")
	}
	out := AgentWatchReport{BaseCommit: report.BaseCommit, HeadCommit: report.HeadCommit,
		Scope: "Static evidence only. Untracked files excluded. Preview only, no subscription or delivery."}
	rules := []OperationWatch{}
	checks := []*AgentWatchCheck{&out.Target}
	if request.ControlOperation != "" {
		out.Control = &AgentWatchCheck{}
		checks = append(checks, out.Control)
	}
	for i, check := range checks {
		op, file := request.Operation, request.SpecPath
		if i == 1 {
			op, file = request.ControlOperation, ""
		}
		rule := OperationWatch{Service: request.Service, Operation: op, Destination: cmp.Or(request.Destination, "preview"), Mode: cmp.Or(request.Mode, "any"), SpecPath: file}
		// A deletion must retain its original handler, even if the candidate
		// still publishes the same operation or has moved it to another file.
		idx := &p.callers
		check.Operation, check.EvidenceFrom = op, "base"
		var changedKeys []discovery.GoResponseKey
		if report.RouteScan != nil {
			for _, change := range report.RouteScan.Responses {
				if change.ServiceName == rule.Service && (change.Route == op || change.Operation == op) &&
					(rule.SpecPath == "" || rule.SpecPath == change.SpecPath) {
					changedKeys = append(changedKeys, change.Removed...)
					for _, key := range change.ChangedTypes {
						changedKeys = append(changedKeys, key.GoResponseKey)
					}
					for _, key := range change.MadeOptional {
						changedKeys = append(changedKeys, key.GoResponseKey)
					}
				}
			}
		}
		found, err := idx.resolveWatch(&rule, check, changedKeys)
		if err != nil {
			return nil, err
		}
		if !found {
			idx = report.candidate
			check.EvidenceFrom = "candidate"
			found, err = idx.resolveWatch(&rule, check, nil)
			if err != nil {
				return nil, err
			}
		}
		if !found {
			if i == 1 {
				return nil, errors.New("control_operation not found in either tracked revision. Choose a different operation on this provider with tessera_context")
			}
			return nil, errors.New("operation not found for this producer and spec in either tracked revision. Check tessera_context and stage new files")
		}
		if rule.Mode == "source" && rule.RegistrationFile == "" {
			return nil, errors.New("source mode requires a known registration file on every selected operation. Use any or breaking")
		}
		rules = append(rules, rule)
	}
	if _, err := validateWatches(rules); err != nil {
		return nil, err
	}
	preview := p.callers.watchResults(report, rules)
	for i, check := range checks {
		check.Status = preview.Results[i].Status
		check.Signal = preview.Results[i].Signal
		check.Reasons = preview.Results[i].Reasons
		check.PossibleMove = preview.Results[i].possibleMove
		check.CandidateReads = preview.Results[i].candidateReads
		check.OmittedCandidateReads = preview.Results[i].omittedReads
	}
	out.WatchFile = WatchFile{Version: 1, Watches: rules[:1]}
	preview.Results = preview.Results[:1]
	out.Preview = watchMessages(preview)
	out.NextAction = watchNextAction(out)
	return out, nil
}

func watchNextAction(report AgentWatchReport) string {
	switch {
	case report.Target.Status == "incomplete" || report.Control != nil && report.Control.Status == "incomplete":
		return "Resolve incomplete evidence with tessera_review before relying on this comparison."
	case report.Control != nil && report.Control.Status == "changed":
		return "The control also changed. Inspect shared schemas and registrations before narrowing the impact."
	case report.Target.Signal == "missing_registration" && report.Target.PossibleMove != nil:
		return routeMoveAction(report.Target.PossibleMove)
	case report.Target.Signal == "missing_registration":
		return "Confirm the route still resolves in the running service. Test a request from each known caller before removing it."
	case report.Target.Signal == "breaking_contract":
		return "Run the baseline callers against the candidate API. Inspect the exact incompatibility with tessera_review."
	case report.Target.Signal == "new_registration" && len(report.Target.Calls) > 0:
		return "Test the updated caller against the previous server. Verify a fallback or deploy the server first and check a rollback."
	case report.Target.Signal == "new_registration" && slices.ContainsFunc(report.Target.Reasons, func(s string) bool { return strings.HasPrefix(s, "NEW_SDK_ROUTE ") }):
		return "Test the updated SDK against the previous server. Confirm the destination and verify a fallback before enabling the method."
	case len(report.Target.CandidateReads) > 0:
		return "Run the updated client against the previous server. Verify its fallback for the added field and test a server rollback."
	case report.Target.Status == "unchanged":
		return "No matching signal under this policy. Check unmodeled behavior with a caller test before concluding compatibility."
	}
	reason := report.Target.Reasons[0]
	switch {
	case strings.HasPrefix(reason, "Possible queue payload change"), strings.HasPrefix(reason, "Queue value message type changed"):
		return "Check the generated bindings. Replay retained and candidate records with both decoder versions and assert the decoded values."
	case strings.HasPrefix(reason, "GO_RESPONSE_TYPE_CHANGED"):
		return "Test both rollout orders. Check for decoder errors and assert the decoded value even on HTTP 200."
	case strings.HasPrefix(reason, "GO_RESPONSE_KEY_MADE_OPTIONAL"):
		return "Test the previous client with a zero value and a nonzero value. Check whether the key disappears from the updated response."
	case strings.HasPrefix(reason, "GO_RESPONSE_KEY_REMOVED"):
		return "Test the previous client against the updated response. Check whether the missing key changes the decoded value."
	case strings.HasPrefix(reason, "CALLER_AND_ROUTE_FILE_EDITED"):
		return "Replay the caller against both handler versions. Check the returned data, including completeness across pages."
	case strings.Contains(reason, "JSON_"):
		return "Assert the decoded value with both reader and writer versions in each rollout order."
	case strings.HasPrefix(reason, "REGISTRATION_FILE_EDITED"):
		return "Inspect the registration diff. An unrelated edit to the same file can trigger this rule."
	default:
		return "Inspect the cited callers and test the changed operation against the candidate. Use tessera_review for wider impact."
	}
}

func (idx *reviewCallerIndex) resolveWatch(rule *OperationWatch, check *AgentWatchCheck, changedKeys []discovery.GoResponseKey) (bool, error) {
	key := reviewOperation{rule.Service, rule.Operation}
	if rule.SpecPath != "" && !slices.Contains(idx.operations[rule.SpecPath], key) {
		return false, nil
	}
	if rule.SpecPath == "" {
		if idx.owners[key] > 1 {
			return false, errors.New("multiple contracts expose this operation. Select the target spec_path from tessera_context or choose an unambiguous control")
		}
		for file, keys := range idx.operations {
			if slices.Contains(keys, key) {
				rule.SpecPath = file
				break
			}
		}
	}
	registration := idx.registrations[key.service][key.key]
	if rule.SpecPath != "" {
		registration = ""
		for _, m := range idx.matches {
			if m.ServiceName != key.service || m.Operation != key.key || m.SpecPath != rule.SpecPath {
				continue
			}
			if registration != "" && registration != m.Location {
				return false, errors.New("multiple registrations match this operation. Inspect each mount with tessera_context")
			}
			registration = m.Location
		}
	}
	if rule.SpecPath == "" && registration == "" {
		return false, nil
	}
	if !safeContextHit(ContextHit{Producer: rule.Service, Operation: rule.Operation, SpecPath: rule.SpecPath, Registration: registration}) {
		return false, errors.New("cannot expose the scanned file coordinates for this operation")
	}
	if registration != "" {
		rule.RegistrationFile, _ = routeLocation(registration)
		if rule.RegistrationFile == "" {
			return false, errors.New("cannot identify a unique registration file")
		}
	}
	check.SpecPath, check.Registration = rule.SpecPath, registration
	check.Calls = []AgentCall{}
	if idx.owners[key] > 1 {
		check.Unknown = "Multiple contracts share this operation. Source callers cannot be attributed to this interface."
		return true, nil
	}
	for _, dep := range idx.byOperation[key] {
		if dep.Consumer == "" || dep.Evidence == "" || !safeContextHit(ContextHit{Producer: key.service, Consumer: dep.Consumer, Call: dep.Evidence}) {
			continue
		}
		call := AgentCall{Consumer: dep.Consumer, Location: dep.Evidence}
		if dep.Source == "code:queue" {
			call.Decoder = decoderAt(idx.decoders[dep.Evidence])
		}
		if dep.Source == "code:http" {
			call.addClientCalls(idx.clientCalls[dep.Evidence])
			call.addReads(idx.sourceReads[dep.Evidence])
			call.focusReads(impactQuery{}, changedKeys)
		}
		check.Calls = append(check.Calls, call)
	}
	check.Calls = sampleCalls(check.Calls, impactQuery{})
	const limit = 5
	if len(check.Calls) > limit {
		check.Omitted = len(check.Calls) - limit
		check.Calls = check.Calls[:limit]
	}
	if len(check.Calls) == 0 {
		check.Unknown = "No static caller located. This does not establish that the operation is unused."
	}
	return true, nil
}

// Start with the requested location, then show a site from each consumer
// before repeats. A busy client should not crowd out a second service.
func sampleCalls(calls []AgentCall, q impactQuery) []AgentCall {
	slices.SortFunc(calls, func(a, b AgentCall) int {
		if q.file != "" && a.matches(q) != b.matches(q) {
			if a.matches(q) {
				return -1
			}
			return 1
		}
		return cmp.Or(strings.Compare(a.Consumer, b.Consumer), strings.Compare(a.Location, b.Location))
	})
	calls = slices.CompactFunc(calls, func(a, b AgentCall) bool { return a.Location == b.Location && a.Consumer == b.Consumer })
	result := make([]AgentCall, 0, len(calls))
	consumerFirst(calls, func(c AgentCall) string { return c.Consumer }, func(c AgentCall) { result = append(result, c) })
	return result
}
