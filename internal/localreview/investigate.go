package localreview

import (
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strings"
	"unicode"

	"github.com/ashita-ai/tessera/internal/discovery"
	"github.com/ashita-ai/tessera/internal/mcp"
)

// A plan is a pre-edit investigation. It must not predict a gate or convert
// a caller, SDK method or test name into evidence of a specific field read.
type ChangePlan struct {
	SearchKey  string       `json:"search_key,omitempty"`
	ID         string       `json:"plan_id"`
	Base       string       `json:"base_commit,omitempty"`
	Head       string       `json:"head_commit,omitempty"`
	Scope      string       `json:"scope"`
	Change     string       `json:"change"`
	Status     string       `json:"status"`
	Matches    int          `json:"total_matches"`
	Choices    []PlanChoice `json:"choices,omitempty"`
	Target     *PlanTarget  `json:"target,omitempty"`
	NextOffset int          `json:"next_offset,omitempty"`
	Unknowns   []string     `json:"unknowns"`
	Next       string       `json:"next_action"`
}

type PlanChoice struct {
	Evidence     []string               `json:"field_evidence,omitempty"`
	Service      string                 `json:"service"`
	Operation    string                 `json:"operation"`
	Contract     string                 `json:"contract_state"`
	Registration string                 `json:"registration,omitempty"`
	Handler      *discovery.HandlerSpan `json:"handler,omitempty"`
	Declaration  string                 `json:"declaration,omitempty"`
	Issue        *DocumentIssue         `json:"document_issue,omitempty"`
	PathChecks   int                    `json:"path_checks,omitempty"`
	CheckedPath  string                 `json:"checked_path,omitempty"`
	CheckSite    string                 `json:"check_location,omitempty"`
}

type PlanTarget struct {
	*PlanReview
	PayloadField   *discovery.QueueField   `json:"payload_field,omitempty"`
	MessageReaders *int                    `json:"consumers_with_possible_read,omitempty"`
	Payload        *discovery.QueuePayload `json:"queue_payload,omitempty"`
	PlanChoice
	*PlanCallers
	History            *PlanHistory              `json:"history,omitempty"`
	Field              *PlanField                `json:"field,omitempty"`
	ServerStatus       *ServerLookupStatus       `json:"server_status,omitempty"`
	ServerConsumers    []ServerConsumer          `json:"server_consumers,omitempty"`
	ServerDependencies int                       `json:"server_dependency_count,omitempty"`
	Tests              []discovery.TestCandidate `json:"test_candidates,omitempty"`
	Search             *TestSearch               `json:"test_search,omitempty"`
	Rollout            string                    `json:"rollout,omitempty"`
	Check              string                    `json:"check,omitempty"`
	Watch              *WatchArguments           `json:"watch_arguments,omitempty"`
}

// Withheld on ambiguous targets. An unexamined set is not a count of zero.
type PlanCallers struct {
	CallCount     int        `json:"total_call_sites"`
	ConsumerCount int        `json:"local_consumers"`
	Calls         []PlanCall `json:"call_sites,omitempty"`
}

type PlanField struct {
	Key       string                    `json:"key"`
	Direction string                    `json:"direction"`
	Named     *bool                     `json:"named_in_success_response,omitempty"`
	Encoders  []discovery.GoResponseKey `json:"response_keys,omitempty"`
	Writes    []int                     `json:"possible_write_lines,omitempty"`
	ReadSites int                       `json:"call_sites_with_possible_read,omitempty"`
	Request   *PlanRequestField         `json:"request,omitempty"`
}

type PlanRequestField struct {
	Named        *bool `json:"named_in_body,omitempty"`
	Required     *bool `json:"required_in_body,omitempty"`
	BodyRequired *bool `json:"body_required,omitempty"`
	Listed       int   `json:"literal_with_key"`
	Missing      int   `json:"literal_without_key"`
	Unknown      int   `json:"unknown_payload"`
}

type PlanCall struct {
	Decoder  *discovery.QueueDecoder `json:"possible_decoder,omitempty"`
	Body     *discovery.RequestKey   `json:"request_literal,omitempty"`
	Consumer string                  `json:"consumer"`
	Location string                  `json:"location"`
	Read     *discovery.ResponseRead `json:"possible_read,omitempty"`
}

const requestLiteralNote = "Literal keys can change in wrappers and serialization. Verify omitted and null values in a real request."

var planFieldName = regexp.MustCompile(`^[A-Za-z_$][A-Za-z_$0-9-]{0,127}$`)

func validatePlan(req mcp.PlanRequest) error {
	if req.History && req.Operation == "" {
		return errors.New("choose an exact operation before requesting history")
	}
	if req.Query != "" && req.Operation != "" || req.Query == "" && req.Operation == "" && req.Field == "" {
		return errors.New("use operation or query, or omit both for a field search")
	}
	if req.Service != "" && (!contextName.MatchString(req.Service) || len(req.Service) > 256) ||
		len(req.Query) > 256 || req.Operation != "" && !safeContextHit(ContextHit{Producer: "local", Operation: req.Operation}) {
		return errors.New("use a service name and a short search or operation key without URLs or arguments")
	}
	switch req.Change {
	case "change_operation", "remove_operation":
		if req.Field != "" {
			return errors.New("use a field change to specify a field")
		}
	case "change_message_field":
		if !planFieldName.MatchString(req.Field) || strings.ContainsAny(req.Field, "$-") {
			return errors.New("field must be one top-level Protobuf name")
		}
	case "remove_response_field", "rename_response_field", "require_request_field":
		if !planFieldName.MatchString(req.Field) {
			return errors.New("field must be one top-level JSON key")
		}
	default:
		return errors.New("unsupported proposed change")
	}
	if req.Offset < 0 || req.Limit < 0 {
		return errors.New("invalid page bounds")
	}
	return nil
}

func (p *Project) Investigate(ctx context.Context, req mcp.PlanRequest) (any, error) {
	if err := validatePlan(req); err != nil {
		return nil, err
	}
	scope := p.impactScope(p.head)
	out := ChangePlan{Scope: scope.Scope, Head: p.head, Change: req.Change, Unknowns: scope.Unknowns}
	if p.SourceOnly() {
		if req.History {
			return nil, errors.New("history requires a Git comparison")
		}
		if req.ExpectedBase != "" {
			return nil, errors.New("expected_base requires a Git comparison")
		}
	} else {
		base, _, err := p.checkedComparison(ctx, "", req.ExpectedBase, false)
		if err != nil {
			return nil, err
		}
		if !reviewObjectID.MatchString(base) {
			base, err = ResolveBase(ctx, p.dir, base)
			if err != nil {
				return nil, errors.New("cannot resolve the configured Git baseline")
			}
		}
		out.Base = base
	}
	index, err := p.operationIndex(ctx, p.head, nil)
	if err != nil {
		return nil, err
	}
	hits := planMatches(index, req)
	out.Matches = len(hits)
	switch {
	case len(hits) == 0:
		out.Status = "unresolved"
		out.Next = "Check the producer and operation with tessera_context. Missing evidence cannot establish safety."
	case req.Operation == "" || len(hits) > 1:
		out.SearchKey = req.Field
		out.Status = "choose_operation"
		for _, h := range hits {
			choice := planChoice(h)
			if req.Field != "" {
				choice.Evidence = fieldEvidence(h, req)
			}
			if choice.PathChecks > 0 {
				out.Unknowns = appendUnique(out.Unknowns, pathCheckNote)
			}
			out.Choices = append(out.Choices, choice)
		}
		if req.Field != "" {
			slices.SortStableFunc(out.Choices, func(a, b PlanChoice) int { return cmp.Compare(len(b.Evidence), len(a.Evidence)) })
			out.Unknowns = appendUnique(out.Unknowns, "Only supported top-level key evidence is searchable. Confirm the specific operation and field direction.")
		}
		out.Next = "Repeat tessera_plan with one exact service and operation. Omit query."
	default:
		out.populate(ctx, p, req, hits[0])
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	// Include all projected sites before paging. A cursor cannot quietly
	// traverse a different set of readers after an edit or server refresh.
	hash := sha256.New()
	if err := json.NewEncoder(hash).Encode(out); err != nil {
		return nil, err
	}
	out.ID = fmt.Sprintf("%x", hash.Sum(nil)[:10])
	if req.ExpectedPlan != "" && req.ExpectedPlan != out.ID {
		return nil, errors.New("expected_plan mismatch. Restart tessera_plan from the first page")
	}
	limit := min(20, cmp.Or(req.Limit, 5))
	if out.Target != nil && out.Target.PlanCallers != nil {
		out.Target.Calls, out.NextOffset = planPage(out.Target.Calls, req.Offset, limit)
		var serverNext int
		out.Target.ServerConsumers, serverNext = planPage(out.Target.ServerConsumers, req.Offset, limit)
		out.NextOffset = max(out.NextOffset, serverNext)
		if out.Target.PlanReview != nil {
			out.Target.Conditions, serverNext = planPage(out.Target.Conditions, req.Offset, limit)
			out.NextOffset = max(out.NextOffset, serverNext)
		}
	} else {
		out.Choices, out.NextOffset = planPage(out.Choices, req.Offset, limit)
	}
	return out, nil
}

func planPage[T any](all []T, offset, limit int) ([]T, int) {
	start := min(offset, len(all))
	end := min(start+limit, len(all))
	if end < len(all) {
		return all[start:end], end
	}
	return all[start:end], 0
}

// Match all significant words. Free text yields choices even if there is
// only one candidate. Never apply an edit or bind to a guessed operation.
func planMatches(index *impactIndex, req mcp.PlanRequest) []*ImpactHit {
	var terms []string
	for _, word := range strings.FieldsFunc(strings.ToLower(req.Query), func(r rune) bool { return !unicode.IsLetter(r) && !unicode.IsDigit(r) }) {
		switch word {
		case "remove", "rename", "change", "require", "the", "a", "an", "endpoint", "operation", "field", "from", "to", "on":
		default:
			terms = append(terms, word)
		}
	}
	var hits []*ImpactHit
	for k, raw := range index.hits {
		if req.Service != "" && k.service != req.Service || k.key == "" || k.key == "*" ||
			len(raw.Specs)+len(raw.Registrations) == 0 || req.Operation != "" && req.Operation != k.key || !raw.safe() {
			continue
		}
		h := *raw
		if req.Change == "change_message_field" && req.Operation == "" && h.queueField(req.Field) == nil {
			continue
		}
		if req.Query != "" && !matchPlanTerms(&h, terms) {
			continue
		}
		h.identify()
		if req.Operation == "" && req.Query == "" && len(fieldEvidence(&h, req)) == 0 {
			continue
		}
		hits = append(hits, &h)
	}
	slices.SortFunc(hits, func(a, b *ImpactHit) int {
		return cmp.Or(strings.Compare(a.Service, b.Service), strings.Compare(a.Operation, b.Operation))
	})
	return hits
}

// A field-only search cannot rely on a fuzzy string hit. Look up the
// exact key in each direction separately. A writer is not a reader.
func fieldEvidence(h *ImpactHit, req mcp.PlanRequest) []string {
	if req.Change == "change_message_field" {
		if h.queueField(req.Field) == nil {
			return nil
		}
		evidence := []string{"payload_schema", "payload_encode"}
		if slices.ContainsFunc(h.Calls, func(c AgentCall) bool { return c.Decoder.Read(req.Field) != nil }) {
			evidence = append(evidence, "payload_read")
		}
		return evidence
	}
	if !logTemplate.MatchString(h.Operation) || h.Watch == nil && !(h.Contract == "invalid" && len(h.Registrations) == 1) {
		return nil
	}
	var evidence []string
	key := req.Field
	if req.Change == "require_request_field" {
		if len(h.Specs) == 1 {
			if body := h.Specs[0].fields.Request; body != nil && body.Fields[key] {
				evidence = append(evidence, "request_schema")
			}
		}
		for _, call := range h.Calls {
			if lit := call.requestBody.Lookup(key); lit != nil && lit.Listed {
				evidence = append(evidence, "request_literal")
				break
			}
		}
		return evidence
	}
	f := PlanField{Key: key}
	f.trace(h)
	if f.Named != nil && *f.Named {
		evidence = append(evidence, "response_schema")
	}
	if len(f.Encoders) > 0 {
		evidence = append(evidence, "response_key")
	}
	if len(f.Writes) > 0 {
		evidence = append(evidence, "handler_write")
	}
	for _, call := range h.Calls {
		if call.possibleRead(key) != nil {
			evidence = append(evidence, "possible_read")
			break
		}
	}
	return evidence
}

func (c *AgentCall) possibleRead(key string) *discovery.ResponseRead {
	if c.Read.Field == key {
		return &c.Read
	}
	for i := range c.AdditionalReads {
		if c.AdditionalReads[i].Field == key {
			return &c.AdditionalReads[i]
		}
	}
	return nil
}

// Keep a matched path guard attached to its actual registration. Words
// split across separate guards must not fabricate a single endpoint.
func matchPlanTerms(h *ImpactHit, terms []string) bool {
	match := func(text string) bool {
		text = strings.ToLower(text)
		return len(terms) > 0 && !slices.ContainsFunc(terms, func(word string) bool { return !strings.Contains(text, word) })
	}
	if match(h.Operation) {
		return true
	}
	for _, reg := range h.Registrations {
		if reg.Handler != nil && match(h.Operation+" "+reg.Handler.Name) {
			return true
		}
	}
	if len(h.Registrations) != 1 || h.Registrations[0].Handler == nil {
		return false
	}
	reg := h.Registrations[0]
	var candidates []discovery.PathCheck
	for _, check := range reg.PathChecks {
		if match(h.Operation + " " + reg.Handler.Name + " " + check.Path + " " + check.Function) {
			candidates = append(candidates, check)
		}
	}
	if len(candidates) == 0 {
		return false
	}
	reg.PathChecks = candidates
	h.Registrations = []ImpactRegistration{reg}
	return true
}

func planChoice(h *ImpactHit) PlanChoice {
	choice := PlanChoice{Service: h.Service, Operation: h.Operation, Contract: h.Contract}
	if len(h.Registrations) == 1 {
		choice.Registration = h.Registrations[0].Location
		choice.Handler = h.Registrations[0].Handler
		checks := h.Registrations[0].PathChecks
		choice.PathChecks = len(checks)
		if len(checks) == 1 && choice.Handler != nil {
			choice.CheckedPath = checks[0].Path
			choice.CheckSite = fmt.Sprintf("%s:%d", choice.Handler.File, checks[0].Line)
		}
	}
	if len(h.Specs) == 1 {
		spec := h.Specs[0]
		choice.Declaration = spec.Path
		choice.Issue = spec.Issue
		line := 0
		if len(spec.Declarations) == 1 {
			line = spec.Declarations[0].MethodLine
		} else if spec.Definition != nil {
			line = spec.Definition.Start
		}
		if line > 0 {
			choice.Declaration += fmt.Sprintf(":%d", line)
		}
	}
	return choice
}

func (out *ChangePlan) populate(ctx context.Context, p *Project, req mcp.PlanRequest, h *ImpactHit) {
	t := &PlanTarget{PlanChoice: planChoice(h)}
	out.Target = t
	// An unrelated error in the document can block a unique local source
	// registration. Preserve static evidence alone, never a rollout, watch,
	// contract shape or claims about deployed consumers.
	invalidSource := h.Contract == "invalid" && t.Registration != "" && logTemplate.MatchString(h.Operation)
	if h.Watch == nil && !invalidSource {
		out.Status = "incomplete"
		out.Next = "Resolve the invalid, ambiguous or unsupported operation with tessera_context and tessera_impact before planning a rollout."
		if t.Issue != nil {
			out.Next = checkDocumentIssue
		}
		return
	}
	if req.Change == "change_message_field" {
		t.PayloadField = h.queueField(req.Field)
		if t.PayloadField == nil {
			out.Status = "incomplete"
			out.Next = "No single Protobuf message binding and top-level field could be verified. Check the publisher and the generated bindings."
			return
		}
		t.MessageReaders = new(int)
	} else if req.Field != "" && !logTemplate.MatchString(h.Operation) {
		out.Status = "incomplete"
		out.Next = "Field plans require an HTTP operation with a JSON object. Inspect the protocol declaration and caller with tessera_impact."
		return
	}
	out.Status = "located"
	if t.PathChecks > 0 {
		out.Unknowns = append(out.Unknowns, "This handler checks request paths. Use tessera_impact on its registration for branches and possible clients. The plan covers the entire registration.")
	}
	if req.Field != "" && t.PayloadField == nil {
		t.Field = &PlanField{Key: req.Field, Direction: "response"}
		if req.Change == "require_request_field" {
			t.Field.Direction = "request"
			t.Field.Request = requestField(h, req.Field)
			out.Unknowns = append(out.Unknowns, requestLiteralNote)
		} else {
			t.Field.trace(h)
			out.Unknowns = append(out.Unknowns, "Reads are syntactic leads. Confirm the success response and missing-key behavior in a real request.")
		}
	}
	t.callers(h)
	if h.Omitted > 0 {
		out.Unknowns = append(out.Unknowns, "Some local call sites could not be shown.")
	}
	if invalidSource {
		out.Status = "incomplete"
		out.Unknowns = append(out.Unknowns, "The contract is invalid. Caller and field evidence comes only from local source.")
		out.Next = "Validate the entire document and repeat this plan."
		if t.Issue != nil {
			out.Next = checkDocumentIssue
		}
		if req.History {
			t.History = p.planHistory(ctx, t)
		}
		return
	}
	if p.server != nil {
		ops := map[reviewOperation]bool{{h.Service, h.Operation}: true}
		var deps serverDependencies
		byProducer, status := lookupServerConsumers(ctx, p.server, []string{h.Service}, serverSelection{operations: ops, plan: &deps})
		result := ImpactReport{Results: []*ImpactHit{h}, Unknowns: out.Unknowns}
		result.enrichServerConsumers(byProducer, status, maxServerConsumersPerService)
		t.ServerStatus, t.ServerConsumers = status, h.ServerConsumers
		t.ServerDependencies = len(t.ServerConsumers)
		out.Unknowns = result.Unknowns
		if status.ProducersMatched == 1 {
			if gap := deps.review(t); gap != "" {
				out.Unknowns = appendUnique(out.Unknowns, gap)
			} else {
				out.Unknowns = appendUnique(out.Unknowns, "Registered conditions describe one active operation. Confirm the baseline with tessera_preview_operation and check the complete draft for other requirements.")
			}
		}
	}
	if !p.SourceOnly() {
		t.Watch = h.Watch.forComparison(out.Base, out.Head, "")
		if req.History {
			t.History = p.planHistory(ctx, t)
		}
		if logTemplate.MatchString(h.Operation) {
			r := RepairReport{Head: p.head, Tasks: []RepairTask{{Operation: h.Operation, Path: t.Declaration, Caller: t.Registration}}}
			if err := p.findTests(ctx, &r); err != nil {
				t.Search = &TestSearch{Unavailable: true, Scope: "Could not inspect tracked tests."}
			} else {
				t.Search, t.Tests = r.Search, r.Tasks[0].Candidates
				if len(t.Tests) > 0 && !slices.ContainsFunc(t.Tests, func(c discovery.TestCandidate) bool { return c.Role != "mock_handler" }) {
					out.Unknowns = append(out.Unknowns, "All returned test sites register mocks. Exercise the actual service and check the response against the mocked one.")
				}
			}
		}
	}
	t.guidance(req.Change)
	out.Next = "Verify the cited callers and one independent operation. Run full requests in both rollout orders."
	if strings.HasPrefix(h.Operation, "TOPIC ") || strings.HasPrefix(h.Operation, "QUEUE ") {
		t.Payload = h.Payload
		if t.Payload != nil {
			out.Unknowns = append(out.Unknowns, queuePayloadNote)
		}
		if t.PayloadField != nil {
			t.Rollout = "Keep the old numeric tag and wire type. Introduce replacements on unused tags and check retained messages before retiring a field."
			out.Unknowns = appendUnique(out.Unknowns, "Reads are syntactic leads. A missing read leaves usage unknown.")
		}
		t.Check = "Replay retained and new messages through old and new consumers. Assert decoded values and side effects."
		out.Next = "Verify the destination, producer encoding and each subscriber's decoder. Check a separate destination as a control."
	}
	if t.Field != nil && t.Field.Request != nil {
		body := t.Field.Request
		switch {
		case body.Required != nil && *body.Required:
			out.Next = "The schema already requires this key when a body is supplied. Check whether the body itself is required and verify enforcement."
		case body.Missing > 0:
			out.Next = "Start with a literal missing the key. Capture its serialized request and test it against both producer versions."
		case body.Named == nil && body.Listed == 0:
			out.Status = "incomplete"
			out.Next = "No simple JSON request schema or literal listing this key. Inspect the handler and serialized inputs before enforcing a requirement."
		}
	}
	if t.Field != nil && t.Field.Direction == "response" && (t.Field.Named == nil || !*t.Field.Named) && len(t.Field.Encoders)+len(t.Field.Writes)+t.Field.ReadSites == 0 {
		out.Status = "incomplete"
		out.Next = "No producer or reader evidence for this key. Check its spelling, nesting and response status before planning the change."
	}
}

func requestField(h *ImpactHit, key string) *PlanRequestField {
	f := &PlanRequestField{}
	if len(h.Specs) == 1 {
		if body := h.Specs[0].fields.Request; body != nil {
			named, required := body.Fields[key], body.Required[key]
			f.Named = &named
			f.BodyRequired = &body.BodyRequired
			if named {
				f.Required = &required
			}
		}
	}
	return f
}

func (f *PlanField) trace(h *ImpactHit) {
	if len(h.Specs) == 1 && h.Specs[0].fields.Response.Fields != nil {
		named := h.Specs[0].fields.Response.Fields[f.Key]
		f.Named = &named
	}
	for _, key := range h.goKeys {
		if key.Field == f.Key && safeContextHit(ContextHit{Producer: h.Service, Call: key.Encode, Declaration: key.Location, Registration: key.Writer}) {
			f.Encoders = append(f.Encoders, key)
		}
	}
	for line, write := range h.writes {
		if write.Key == f.Key {
			f.Writes = append(f.Writes, line)
		}
	}
	slices.Sort(f.Writes)
}

func (t *PlanTarget) callers(h *ImpactHit) {
	t.PlanCallers = &PlanCallers{}
	consumers := map[string]bool{}
	readers := map[string]bool{}
	for _, c := range sampleCalls(slices.Clone(h.Calls), impactQuery{}) {
		consumers[c.Consumer] = true
		call := PlanCall{Consumer: c.Consumer, Location: c.Location, Decoder: focusedDecoder(c.Decoder, t.PayloadField)}
		if t.PayloadField != nil && c.Decoder.Read(t.PayloadField.Name) != nil {
			readers[c.Consumer] = true
		}
		if f := t.Field; f != nil && f.Request != nil {
			call.Body = c.requestBody.Lookup(f.Key)
			switch {
			case call.Body == nil:
				f.Request.Unknown++
			case call.Body.Listed:
				f.Request.Listed++
			default:
				f.Request.Missing++
			}
		} else if f != nil {
			call.Read = c.possibleRead(f.Key)
			if call.Read != nil {
				f.ReadSites++
			}
		}
		t.Calls = append(t.Calls, call)
	}
	// For a new requirement inspect literals lacking the key first, then
	// unverified writers. For response edits, put possible readers first.
	rank := func(c PlanCall) int {
		switch {
		case t.PayloadField != nil && c.Decoder.Read(t.PayloadField.Name) != nil:
			return 0
		case c.Read != nil || c.Body != nil && !c.Body.Listed:
			return 0
		case c.Body == nil:
			return 1
		default:
			return 2
		}
	}
	slices.SortStableFunc(t.Calls, func(a, b PlanCall) int { return cmp.Compare(rank(a), rank(b)) })
	if t.MessageReaders != nil {
		*t.MessageReaders = len(readers)
	}
	t.ConsumerCount, t.CallCount = len(consumers), len(t.Calls)
}

func (t *PlanTarget) guidance(change string) {
	switch change {
	case "remove_operation":
		t.Rollout = "Migrate callers while the old operation still works. Verify deployed usage before retiring it."
		t.Check = "Exercise the replacement and the old client. Confirm the agreed retirement behavior and an unaffected operation."
	case "remove_response_field":
		t.Rollout = "Deploy readers tolerant of absence before omitting the key. Keep a rollback path for old readers."
		t.Check = "Assert decoded values with the key present, missing and null."
	case "rename_response_field":
		t.Rollout = "Check whether old decoders reject extra fields. Support both names during migration, switch readers, then retire the old key."
		t.Check = "Assert decoded values for old only, new only and both keys. Define precedence when values differ."
	case "require_request_field":
		t.Rollout = "Accept the key optionally, migrate writers, verify old writers have drained, then enforce presence."
		t.Check = "Send complete requests with the key present, absent and null. Check validation and side effects."
	default:
		t.Rollout = "Establish a compatibility period before switching producers and consumers."
		t.Check = "Replay old and new clients against both implementations. Assert behavior and decoded values."
	}
}
