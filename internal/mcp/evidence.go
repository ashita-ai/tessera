package mcp

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"time"

	"github.com/ashita-ai/tessera/internal/domain"
	"github.com/ashita-ai/tessera/internal/store"
	"github.com/ashita-ai/tessera/internal/topology"
)

// GetServiceByOTelName returns a single row even when several environments
// share a name. Do not silently choose a different baseline for a dry run.
func resolveService(ctx context.Context, st store.Store, ref, environment string) (*domain.Service, error) {
	if svc, err := st.GetService(ctx, ref); err == nil {
		if environment != "" && svc.Environment != environment {
			return nil, domain.InvalidInput("The service ID belongs to a different environment. Verify the ID with tessera_service_map.")
		}
		return svc, nil
	} else if !errors.Is(err, domain.ErrNotFound) {
		return nil, err
	}
	var found *domain.Service
	f := store.ServiceFilter{Query: ref, Environment: environment, Limit: 200}
	for {
		page, err := st.ListServices(ctx, f)
		if err != nil {
			return nil, err
		}
		for _, svc := range page {
			if svc.Name != ref && svc.OTelServiceName != ref {
				continue
			}
			if found != nil {
				return nil, domain.InvalidInput(fmt.Sprintf("Multiple services match %q. Specify environment or use the exact ID from tessera_service_map.", ref))
			}
			found = &svc
		}
		if len(page) < f.Limit {
			break
		}
		f.Offset += len(page)
	}
	if found == nil {
		return nil, domain.NotFound("service", ref)
	}
	return found, nil
}

type inspection struct {
	ServiceID         string             `json:"service_id"`
	ServiceName       string             `json:"service_name"`
	Environment       string             `json:"environment"`
	OwnerTeamID       string             `json:"owner_team_id,omitempty"`
	OwnerTeamName     string             `json:"owner_team_name,omitempty"`
	Interfaces        []surface          `json:"interfaces"`
	Dependencies      []consumerEvidence `json:"dependencies"`
	TotalDependencies int                `json:"total_dependencies"`
	NextOffset        *int               `json:"next_offset,omitempty"`
	Unknowns          []string           `json:"unknowns"`
}

type surface struct {
	InterfaceID       string                   `json:"interface_id"`
	InterfaceName     string                   `json:"interface_name"`
	Protocol          domain.Protocol          `json:"protocol"`
	CompatibilityMode domain.CompatibilityMode `json:"compatibility_mode"`
	ActiveContractID  string                   `json:"active_contract_id"`
	Version           string                   `json:"version,omitempty"`
	OperationKeys     []string                 `json:"operation_keys"`
}

type consumerEvidence struct {
	ConsumerServiceID   string                  `json:"consumer_service_id"`
	ConsumerServiceName string                  `json:"consumer_service_name"`
	InterfaceID         string                  `json:"interface_id,omitempty"`
	OperationKey        string                  `json:"operation_key"`
	Source              domain.DependencySource `json:"source"`
	Status              domain.DependencyStatus `json:"status"`
	UsedFields          []string                `json:"used_fields,omitempty"`
	CallSite            string                  `json:"call_site,omitempty"`
	ObservedCalls       int64                   `json:"observed_calls"`
	LastSeenAt          time.Time               `json:"last_seen_at,omitzero"`
}

func inspectService(ctx context.Context, st store.Store, id string, limit, offset int) (*inspection, error) {
	out := &inspection{Interfaces: []surface{}, Dependencies: []consumerEvidence{}, Unknowns: []string{}}
	err := st.WithSnapshot(ctx, func(snapshot store.Store) error {
		svc, err := snapshot.GetService(ctx, id)
		if err != nil {
			return err
		}
		out.ServiceID, out.ServiceName, out.Environment = svc.ID, svc.Name, svc.Environment
		out.OwnerTeamID, out.OwnerTeamName = svc.OwnerTeamID, svc.OwnerTeamName
		if svc.OwnerTeamID == "" {
			out.Unknowns = append(out.Unknowns, "No owner team is recorded.")
		}
		ifaces, err := snapshot.ListInterfacesByService(ctx, id)
		if err != nil {
			return err
		}
		if len(ifaces) == 0 {
			out.Unknowns = append(out.Unknowns, "No interfaces are registered. Import the active contracts before checking compatibility.")
		}
		for _, iface := range ifaces {
			item := surface{
				InterfaceID: iface.ID, InterfaceName: iface.Name, Protocol: iface.Protocol,
				CompatibilityMode: iface.CompatibilityMode, ActiveContractID: iface.ActiveContractID,
				OperationKeys: []string{},
			}
			if iface.ActiveContractID == "" {
				out.Unknowns = append(out.Unknowns, fmt.Sprintf("No active baseline for interface %q.", iface.Name))
			} else {
				c, err := snapshot.GetContract(ctx, iface.ActiveContractID)
				if err != nil {
					return err
				}
				item.Version = c.Version
				for _, op := range c.Operations {
					item.OperationKeys = append(item.OperationKeys, op.Key)
				}
				slices.Sort(item.OperationKeys)
			}
			out.Interfaces = append(out.Interfaces, item)
		}
		deps, err := snapshot.ListDependencies(ctx, "", id)
		if err != nil {
			return err
		}
		var observed, wildcard, unknownFields, stale bool
		for _, d := range deps {
			if d.Status == domain.DepRejected {
				continue
			}
			observed = observed || d.Source == domain.SourceOTLP && d.CallCount > 0
			wildcard = wildcard || d.OperationKey == "*"
			unknownFields = unknownFields || len(d.UsedFields) == 0
			stale = stale || d.Status == domain.DepStale || d.Status == domain.DepUnverified
			out.TotalDependencies++
			if out.TotalDependencies <= offset || len(out.Dependencies) >= limit {
				continue
			}
			out.Dependencies = append(out.Dependencies, consumerEvidence{
				ConsumerServiceID: d.ConsumerServiceID, ConsumerServiceName: d.ConsumerServiceName, InterfaceID: d.InterfaceID, OperationKey: d.OperationKey,
				Source: d.Source, Status: d.Status, UsedFields: d.UsedFields, CallSite: d.CallSite, ObservedCalls: d.CallCount, LastSeenAt: d.LastSeenAt,
			})
		}
		if next := offset + len(out.Dependencies); next < out.TotalDependencies {
			out.NextOffset = &next
		}
		if out.TotalDependencies == 0 {
			out.Unknowns = append(out.Unknowns, "No known consumer dependencies. External or uninstrumented callers may exist.")
		} else if !observed {
			out.Unknowns = append(out.Unknowns, "No OTLP calls attributed to these consumers. Verify traffic coverage.")
		}
		if wildcard {
			out.Unknowns = append(out.Unknowns, "Wildcard dependencies do not establish which operation a consumer calls.")
		}
		if unknownFields {
			out.Unknowns = append(out.Unknowns, "Some dependencies lack used_fields. Verify actual field usage with the consumer.")
		}
		if stale {
			out.Unknowns = append(out.Unknowns, "Stale or unverified dependencies require confirmation.")
		}
		return nil
	})
	return out, err
}

type blastReport struct {
	*topology.BlastRadiusResult
	MatchingInterfaces []string `json:"matching_interfaces,omitempty"`
	Unknowns           []string `json:"unknowns"`
}

func blastRadius(ctx context.Context, st store.Store, id, op string, depth int) (*blastReport, error) {
	out := &blastReport{Unknowns: []string{}}
	err := st.WithSnapshot(ctx, func(snapshot store.Store) error {
		r, err := topology.NewGraphBuilder(snapshot).BlastRadius(ctx, id, op, depth)
		if err != nil {
			return err
		}
		out.BlastRadiusResult = r
		if op != "" && op != "*" {
			ifaces, err := snapshot.ListInterfacesByService(ctx, id)
			if err != nil {
				return err
			}
			contracts, err := snapshot.ActiveContractSummaries(ctx, []string{id})
			if err != nil {
				return err
			}
			matches := make(map[string]bool)
			for _, c := range contracts[id] {
				matches[c.InterfaceID] = slices.Contains(c.OperationKeys, op)
			}
			for _, iface := range ifaces {
				if matches[iface.ID] {
					out.MatchingInterfaces = append(out.MatchingInterfaces, iface.Name)
				}
			}
			if len(out.MatchingInterfaces) == 0 {
				out.Unknowns = append(out.Unknowns, "No active contract lists this exact operation. Verify the key with tessera_inspect_service.")
			} else if len(out.MatchingInterfaces) > 1 {
				out.Unknowns = append(out.Unknowns, "Multiple interfaces expose this operation. Matches may apply to different interfaces.")
			}
			for _, hop := range r.ImpactedServices {
				if hop.Depth == 1 && slices.Contains(hop.Operations, "*") {
					out.Unknowns = append(out.Unknowns, "Wildcard dependencies may match even if the consumer never calls this operation.")
					break
				}
			}
		}
		if r.TotalServices == 0 {
			out.Unknowns = append(out.Unknowns, "No matching dependencies. This does not establish that the change is safe.")
		} else if !slices.ContainsFunc(r.ImpactedServices, func(h topology.BlastRadiusHop) bool {
			return h.Depth == 1 && h.ObservedCalls > 0
		}) {
			out.Unknowns = append(out.Unknowns, "No observed calls on the direct dependencies. Verify traffic coverage.")
		}
		return nil
	})
	return out, err
}
