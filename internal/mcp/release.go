package mcp

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"strings"
	"time"

	"github.com/ashita-ai/tessera/internal/coordinator"
	"github.com/ashita-ai/tessera/internal/domain"
	"github.com/ashita-ai/tessera/internal/store"
)

// The header always describes the entire recorded decision, even on
// filtered pages. Never recompute it from today's declarations or counters.
type releasePage struct {
	Receipt                  coordinator.ReceiptRef  `json:"receipt"`
	Proposal                 *coordinator.ReceiptRef `json:"proposal,omitempty"`
	RecordedAt               time.Time               `json:"recorded_at"`
	ServiceID                string                  `json:"service_id"`
	Service                  string                  `json:"service"`
	Environment              string                  `json:"environment"`
	ChangeSetID              string                  `json:"changeset_id,omitempty"`
	CommitSHA                string                  `json:"commit_sha,omitempty"`
	Phase                    string                  `json:"phase"`
	Decision                 string                  `json:"decision"`
	FinalizationToken        string                  `json:"finalization_token,omitempty"`
	AuthenticatedBy          *domain.Principal       `json:"authenticated_by,omitempty"`
	Required                 int                     `json:"required"`
	Unmet                    int                     `json:"unmet"`
	UnauthenticatedApprovals int                     `json:"unauthenticated_approvals,omitempty"`
	Gaps                     int                     `json:"coverage_gap_count"`
	UnknownCallers           bool                    `json:"unknown_callers"`
	Unmatched                int                     `json:"unmatched_observations,omitempty"`
	Dependencies             int                     `json:"dependencies"`
	OutsideScope             int                     `json:"outside_scope,omitempty"`
	Retired                  int                     `json:"retired,omitempty"`
	Observed                 bool                    `json:"has_observed_traffic"`
	Section                  string                  `json:"section"`
	Total                    int                     `json:"total"`
	Matched                  int                     `json:"matched"`
	Offset                   int                     `json:"offset"`
	Items                    []any                   `json:"items"`
	Next                     map[string]any          `json:"next_arguments,omitempty"`
	Guidance                 string                  `json:"guidance"`
}

func (s *Server) release(ctx context.Context, args map[string]any, limit, offset int) (any, error) {
	arg := func(k string) string { v, _ := args[k].(string); return strings.TrimSpace(v) }
	lookup := store.ReleaseLookup{ID: arg("receipt_id"), ContractID: arg("contract_id"), ChangeSetID: arg("changeset_id"), Phase: arg("phase")}
	if (args["consumer_commits"] != nil || args["producer_artifacts"] != nil) && arg("section") != "readers" {
		return nil, domain.InvalidInput("consumer_commits and producer_artifacts require section=readers")
	}
	var traceAge time.Duration
	if raw, ok := args["max_breaking_trace_age"].(string); ok {
		if arg("section") != "missing_traces" {
			return nil, domain.InvalidInput("max_breaking_trace_age needs section=missing_traces")
		}
		d, err := coordinator.ParseTraceAge(raw)
		if err != nil {
			return nil, err
		}
		traceAge = d
	}
	if args["require_agreements"] != nil && arg("section") != "current" && arg("section") != "rollout" {
		return nil, domain.InvalidInput("require_agreements needs section=current or section=rollout")
	}
	switch arg("section") {
	case "current", "transition", "rollout", "callers", "agreements", "missing_callers", "missing_traces", "readers":
		if lookup.ContractID == "" || lookup.ID != "" || lookup.ChangeSetID != "" || lookup.Phase != "" || (arg("consumer_id") != "" && arg("section") != "readers") || arg("operation") != "" || arg("interface_id") != "" {
			return nil, domain.InvalidInput("supply a published contract_id without operation or interface filters. Only readers accepts a consumer_id here")
		}
		readList := func(name string) []string {
			values, _ := args[name].([]any)
			var out []string
			for _, v := range values {
				out = append(out, v.(string))
			}
			return out
		}
		deployed := coordinator.DeploymentBaselines{ContractIDs: readList("from_contract_ids"), InitialInterfaces: readList("initial_interfaces")}
		if arg("section") == "callers" || arg("section") == "agreements" || arg("section") == "missing_callers" || arg("section") == "missing_traces" {
			return s.releaseCallers(ctx, traceAge, arg("section"), lookup.ContractID, arg("expected_sha256"), arg("expected_status"), deployed, limit, offset)
		}
		if arg("section") == "readers" {
			if args["limit"] != nil || args["offset"] != nil {
				return nil, domain.InvalidInput("readers returns every supplied commit. Omit limit and offset.")
			}
			report, err := s.coordinator.ReaderCoverage(ctx, lookup.ContractID, arg("consumer_id"), deployed, readList("consumer_commits"), readList("producer_artifacts")...)
			if err != nil {
				return nil, err
			}
			if expected := arg("expected_sha256"); expected != "" && expected != report.Publication.SHA256 {
				return nil, domain.Conflict("RECEIPT_MISMATCH", "Check the publication checksum and server.")
			}
			if expected := arg("expected_status"); expected != "" && expected != report.ReviewSHA256 && !(expected == "none" && report.ReviewSHA256 == "") {
				return nil, domain.Conflict("ROLLOUT_CHANGED", "Review the latest rollout decisions before checking reader commits.")
			}
			return readerEvidence(report), nil
		}
		pins, err := coordinator.ParseAgreementPins(readList("require_agreements"))
		if err != nil {
			return nil, err
		}
		if arg("section") == "rollout" {
			return s.rollout(ctx, lookup.ContractID, arg("expected_sha256"), arg("expected_status"), deployed, pins, limit, offset)
		}
		if arg("section") == "transition" {
			return s.transition(ctx, lookup.ContractID, arg("expected_sha256"), arg("expected_status"), deployed, limit, offset)
		}
		return s.currentRelease(ctx, lookup.ContractID, arg("expected_sha256"), arg("expected_status"), deployed, pins, limit, offset)
	}
	if args["from_contract_ids"] != nil || args["initial_interfaces"] != nil {
		return nil, domain.InvalidInput("deployment baselines require current, transition, rollout, callers or readers")
	}
	if arg("expected_status") != "" {
		return nil, domain.InvalidInput("expected_status requires current, transition, rollout, callers or readers")
	}
	r, err := s.coordinator.GetReceipt(ctx, lookup)
	if err != nil {
		return nil, err
	}
	if expected := arg("expected_sha256"); expected != "" && expected != r.SHA256 {
		return nil, domain.Conflict("RECEIPT_MISMATCH", "The recorded checksum differs from the expected value. Verify the receipt ID and server.")
	}
	d := r.Document
	p := &releasePage{Receipt: r.ReceiptRef, Proposal: d.Proposal, RecordedAt: d.RecordedAt, ServiceID: d.ServiceID, Service: d.Service, Environment: d.Environment, ChangeSetID: d.ChangeSetID, CommitSHA: d.CommitSHA, Phase: d.Phase, Decision: d.Decision, AuthenticatedBy: d.AuthenticatedBy, FinalizationToken: d.FinalizationToken,
		Gaps: len(d.CoverageGaps), UnknownCallers: d.Evidence.UnknownCallers, Unmatched: d.Evidence.UnmatchedObservations, Dependencies: d.Evidence.Dependencies, OutsideScope: d.Evidence.OutsideScope, Retired: d.Evidence.Retired, Observed: d.Evidence.HasObservedTraffic,
		Section: arg("section"), Offset: offset, Items: []any{}}
	for _, o := range d.Obligations {
		if o.Blocking {
			p.Required++
			if !o.Satisfied {
				p.Unmet++
			} else if o.AuthenticatedBy == nil {
				p.UnauthenticatedApprovals++
			}
		}
	}
	switch d.Decision {
	case "pending":
		p.Guidance = "Proposal snapshot only. Read tessera_get_changeset for current approvals, conflicts and next action."
	case "overridden":
		p.Guidance = "An override bypassed review. Inspect the audit event with this receipt ID before rollout."
	case "automatic":
		p.Guidance = "No review required under the recorded policy. Check baselines and dependency coverage."
	case "approved":
		p.Guidance = "Recorded approvals apply only to this publication. Verify the deployed contract and owner credentials."
	}
	if p.Section == "" {
		p.Section = "evidence"
	}
	consumer, operation, iface := arg("consumer_id"), arg("operation"), arg("interface_id")
	if p.Section != "evidence" && (operation != "" || iface != "") || (consumer != "" && p.Section != "evidence" && p.Section != "obligations") {
		return nil, domain.InvalidInput("operation and interface_id filter evidence only. consumer_id filters evidence or obligations")
	}
	add := func(item any, match bool) {
		p.Total++
		if !match {
			return
		}
		if p.Matched >= offset && len(p.Items) < limit {
			p.Items = append(p.Items, item)
		}
		p.Matched++
	}
	switch p.Section {
	case "evidence":
		for _, v := range d.Evidence.Rows {
			add(v, (consumer == "" || consumer == v.ConsumerID) && (operation == "" || operation == v.Operation) && (iface == "" || iface == v.InterfaceID))
		}
	case "obligations":
		for _, o := range d.Obligations {
			add(o, consumer == "" || consumer == o.ConsumerID)
		}
	case "interfaces":
		for _, i := range d.Interfaces {
			add(i, true)
		}
	case "coverage_gaps":
		for _, g := range d.CoverageGaps {
			add(g, true)
		}
	}
	if offset < p.Matched-len(p.Items) {
		next := maps.Clone(args)
		delete(next, "contract_id")
		delete(next, "changeset_id")
		delete(next, "phase")
		next["receipt_id"], next["expected_sha256"], next["offset"] = r.ID, r.SHA256, offset+len(p.Items)
		p.Next = next
	}
	return p, nil
}

type currentReleasePage struct {
	coordinator.ReleaseStatus
	CheckedAgreements int            `json:"checked_agreements,omitempty"`
	BaselinesChecked  bool           `json:"deployment_baselines_checked"`
	Total             int            `json:"total_holds"`
	Offset            int            `json:"offset"`
	Next              map[string]any `json:"next_arguments,omitempty"`
	Guidance          string         `json:"guidance"`
}

func (s *Server) currentRelease(ctx context.Context, contract, digest, expected string, deployed coordinator.DeploymentBaselines, pins standingPins, limit, offset int) (*currentReleasePage, error) {
	if offset != 0 && (expected == "" || digest == "") {
		return nil, domain.InvalidInput("use next_arguments from the current release check")
	}
	status, err := s.coordinator.ReleaseStatusFrom(ctx, contract, deployed, pins.ids()...)
	if err != nil {
		if e, ok := errors.AsType[*domain.AppError](err); ok && e.Code == "RELEASE_BASELINE_MISMATCH" {
			return nil, domain.Conflict(e.Code, e.Message+". To see the direct impact, retry with section=transition and the same deployment pins.")
		}
		return nil, err
	}
	if digest != "" && digest != status.Receipt.SHA256 {
		return nil, domain.Conflict("RECEIPT_MISMATCH", "Check the receipt checksum and server.")
	}
	p := &currentReleasePage{ReleaseStatus: *status, Total: len(status.Holds), Offset: offset, Guidance: "Registry snapshot only. Use tessera release gate with independent pins immediately before deployment."}
	if err := pins.check(status.ServiceID, status.AgreementDigests); err != nil {
		return nil, err
	}
	p.CheckedAgreements = len(pins)
	p.AgreementDigests = nil
	p.BaselinesChecked = deployed.Specified()
	if !p.BaselinesChecked {
		p.Guidance = "Deployment baseline unverified. Supply from_contract_ids from deployment records and pin --from-contract at rollout."
	}
	if !status.Current {
		p.Guidance = "Hold deployment. Check the active contracts and review changes with the affected owners."
		for _, h := range status.Holds {
			if h.Code == "rollout_required" {
				p.Guidance = "Hold deployment. Inspect section=rollout with deployment pins. The original publication cannot substitute for the current rollout review."
			}
		}
	}
	// Recheck the entire publication on every page. The receipt stays the
	// same when a caller appears, so it cannot pin the live hold list.
	status.CheckedAt = time.Time{}
	b, err := json.Marshal(struct {
		Status   *coordinator.ReleaseStatus
		Deployed coordinator.DeploymentBaselines
	}{status, deployed})
	if err != nil {
		return nil, err
	}
	token := fmt.Sprintf("%x", sha256.Sum256(b))
	if expected != "" && expected != token {
		return nil, domain.Conflict("RELEASE_STATUS_CHANGED", "The release status changed. Restart from the first page.")
	}
	start := min(offset, p.Total)
	end := start + min(limit, p.Total-start)
	p.Holds = status.Holds[start:end]
	if end < p.Total {
		p.Next = releaseNext("current", contract, status.Receipt.SHA256, token, deployed, limit, end)
		if len(pins) > 0 {
			p.Next["require_agreements"] = pins.pairs()
		}
	}
	return p, nil
}

func releaseNext(section, contract, digest, token string, deployed coordinator.DeploymentBaselines, limit, end int) map[string]any {
	next := map[string]any{"section": section, "contract_id": contract, "expected_sha256": digest, "expected_status": token, "offset": end, "limit": limit}
	if len(deployed.ContractIDs) > 0 {
		next["from_contract_ids"] = deployed.ContractIDs
	}
	if len(deployed.InitialInterfaces) > 0 {
		next["initial_interfaces"] = deployed.InitialInterfaces
	}
	return next
}

type readerPage struct {
	*coordinator.ReaderCoverage
	Guidance string `json:"guidance"`
}

func readerEvidence(report *coordinator.ReaderCoverage) readerPage {
	p := readerPage{ReaderCoverage: report}
	switch report.Status {
	case "stale_rollout":
		p.Guidance = "Repeat section=transition. Earlier checks cannot cover the changed scope."
	case "publication_held":
		p.Guidance = "Inspect section=current for holds before using the recorded approvals."
	case "no_obligation":
		p.Guidance = "No required approval for this consumer. Verify its identity and registered dependencies."
	case "pending", "blocked":
		p.Guidance = "Inspect section=rollout. No current approval from this consumer."
	case "unsigned":
		p.Guidance = "Approval has no signed build evidence. Check the consumer's release conditions."
	case "artifact_mismatch":
		p.Guidance = "The tested outputs differ or are missing. Compare the deployment digests with each consumer report before promotion."
	case "missing_commits":
		p.Guidance = "Check each missing build with the consumer team. An omitted commit gives no test result."
		if a := report.Artifacts; a != nil && a.MatchingChecks != report.RequiredChecks {
			p.Guidance += " Producer artifacts also differ or are missing."
		}
	case "all_recorded":
		p.Guidance = "Recorded for this consumer only. Run release gate with independent pins, keys, reports and every deployed commit."
	}
	return p
}
