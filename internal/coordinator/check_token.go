package coordinator

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"slices"
	"strings"

	"github.com/ashita-ai/tessera/internal/domain"
)

func activeID(contract *domain.Contract) string {
	if contract == nil {
		return ""
	}
	return contract.ID
}

// CheckResult includes resolved versions, policy, guarantees and diffs. Keep
// the input overrides too, so switching from inheritance to an explicit value
// cannot silently change the request even when today's verdict is identical.
type checkedInput struct {
	ActiveContractID   string
	CurrentMode        domain.CompatibilityMode
	SemverMode         domain.SemverMode
	RawHash            [sha256.Size]byte
	RequestedVersion   string
	RequestedMode      domain.CompatibilityMode
	PreserveGuarantees bool
}

func snapshotInput(sub InterfaceSubmission, iface *domain.ServiceInterface, active *domain.Contract) checkedInput {
	input := checkedInput{
		ActiveContractID:   activeID(active),
		RawHash:            sha256.Sum256([]byte(sub.RawSpec)),
		RequestedVersion:   sub.Version,
		RequestedMode:      sub.CompatibilityMode,
		PreserveGuarantees: sub.PreserveGuarantees,
	}
	if iface != nil {
		input.CurrentMode = iface.CompatibilityMode
		input.SemverMode = iface.SemverMode
	}
	return input
}

// The token is an optimistic precondition, never an authorization credential.
// It is deterministic across replicas and needs no server-side session. A
// producer can fill in the title, actor and source reference after the check.
func checkToken(result CheckResult, svc *domain.Service, force bool, inputs []checkedInput) (string, error) {
	result.Changes = slices.Clone(result.Changes)
	for i := range result.Changes {
		result.Changes[i].RawSpec = "" // Already covered by RawHash.
	}

	// Call counts are live and also influence display order. Ignore only
	// those changes, preserving ownership, operations, projections and gaps.
	result.AffectedServices = slices.Clone(result.AffectedServices)
	for i := range result.AffectedServices {
		result.AffectedServices[i].ObservedCalls = 0
	}
	slices.SortFunc(result.AffectedServices, func(a, b domain.AffectedService) int {
		return strings.Compare(a.ServiceID, b.ServiceID)
	})

	h := sha256.New()
	err := json.NewEncoder(h).Encode(struct {
		Result      CheckResult
		Inputs      []checkedInput
		OwnerTeamID string
		Environment string
		Force       bool
	}{result, inputs, svc.OwnerTeamID, svc.Environment, force})
	if err != nil {
		return "", fmt.Errorf("encode publication check: %w", err)
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}
