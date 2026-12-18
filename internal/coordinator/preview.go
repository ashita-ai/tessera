package coordinator

import (
	"context"
	"slices"
	"strings"

	"github.com/ashita-ai/tessera/internal/domain"
)

// OperationPreview models a single breaking edit. It deliberately has no
// version, approval token or publication verdict. Only Check can evaluate
// the actual diff, including effects on other operations.
type OperationPreview struct {
	Service   *domain.Service
	Interface domain.ServiceInterface
	Operation domain.Operation
	Affected  []domain.AffectedService
	Evidence  ReleaseEvidence
	Gaps      []string
}

// PreviewOperation uses the same active contracts and dependency resolution
// as publication. Requirements also apply if the exact edit is compatible.
func (c *Coordinator) PreviewOperation(ctx context.Context, service, iface, operation, field, expectedContract string) (*OperationPreview, error) {
	return readSnapshot(ctx, c, func(tx *Coordinator) (*OperationPreview, error) {
		if operation == "" || operation == "*" {
			return nil, domain.InvalidInput("provide an exact active operation key")
		}
		svc, err := tx.store.GetService(ctx, service)
		if err != nil {
			return nil, err
		}
		ifaces, err := tx.store.ListInterfacesByService(ctx, service)
		if err != nil {
			return nil, err
		}
		p := &OperationPreview{Service: svc}
		for _, candidate := range ifaces {
			if iface != "" && candidate.ID != iface {
				continue
			}
			if candidate.ActiveContractID == "" {
				continue
			}
			active, err := tx.store.GetContract(ctx, candidate.ActiveContractID)
			if err != nil {
				return nil, err
			}
			for _, op := range active.Operations {
				if op.Key != operation {
					continue
				}
				if p.Interface.ID != "" {
					return nil, domain.InvalidInput("operation is ambiguous. Select an interface_id from tessera_inspect_service section=operations")
				}
				p.Interface = candidate
				p.Operation = op
			}
		}
		if expectedContract != "" && expectedContract != p.Interface.ActiveContractID {
			return nil, domain.Conflict("PREVIEW_CHANGED", "Baseline or operation changed. Inspect the active interface again.")
		}
		if p.Interface.ID == "" {
			return nil, domain.InvalidInput("no matching operation on the selected active contracts. Check tessera_inspect_service section=operations")
		}
		diff := domain.DiffChange{Code: "OPERATION_REMOVED", Operation: operation, Path: operation, Direction: "operation", Severity: domain.SeverityBreaking}
		if field != "" {
			if p.Interface.Protocol != domain.ProtocolOpenAPI || strings.Contains(field, "*") || !slices.Contains(p.Operation.ResponseFields, field) {
				return nil, domain.InvalidInput("response_field must be an exact, non-wildcard OpenAPI field from section=response_fields")
			}
			diff.Code = "RESPONSE_FIELD_REMOVED"
			diff.FieldPath = field
			diff.Path = operation + ".response." + field
			diff.Direction = "response"
		}
		change := domain.InterfaceChange{InterfaceID: p.Interface.ID, InterfaceName: p.Interface.Name, Protocol: p.Interface.Protocol, Diff: domain.DiffResult{IsBreaking: true, BreakingCount: 1, Changes: []domain.DiffChange{diff}}}
		affected, ev, err := tx.computeAffectedServices(ctx, service, []domain.InterfaceChange{change}, nil, nil)
		if err != nil {
			return nil, err
		}
		p.Affected = affected
		p.Gaps = ev.gaps
		p.Evidence = ev.release
		p.Evidence.HasActiveDependencies = ev.hasDependencies
		p.Evidence.HasObservedTraffic = ev.hasTraffic
		p.Evidence.UnknownCallers = tx.unknownCallers(true, ev)
		return p, nil
	})
}
