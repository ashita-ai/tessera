package localreview

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"path"
	"slices"

	"github.com/ashita-ai/tessera/internal/discovery"
	"github.com/ashita-ai/tessera/internal/mcp"
	"github.com/ashita-ai/tessera/internal/wire"
)

type RepairReport struct {
	Decoders   *DecoderSearch     `json:"base_decoder_search,omitempty"`
	Search     *TestSearch        `json:"test_search,omitempty"`
	Base       string             `json:"base_commit"`
	Head       string             `json:"head_commit,omitempty"`
	Review     string             `json:"review_id"`
	Freeze     bool               `json:"freeze,omitempty"`
	Status     string             `json:"status"`
	Gate       string             `json:"gate"`
	GateReason string             `json:"gate_reason,omitempty"`
	Incomplete bool               `json:"incomplete,omitempty"`
	Scope      string             `json:"scope"`
	Delta      *RepairDelta       `json:"delta,omitempty"`
	Total      int                `json:"total_findings"`
	Tasks      []RepairTask       `json:"tasks"`
	Omitted    int                `json:"omitted,omitempty"`
	Next       string             `json:"next_action,omitempty"`
	Recheck    *mcp.RepairRequest `json:"recheck_arguments,omitempty"`
	Snapshot   *RepairSnapshot    `json:"snapshot,omitempty"`
}

type RepairTask struct {
	TargetSDK             *SDKRequests `json:"possible_target_sdk_requests,omitempty"`
	BaseSDK               *SDKRequests `json:"possible_base_sdk_requests,omitempty"`
	enumStatus, enumField string
	Decoders              []discovery.EnumDecoder `json:"base_decoder_candidates,omitempty"`
	MoreDecoders          int                     `json:"other_base_decoders,omitempty"`
	testLiteral           string
	MoreTests             int `json:"other_test_candidates,omitempty"`

	Operation  string                    `json:"operation,omitempty"`
	Examples   []string                  `json:"example_operations,omitempty"`
	Reference  *ReferenceSites           `json:"unresolved_reference,omitempty"`
	Related    int                       `json:"other_blocked_contracts,omitempty"`
	Candidates []discovery.TestCandidate `json:"test_candidates,omitempty"`
	ID         string                    `json:"finding_id"`
	Key        string                    `json:"tracking_key,omitempty"`
	State      string                    `json:"state,omitempty"`
	Kind       string                    `json:"kind"`
	Rule       string                    `json:"rule"`
	Summary    string                    `json:"summary"`
	Path       string                    `json:"path,omitempty"`
	Consumer   string                    `json:"consumer,omitempty"`
	Reader     *discovery.ResponseRead   `json:"possible_read,omitempty"`
	Caller     string                    `json:"caller,omitempty"`
	Watch      *WatchArguments           `json:"watch_arguments,omitempty"`
	Order      string                    `json:"rollout,omitempty"`
	Test       string                    `json:"test"`
	Fixture    *RepairFixture            `json:"synthetic_fields,omitempty"`
	Witness    *wire.Witness             `json:"field_test,omitempty"`
}

// OperationKey returns the single operation, including when the watch
// already carries it. A group of operations has no single test target.
func (t RepairTask) OperationKey() string {
	if t.Operation == "" && t.Watch != nil {
		return t.Watch.Operation
	}
	return t.Operation
}

type RepairFixture struct {
	Base      map[string]any `json:"base"`
	Candidate map[string]any `json:"candidate"`
}

func fixtureValue(kind string) (any, bool) {
	switch kind {
	case "null":
		return nil, true
	case "boolean":
		return true, true
	case "string":
		return "sample", true
	case "number":
		return 42, true
	case "object":
		return map[string]any{"id": 1}, true
	case "array":
		return []string{"sample"}, true
	}
	return nil, false
}

func repairTask(f BriefFinding) RepairTask {
	t := RepairTask{Reference: f.Reference, ID: f.ID, Kind: f.Kind, Rule: f.Rule, Summary: f.Summary, Path: f.Path, Test: f.Action, Watch: f.Watch, Witness: f.FieldTest}
	t.testLiteral = f.testLiteral
	t.enumStatus, t.enumField = f.enumStatus, f.Field
	if t.Watch == nil || t.Watch.Operation != f.Operation {
		t.Operation = f.Operation
	}
	if key := repairKey(f); key != f.ID {
		t.Key = key
	}
	for _, e := range f.Evidence {
		if f.Kind == "sql" && e.Target != "" {
			t.Caller = e.Target
			break
		}
		if f.Kind == "sql" && e.Base != "" {
			t.Caller = e.Base
			break
		}
		if e.Kind == "operation" && t.OperationKey() == "" && e.Operation != "" {
			t.Examples = append(t.Examples, e.Operation)
		}
		if e.Kind == "encode" && f.Rule == "GO_RESPONSE_TYPE_CHANGED" && f.Field != "" {
			old, ok := fixtureValue(e.BaseType)
			next, known := fixtureValue(e.TargetType)
			if ok && known {
				t.Fixture = &RepairFixture{map[string]any{f.Field: old}, map[string]any{f.Field: next}}
			}
		}
		if e.CandidateRead != nil {
			t.Consumer, t.Caller, t.Reader = e.CandidateRead.Consumer, e.CandidateRead.Call, &e.CandidateRead.Read
			break
		}
		if e.CandidateCall != nil {
			t.Consumer, t.Caller = e.CandidateCall.Consumer, e.CandidateCall.Call
			t.Path = e.CandidateCall.Registration
			break
		}
		if e.PossibleRead.Location != "" {
			if e.Kind == "queue_subscriber" {
				t.Test = fmt.Sprintf("Replay retained and new %s records through both consumer versions. Assert the decoded value of %s at %s even when parsing succeeds.", e.Operation, e.PossibleRead.Field, e.PossibleRead.Location)
			}
			t.Consumer, t.Caller, t.Reader = e.Consumer, e.Call, &e.PossibleRead
			break
		}
		if t.Caller == "" && e.Call != "" {
			t.Consumer, t.Caller = e.Consumer, e.Call
		}
	}
	switch f.Rule {
	case "RESPONSE_ENUM_VALUE_ADDED":
		t.Test = "Send complete responses with the new value and a known value to the old client. Assert decoding and the selected branch in each case."
	case "GO_RESPONSE_READER_FIRST", "NEW_ROUTE_CALL", "NEW_SDK_ROUTE", "SQL_NEW_COLUMN_USE":
		t.Order = "provider_first"
	case "GO_RESPONSE_TYPE_CHANGED", "GO_RESPONSE_KEY_REMOVED", "GO_RESPONSE_KEY_MADE_OPTIONAL", "REGISTRATION_MISSING", "RESPONSE_FIELD_REMOVED", "RESPONSE_FIELD_MADE_OPTIONAL", "SQL_POSITIONAL_INSERT", "SQL_COLUMN_REMOVED":
		t.Order = "consumer_first"
	default:
		if f.Kind == "breaking" && f.Direction == "response" {
			t.Order = "consumer_first"
		}
	}
	if f.sql != nil && f.sql.OtherOrder != "" {
		t.Order = "staged"
	}
	if r := t.Reader; r != nil {
		switch {
		case r.Method != "":
			t.Test = fmt.Sprintf("Run %s with both complete responses. Assert %s() returns the expected value even on HTTP 200.", r.Location, r.Method)
			if r.Optional {
				t.Test += " Optional chaining guards nullish values only."
			}
		case r.Fallback == "undefined":
			t.Test = "Omit the field, then send null. A destructuring default handles absence only. Assert the decoded value."
		case r.Fallback == "nullish":
			t.Test = "Test missing, null and present values against the fallback. Assert the actual result in both rollout orders."
		}
	}
	return t
}

// Start with a short action list. A delta always covers the full ranked
// report, including findings outside the current display limit.
func (p *Project) Repair(ctx context.Context, req mcp.RepairRequest) (any, error) {
	previous, err := p.previousRepair(req.Since)
	if err != nil {
		return nil, err
	}
	out, err := p.Plan(ctx, req, previous)
	if err != nil {
		return nil, err
	}
	if out.Snapshot != nil {
		p.rememberRepair(out.Snapshot)
		out.Recheck = &mcp.RepairRequest{ExpectedBase: out.Base, Commit: req.Commit, Freeze: req.Freeze, Since: out.Review, Limit: req.Limit, Tests: req.Tests}
		out.Snapshot = nil
	}
	// Keep the MCP list short without changing CLI output. A focused
	// request returns selectors and alternatives for just that finding.
	if len(out.Tasks) > 1 && out.Search != nil && !out.Search.Unavailable {
		for i := range out.Tasks {
			t := &out.Tasks[i]
			if len(t.Candidates) == 0 {
				continue
			}
			t.MoreTests = len(t.Candidates) - 1
			first := t.Candidates[0]
			first.Args, first.Dir = nil, ""
			t.Candidates = []discovery.TestCandidate{first}
		}
		out.Search.Scope = "Top candidate per task. Repeat with tests:true, finding_id and this review_id as expected_review for selectors and alternatives. Verify service and assertions."
	}
	return out, nil
}

func (p *Project) Plan(ctx context.Context, req mcp.RepairRequest, previous *RepairSnapshot) (RepairReport, error) {
	if p.SourceOnly() {
		return RepairReport{}, errors.New("repair requires a local Git baseline")
	}
	if previous != nil {
		if err := previous.validate(); err != nil {
			return RepairReport{}, err
		}
		if req.Freeze != previous.Freeze {
			return RepairReport{}, errors.New("repeat the same freeze policy as the previous repair")
		}
		req.ExpectedBase = cmp.Or(req.ExpectedBase, previous.Base)
	}
	r, err := p.loadReview(ctx, req.Commit, req.ExpectedBase, req.Freeze, p.server)
	if err != nil {
		return RepairReport{}, err
	}
	b, incomplete := r.fullBrief(BriefPage{}, false)
	if req.ExpectedReview != "" && b.ReviewID != req.ExpectedReview {
		return RepairReport{}, errors.New("expected_review mismatch. Refresh the comparison before selecting a finding")
	}
	out := RepairReport{Base: b.Base, Head: b.Head, Review: b.ReviewID, Gate: b.Gate, GateReason: b.GateReason, Freeze: b.Freeze, Status: b.Status,
		Scope: "Static comparison of tracked files. Untracked files excluded. Run full requests in both rollout orders.", Total: b.Total, Incomplete: repairGaps(b, incomplete), Tasks: []RepairTask{}}
	limit := min(10, cmp.Or(req.Limit, 3))
	if limit < 1 {
		return RepairReport{}, errors.New("limit must be positive")
	}
	snap := snapshotFor(b, out.Incomplete)
	var states []string
	if previous != nil {
		out.Delta, states, err = compareRepairs(*previous, snap, limit)
		if err != nil {
			return RepairReport{}, err
		}
	}
	if b.Total <= maxRepairKeys {
		out.Snapshot = &snap
	} else {
		out.Next = "Too many findings for a checkpoint. Narrow the Git range and rerun repair."
	}
	// Prioritize new findings within the same priority class. An advisory
	// must never displace an outstanding contract break.
	order := make([]int, b.Total)
	for i := range order {
		order[i] = i
	}
	if states != nil {
		slices.SortStableFunc(order, func(i, j int) int {
			return cmp.Or(cmp.Compare(b.Findings[i].priority, b.Findings[j].priority), cmp.Compare(states[i], states[j]))
		})
	}
	// In the short plan, show each sibling dependency once per revision
	// and delta state. Keep every finding in review, the gate and the delta.
	type blocker struct{ side, file, state string }
	shown := map[blocker]int{}
	for _, i := range order {
		f := b.Findings[i]
		state := ""
		if states != nil {
			state = states[i]
		}
		if ref := f.Reference; ref != nil && ref.sibling != "" && req.FindingID == "" {
			key := blocker{ref.Side, path.Join(path.Dir(f.Path), ref.sibling), state}
			if pos, ok := shown[key]; ok {
				out.Tasks[pos].Related++
				continue
			}
			if len(out.Tasks) < limit {
				shown[key] = len(out.Tasks)
			}
		}
		if len(out.Tasks) == limit || req.FindingID != "" && f.ID != req.FindingID {
			continue
		}
		f.Watch = f.Watch.forComparison(out.Base, out.Head, req.Commit)
		t := repairTask(f)
		if req.Tests {
			t.BaseSDK = f.baseSDK.sample(nil)
			t.TargetSDK = f.targetSDK.sample(nil)
		}
		t.State = state
		out.Tasks = append(out.Tasks, t)
		if req.FindingID != "" {
			break
		}
	}
	if req.FindingID != "" && len(out.Tasks) == 0 {
		return RepairReport{}, errors.New("finding missing from this comparison. Refresh the repair report")
	}
	if req.Tests {
		if err := p.findEnumDecoders(ctx, &out, r.Files); err != nil {
			out.Decoders = &DecoderSearch{Unavailable: true, Scope: "Could not search base models. Verify the old client independently."}
		}
		if err := p.findTests(ctx, &out); err != nil {
			out.Search = &TestSearch{Unavailable: true, Scope: "Test search unavailable for this revision. Inspect candidate tests manually."}
		}
	}
	out.Omitted = b.Total - len(out.Tasks)
	switch {
	case out.Incomplete:
		out.Next = "Coverage is incomplete. Check tessera_review before relying on the change."
	case b.Total == 0:
		out.Next = "Validate both rollout orders and an independent control. A clean static review cannot prove compatibility."
	case out.Omitted > 0:
		out.Next = cmp.Or(out.Next, "Use tessera_review with this review_id as expected_review for the full comparison.")
	}
	return out, ctx.Err()
}
