package coordinator

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"slices"
	"time"

	"github.com/google/uuid"

	"github.com/ashita-ai/tessera/internal/domain"
	"github.com/ashita-ai/tessera/internal/store"
)

// ReceiptRef can be saved separately by the deployer. Its checksum detects
// substitution against a previously recorded value. It is not a signature.
type ReceiptRef struct {
	ID     string `json:"id"`
	SHA256 string `json:"sha256"`
}

type ReleaseReceipt struct {
	ReceiptRef
	Document ReleaseDocument `json:"document"`
}

// ReleaseDocument omits raw specs, request samples, free-form notes and
// actor labels. The audit event with the same ID holds any override reason.
type ReleaseDocument struct {
	Version           int                `json:"version"`
	ID                string             `json:"id"`
	RecordedAt        time.Time          `json:"recorded_at"`
	Phase             string             `json:"phase"`
	Decision          string             `json:"decision"`
	FinalizationToken string             `json:"finalization_token,omitempty"`
	ProposedBy        *domain.Principal  `json:"proposed_by,omitempty"`
	Proposal          *ReceiptRef        `json:"proposal,omitempty"`
	ChangeSetID       string             `json:"changeset_id,omitempty"`
	ServiceID         string             `json:"service_id"`
	Service           string             `json:"service"`
	Environment       string             `json:"environment"`
	OwnerTeamID       string             `json:"owner_team_id,omitempty"`
	AuthenticatedBy   *domain.Principal  `json:"authenticated_by,omitempty"`
	CommitSHA         string             `json:"commit_sha,omitempty"`
	Interfaces        []ReleaseInterface `json:"interfaces"`
	Obligations       []Obligation       `json:"obligations"`
	CoverageGaps      []string           `json:"coverage_gaps,omitempty"`
	Evidence          ReleaseEvidence    `json:"evidence"`
	Rollout           *RolloutScope      `json:"rollout,omitempty"`
}

type ReleaseInterface struct {
	ReviewBuild        bool                     `json:"review_build,omitempty"`
	ID                 string                   `json:"id,omitempty"`
	Name               string                   `json:"name"`
	Protocol           domain.Protocol          `json:"protocol"`
	CompatibilityMode  domain.CompatibilityMode `json:"compatibility_mode,omitempty"`
	BaselineContractID string                   `json:"baseline_contract_id,omitempty"`
	BaselineVersion    string                   `json:"baseline_version,omitempty"`
	Version            string                   `json:"version"`
	SourceSHA256       string                   `json:"source_sha256"`
	GuaranteesSHA256   string                   `json:"guarantees_sha256,omitempty"`
	ContractID         string                   `json:"contract_id,omitempty"`
	Breaking           bool                     `json:"breaking"`
}

type Obligation struct {
	Attestations       []Attestation              `json:"attestations,omitempty"`
	PreviousResponseID string                     `json:"previous_response_id,omitempty"`
	ConsumerID         string                     `json:"consumer_id"`
	Consumer           string                     `json:"consumer"`
	OwnerTeamID        string                     `json:"owner_team_id,omitempty"`
	Blocking           bool                       `json:"blocking"`
	Requirements       []domain.ReviewRequirement `json:"requirements,omitempty"`
	Response           domain.AckResponse         `json:"response,omitempty"`
	ResponseEventID    string                     `json:"response_event_id,omitempty"`
	AuthenticatedBy    *domain.Principal          `json:"authenticated_by,omitempty"`
	ResponseID         string                     `json:"response_id,omitempty"`
	RespondedAt        *time.Time                 `json:"responded_at,omitempty"`
	Satisfied          bool                       `json:"satisfied"`
}

func checksum(b []byte) string {
	d := sha256.Sum256(b)
	return hex.EncodeToString(d[:])
}

func receiptRef(ev domain.AuditEvent) *ReceiptRef {
	digest, _ := ev.Payload["receipt_sha256"].(string)
	if digest == "" {
		return nil
	}
	return &ReceiptRef{ID: ev.ID, SHA256: digest}
}

func auditPrincipal(e domain.AuditEvent) (*domain.Principal, error) {
	actor := e.Payload["authenticated_by"]
	if actor == nil {
		return nil, nil
	}
	raw, err := json.Marshal(actor)
	if err != nil {
		return nil, err
	}
	var p domain.Principal
	if err := json.Unmarshal(raw, &p); err != nil {
		return nil, err
	}
	return &p, nil
}

// Bind each response to its own audit event, including approvals that
// predate the current publication request. Older events may lack identity.
// Never infer credentials from the actor label or the last approver.
func (c *Coordinator) linkReview(ctx context.Context, doc *ReleaseDocument) error {
	filter := store.AuditFilter{EntityType: "changeset", EntityID: doc.ChangeSetID, Action: "changeset.created", Limit: 1}
	created, err := c.store.ListAuditEvents(ctx, filter)
	if err != nil {
		return err
	}
	if len(created) > 0 {
		doc.Proposal = receiptRef(created[0])
		doc.ProposedBy, err = auditPrincipal(created[0])
		if err != nil {
			return err
		}
	}
	pending := map[string]*Obligation{}
	for i := range doc.Obligations {
		o := &doc.Obligations[i]
		if o.ResponseID != "" {
			pending[o.ResponseID] = o
		}
	}
	filter.Action, filter.Limit = "changeset.acknowledged", 100
	for len(pending) > 0 {
		events, err := c.store.ListAuditEvents(ctx, filter)
		if err != nil {
			return err
		}
		for _, e := range events {
			id, _ := e.Payload["acknowledgment_id"].(string)
			o := pending[id]
			if o == nil || e.Payload["consumer_service_id"] != o.ConsumerID || e.Payload["consumer_team_id"] != o.OwnerTeamID || e.Payload["response"] != string(o.Response) {
				continue
			}
			o.ResponseEventID = e.ID
			if proofs := e.Payload["attestations"]; proofs != nil {
				raw, err := json.Marshal(proofs)
				if err != nil {
					return err
				}
				if err := json.Unmarshal(raw, &o.Attestations); err != nil {
					return err
				}
				o.PreviousResponseID, _ = e.Payload["previous_acknowledgment_id"].(string)
			}
			o.AuthenticatedBy, err = auditPrincipal(e)
			if err != nil {
				return err
			}
			delete(pending, id)
		}
		if len(events) < filter.Limit {
			break
		}
		filter.Offset += len(events)
	}
	return nil
}

func obligations(consumers []domain.AffectedService, acks []domain.Acknowledgment) []Obligation {
	byID := make(map[string]domain.Acknowledgment, len(acks))
	for _, ack := range acks {
		byID[ack.ConsumerServiceID] = ack
	}
	out := make([]Obligation, 0, len(consumers))
	for _, svc := range consumers {
		o := Obligation{ConsumerID: svc.ServiceID, Consumer: svc.ServiceName, OwnerTeamID: svc.OwnerTeamID, Blocking: svc.Blocking, Requirements: svc.Requirements}
		if ack, ok := byID[svc.ServiceID]; ok {
			o.Response, o.ResponseID, o.RespondedAt = ack.Response, ack.ID, &ack.RespondedAt
			o.Satisfied = ack.Response.Consents() && ack.ConsumerTeamID == svc.OwnerTeamID
		}
		out = append(out, o)
	}
	return out
}

func releaseInterfaces(changes []domain.InterfaceChange, contracts []domain.Contract, baselineIDs map[string]string) ([]ReleaseInterface, error) {
	out := make([]ReleaseInterface, 0, len(changes))
	if len(contracts) > 0 && len(changes) != len(contracts) {
		return nil, fmt.Errorf("release contract count mismatch")
	}
	for i, ch := range changes {
		item := ReleaseInterface{ReviewBuild: hasBuildReview(ch.Diff), ID: ch.InterfaceID, Name: ch.InterfaceName, Protocol: ch.Protocol, CompatibilityMode: ch.CompatibilityMode,
			BaselineContractID: baselineIDs[ch.InterfaceName], BaselineVersion: ch.CurrentVersion, Version: ch.ProposedVersion, SourceSHA256: checksum([]byte(ch.RawSpec)), Breaking: ch.Diff.IsBreaking}
		if ch.Guarantees != nil {
			b, err := json.Marshal(ch.Guarantees)
			if err != nil {
				return nil, err
			}
			item.GuaranteesSHA256 = checksum(b)
		}
		if len(contracts) > 0 {
			item.ID, item.ContractID = contracts[i].InterfaceID, contracts[i].ID
		}
		out = append(out, item)
	}
	return out, nil
}

func (c *Coordinator) recordRelease(ctx context.Context, svc *domain.Service, csID, commit string, check *CheckResult, changes []domain.InterfaceChange, contracts []domain.Contract, ev *domain.AuditEvent) (*ReceiptRef, error) {
	if check == nil || check.Evidence == nil {
		return nil, fmt.Errorf("release evidence unavailable")
	}
	var acks []domain.Acknowledgment
	var err error
	if csID != "" && len(contracts) > 0 {
		acks, err = c.store.ListAcknowledgments(ctx, csID)
		if err != nil {
			return nil, err
		}
	}
	ifaces, err := releaseInterfaces(changes, contracts, check.baselineIDs)
	if err != nil {
		return nil, err
	}
	ev.ID, ev.OccurredAt = uuid.NewString(), time.Now().UTC()
	doc := ReleaseDocument{
		Version: 1, ID: ev.ID, RecordedAt: ev.OccurredAt, ServiceID: svc.ID, Service: svc.Name, Environment: svc.Environment, OwnerTeamID: svc.OwnerTeamID,
		ChangeSetID: csID, CommitSHA: commit, Interfaces: ifaces, Obligations: obligations(check.AffectedServices, acks),
		CoverageGaps: check.CoverageGaps, Evidence: *check.Evidence,
	}
	if p, ok := domain.Caller(ctx); ok {
		doc.AuthenticatedBy = &p
	}
	switch ev.Action {
	case "changeset.created":
		doc.Phase, doc.Decision = "proposed", "pending"
	case "changeset.published":
		doc.Phase, doc.Decision = "published", "approved"
		doc.FinalizationToken, _ = ev.Payload["finalization_token"].(string)
	case "contract.published":
		doc.Phase, doc.Decision = "published", "automatic"
	case "changeset.force_published", "contract.force_published":
		doc.Phase, doc.Decision = "published", "overridden"
	default:
		return nil, fmt.Errorf("unsupported release event %q", ev.Action)
	}
	if doc.Phase == "published" && csID != "" {
		if err := c.linkReview(ctx, &doc); err != nil {
			return nil, err
		}
	}
	for i, o := range doc.Obligations {
		if o.Response == domain.AckReady && doc.FinalizationToken == "" {
			// A force publication can bypass the producer confirmation,
			// but cannot turn conditional consent into an approval.
			doc.Obligations[i].Satisfied = false
		}
	}
	if doc.Decision == "approved" && (len(doc.CoverageGaps) > 0 || slices.ContainsFunc(doc.Obligations, func(o Obligation) bool { return o.Blocking && !o.Satisfied })) {
		return nil, domain.Conflict("CHANGESET_IMPACT_CHANGED", "An approval does not match the current consumer team. Refresh the review.")
	}
	if doc.Decision == "approved" {
		for _, o := range doc.Obligations {
			if o.Satisfied {
				if err := doc.verifyRecordedChecks(o); err != nil {
					return nil, err
				}
			}
		}
	}
	raw, err := json.Marshal(doc)
	if err != nil {
		return nil, err
	}
	ref := &ReceiptRef{ID: ev.ID, SHA256: checksum(raw)}
	ev.Payload["receipt_sha256"] = ref.SHA256
	if err := c.store.AppendAuditEvent(ctx, ev); err != nil {
		return nil, err
	}
	ids := make([]string, 0, len(contracts))
	for _, contract := range contracts {
		ids = append(ids, contract.ID)
	}
	err = c.store.AppendRelease(ctx, store.ReleaseRecord{ID: ref.ID, ChangeSetID: csID, Phase: doc.Phase, SHA256: ref.SHA256, Document: string(raw)}, ids)
	if err != nil {
		return nil, err
	}
	return ref, nil
}

// GetReceipt never reconstructs historical decisions from today's topology.
func (c *Coordinator) GetReceipt(ctx context.Context, lookup store.ReleaseLookup) (*ReleaseReceipt, error) {
	// Never return a pending proposal to a caller looking for a publication.
	if lookup.ChangeSetID != "" && lookup.Phase == "" {
		lookup.Phase = "published"
	}
	record, err := c.store.GetRelease(ctx, lookup)
	if err != nil {
		return nil, err
	}
	var doc ReleaseDocument
	raw := []byte(record.Document)
	if checksum(raw) != record.SHA256 || json.Unmarshal(raw, &doc) != nil || doc.Version != 1 ||
		doc.ID != record.ID || doc.Phase != record.Phase || doc.ChangeSetID != record.ChangeSetID ||
		(lookup.ContractID != "" && !slices.ContainsFunc(doc.Interfaces, func(i ReleaseInterface) bool { return i.ContractID == lookup.ContractID })) {
		return nil, domain.Conflict("RECEIPT_INVALID", "The stored release evidence could not be verified.")
	}
	return &ReleaseReceipt{ReceiptRef: ReceiptRef{ID: record.ID, SHA256: record.SHA256}, Document: doc}, nil
}
