package coordinator

import (
	"context"
	"errors"
	"math"
	"time"

	"github.com/ashita-ai/tessera/internal/domain"
	"github.com/ashita-ai/tessera/internal/store"
)

// Transition explains one publication compared directly to the contracts
// supplied by the deployer. Its digest is a precondition
// for opening a review. It never grants consent or authorizes deployment.
type Transition struct {
	BreakingCoverage    *BreakingCoverage `json:"breaking_coverage,omitempty"`
	ScopeSHA256         string            `json:"scope_sha256"`
	Receipt             ReceiptRef        `json:"receipt"`
	ContractID          string            `json:"contract_id"`
	ServiceID           string            `json:"service_id"`
	Environment         string            `json:"environment"`
	CheckedAt           time.Time         `json:"checked_at"`
	PublicationDecision string            `json:"publication_decision"`
	BaselinesMatch      bool              `json:"matches_publication_baselines"`
	Interfaces          []TransitionPair  `json:"interfaces"`
	Breaking            int               `json:"breaking_changes"`
	Findings            []CheckFinding    `json:"findings"`
	Consumers           []CheckConsumer   `json:"consumers"`
	Blocking            int               `json:"blocking_consumers"`
	Signed              int               `json:"signed_conditions"`
	Gaps                []string          `json:"coverage_gaps,omitempty"`
	Evidence            ReleaseEvidence   `json:"evidence"`
}

type TransitionPair struct {
	ID           string `json:"interface_id"`
	Name         string `json:"name"`
	From         string `json:"from_contract_id,omitempty"`
	ReviewedFrom string `json:"reviewed_from_contract_id,omitempty"`
	To           string `json:"to_contract_id"`
	Breaking     bool   `json:"breaking"`
}

// DeploymentTransition reads the same active group, engines, guarantees
// and consumer rules as ReleaseStatusFrom, replacing only the starting
// contracts. A changed baseline remains a deployment hold in that gate.
func (c *Coordinator) DeploymentTransition(ctx context.Context, contract string, from DeploymentBaselines) (*Transition, error) {
	if contract == "" || !from.Specified() {
		return nil, domain.InvalidInput("Supply the target contract and a deployment baseline for every published interface.")
	}
	return readSnapshot(ctx, c, func(tx *Coordinator) (*Transition, error) {
		r, err := tx.GetReceipt(ctx, store.ReleaseLookup{ContractID: contract})
		if err != nil {
			return nil, err
		}
		comparison, err := tx.compareRollout(ctx, contract, r, from)
		if err != nil {
			return nil, err
		}
		return &comparison.Transition, nil
	})
}

type rolloutComparison struct {
	Transition
	interfaces []ReleaseInterface
	affected   []domain.AffectedService
}

// Use the same direct comparison for an agent's preview, the producer's
// request, each consumer response and the last check before deployment.
func (tx *Coordinator) compareRollout(ctx context.Context, contract string, r *ReleaseReceipt, from DeploymentBaselines) (*rolloutComparison, error) {
	d := r.Document
	var status ReleaseStatus
	if err := tx.checkActive(ctx, d, &status); err != nil {
		return nil, err
	}
	if len(status.Holds) > 0 {
		return nil, domain.Conflict("RELEASE_CHANGED", "The producer or active publication has changed. Check section=current without deployment pins.")
	}
	inputs, err := tx.deployedContracts(ctx, d, from)
	if err != nil {
		return nil, err
	}
	res := &Transition{Receipt: r.ReceiptRef, ContractID: contract, ServiceID: d.ServiceID, Environment: d.Environment, CheckedAt: time.Now().UTC(), PublicationDecision: d.Decision, BaselinesMatch: true}
	var changes []domain.InterfaceChange
	proposed := proposedOperations{}
	var interfaces []ReleaseInterface
	var checked []CheckedInterface
	for _, i := range d.Interfaces {
		pair := TransitionPair{ID: i.ID, Name: i.Name, ReviewedFrom: i.BaselineContractID, To: i.ContractID}
		i.BaselineContractID, i.BaselineVersion = "", ""
		if old := inputs[i.ID]; old != nil {
			i.BaselineContractID, i.BaselineVersion = old.ID, old.Version
			pair.From = old.ID
		}
		if pair.ReviewedFrom != pair.From {
			res.BaselinesMatch = false
		}
		ch, _, err := tx.publishedTransition(ctx, d.ServiceID, i, proposed)
		if err != nil {
			return nil, err
		}
		i.Breaking = ch.Diff.IsBreaking
		interfaces = append(interfaces, i)
		item := CheckedInterface{ReleaseInterface: i}
		if old := inputs[i.ID]; old != nil {
			item.BaselineSourceSHA256 = checksum([]byte(old.RawSpec))
		}
		checked = append(checked, item)
		pair.Breaking = ch.Diff.IsBreaking
		res.Interfaces = append(res.Interfaces, pair)
		changes = append(changes, ch)
	}
	current, evidence, err := tx.computeAffectedServices(ctx, d.ServiceID, changes, inputs, proposed)
	if err != nil {
		return nil, err
	}
	res.Findings, res.Breaking, _ = checkFindings(changes, math.MaxInt)
	res.Consumers, res.Blocking, res.Signed = checkConsumers(current)
	res.Gaps = evidence.gaps
	res.BreakingCoverage = evidence.breaking
	res.Evidence = evidence.release
	res.Evidence.HasActiveDependencies = evidence.hasDependencies
	res.Evidence.HasObservedTraffic = evidence.hasTraffic
	res.Evidence.UnknownCallers = tx.unknownCallers(res.Breaking != 0, evidence)

	// Counts and dates may change while the consumer runs tests.
	// Keep the full diff, resolved versions and approval scope pinned.
	res.ScopeSHA256, err = checkToken(CheckResult{ServiceID: d.ServiceID, CheckedInterfaces: checked, Changes: changes, AffectedServices: current, CoverageGaps: evidence.gaps}, &domain.Service{OwnerTeamID: d.OwnerTeamID, Environment: d.Environment}, false, nil)
	if err != nil {
		return nil, err
	}
	return &rolloutComparison{Transition: *res, interfaces: interfaces, affected: current}, nil
}

func (c *Coordinator) deployedContracts(ctx context.Context, d ReleaseDocument, from DeploymentBaselines) (map[string]*domain.Contract, error) {
	invalid := domain.InvalidInput("Use one distinct deployment contract ID per published interface or its name for a first publication.")
	if len(from.ContractIDs)+len(from.InitialInterfaces) != len(d.Interfaces) {
		return nil, invalid
	}
	names := map[string]string{}
	for _, i := range d.Interfaces {
		names[i.ID] = i.Name
	}
	inputs := map[string]*domain.Contract{}
	for _, id := range from.ContractIDs {
		if id == "" {
			return nil, invalid
		}
		v, err := c.store.GetContract(ctx, id)
		if errors.Is(err, domain.ErrNotFound) {
			return nil, invalid
		}
		if err != nil {
			return nil, err
		}
		if v.ServiceID != d.ServiceID || names[v.InterfaceID] == "" {
			return nil, invalid
		}
		inputs[v.InterfaceID] = v
		delete(names, v.InterfaceID)
	}
	for _, name := range from.InitialInterfaces {
		if name == "" {
			return nil, invalid
		}
		for id, left := range names {
			if left == name {
				inputs[id] = nil
				delete(names, id)
				break
			}
		}
	}
	if len(names) != 0 {
		return nil, invalid
	}
	return inputs, nil
}
