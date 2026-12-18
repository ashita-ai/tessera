package coordinator

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strings"

	"github.com/ashita-ai/tessera/internal/domain"
	"github.com/ashita-ai/tessera/internal/store"
)

// AgreementTerms describes a single active declaration, independently of a
// particular contract transition. The operation must still exist. Its current
// contract ID, labels, samples and timestamps are deliberately outside the pin.
// Treat the v1 JSON field order and omission rules as part of the wire format.
type AgreementTerms struct {
	Version             int                      `json:"version"`
	DeclarationID       string                   `json:"declaration_id"`
	ProducerID          string                   `json:"producer_id"`
	ProducerTeam        string                   `json:"producer_team_id"`
	ProducerEnvironment string                   `json:"producer_environment"`
	ConsumerID          string                   `json:"consumer_id"`
	ConsumerTeam        string                   `json:"consumer_team_id"`
	ConsumerEnvironment string                   `json:"consumer_environment"`
	InterfaceID         string                   `json:"interface_id"`
	Protocol            domain.Protocol          `json:"protocol"`
	Operation           string                   `json:"operation"`
	UsedFields          []string                 `json:"used_fields"`
	PinnedVersion       string                   `json:"pinned_version,omitempty"`
	Condition           *domain.ReleaseCondition `json:"release_condition,omitempty"`
}

type StandingAgreement struct {
	Terms  AgreementTerms `json:"terms"`
	SHA256 string         `json:"sha256"`
}

func (a AgreementTerms) digest() string {
	b, _ := json.Marshal(a)
	return checksum(b)
}

// Valid also protects older clients against hashing a newer schema after
// silently dropping its unknown terms.
func (a StandingAgreement) Valid(id string) bool {
	t := a.Terms
	return t.Version == 1 && t.DeclarationID == id && id != "" && t.ProducerID != "" && t.ConsumerID != "" &&
		t.InterfaceID != "" && t.Protocol != "" && t.Operation != "" && t.Operation != "*" && t.UsedFields != nil &&
		(t.Condition == nil || t.Condition.Valid()) && a.SHA256 == t.digest()
}

// MaxAgreements bounds the extra lookups in a single live gate.
const MaxAgreements = 32

var declarationID = regexp.MustCompile(`^[a-zA-Z0-9][a-zA-Z0-9._:-]{0,127}$`)

// ParseAgreementPins shares the independent deployment pin format across CLI
// and MCP. A second digest for one declaration must never replace the first.
func ParseAgreementPins(args []string) (map[string]string, error) {
	if len(args) > MaxAgreements {
		return nil, domain.InvalidInput(fmt.Sprintf("supply at most %d standing agreements", MaxAgreements))
	}
	pins := make(map[string]string, len(args))
	for _, pair := range args {
		id, digest, ok := strings.Cut(pair, "=")
		if !ok || !declarationID.MatchString(id) || !validDigest(digest) || pins[id] != "" {
			return nil, domain.InvalidInput("provide distinct DECLARATION_ID=SHA256 pairs from independently reviewed terms")
		}
		pins[id] = digest
	}
	return pins, nil
}

func (c *Coordinator) Agreement(ctx context.Context, id string) (*StandingAgreement, error) {
	return readSnapshot(ctx, c, func(tx *Coordinator) (*StandingAgreement, error) {
		decl, err := tx.store.GetDependency(ctx, id)
		if err != nil {
			return nil, err
		}
		scope, err := tx.agreementScope(ctx, decl.ProducerServiceID)
		if err != nil {
			return nil, err
		}
		return tx.agreement(ctx, scope, decl)
	})
}

type agreementScope struct {
	producer *domain.Service
	active   []store.ActiveContractSummary
}

func (c *Coordinator) agreementScope(ctx context.Context, producer string) (*agreementScope, error) {
	svc, err := c.store.GetService(ctx, producer)
	if err != nil {
		return nil, err
	}
	active, err := c.store.ActiveContractSummaries(ctx, []string{producer})
	if err != nil {
		return nil, err
	}
	return &agreementScope{producer: svc, active: active[producer]}, nil
}

func unavailableAgreement(id string) error {
	return domain.Conflict("AGREEMENT_UNAVAILABLE", fmt.Sprintf("Check declaration %q. It must be active and name an exact operation on a published interface of this producer.", id))
}

func (c *Coordinator) agreement(ctx context.Context, scope *agreementScope, d *domain.ServiceDependency) (*StandingAgreement, error) {
	p := scope.producer
	if d.ProducerServiceID != p.ID || d.Source != domain.SourceDeclared || d.Status != domain.DepActive ||
		d.InterfaceID == "" || d.OperationKey == "*" || strings.TrimSpace(d.OperationKey) == "" ||
		d.ReleaseCondition != nil && !d.ReleaseCondition.Valid() {
		return nil, unavailableAgreement(d.ID)
	}
	i := slices.IndexFunc(scope.active, func(a store.ActiveContractSummary) bool {
		return a.InterfaceID == d.InterfaceID && slices.Contains(a.OperationKeys, d.OperationKey)
	})
	if i < 0 {
		return nil, unavailableAgreement(d.ID)
	}
	reader, err := c.store.GetService(ctx, d.ConsumerServiceID)
	if err != nil {
		return nil, err
	}
	fields := append([]string{}, d.UsedFields...)
	slices.Sort(fields)
	t := AgreementTerms{
		Version: 1, DeclarationID: d.ID,
		ProducerID: p.ID, ProducerTeam: p.OwnerTeamID, ProducerEnvironment: p.Environment,
		ConsumerID: reader.ID, ConsumerTeam: reader.OwnerTeamID, ConsumerEnvironment: reader.Environment,
		InterfaceID: d.InterfaceID, Protocol: scope.active[i].Protocol, Operation: d.OperationKey,
		UsedFields: slices.Compact(fields), PinnedVersion: d.PinnedVersion, Condition: d.ReleaseCondition,
	}
	return &StandingAgreement{Terms: t, SHA256: t.digest()}, nil
}

// Include only requested digests and use the same read snapshot as the gate.
// The deployment client compares them with independently retained expectations.
func (c *Coordinator) agreementDigests(ctx context.Context, producer string, ids []string) (map[string]string, error) {
	if len(ids) == 0 {
		return nil, nil
	}
	if len(ids) > MaxAgreements {
		return nil, domain.InvalidInput(fmt.Sprintf("supply at most %d agreement_id values", MaxAgreements))
	}
	scope, err := c.agreementScope(ctx, producer)
	if err != nil {
		return nil, err
	}
	out := make(map[string]string, len(ids))
	for _, id := range ids {
		if strings.TrimSpace(id) == "" || len(id) > 128 || out[id] != "" {
			return nil, domain.InvalidInput("supply distinct declaration IDs in agreement_id")
		}
		d, err := c.store.GetDependency(ctx, id)
		if errors.Is(err, domain.ErrNotFound) {
			return nil, unavailableAgreement(id)
		}
		if err != nil {
			return nil, err
		}
		a, err := c.agreement(ctx, scope, d)
		if err != nil {
			return nil, err
		}
		out[id] = a.SHA256
	}
	return out, nil
}
