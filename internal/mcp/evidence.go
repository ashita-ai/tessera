package mcp

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"sort"
	"strings"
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

type compactGraphNode struct {
	ID                 string            `json:"id"`
	Name               string            `json:"name"`
	Environment        string            `json:"environment,omitempty"`
	Kind               domain.NodeKind   `json:"kind"`
	Language           string            `json:"language,omitempty"`
	TeamName           string            `json:"team_name,omitempty"`
	Protocols          []domain.Protocol `json:"protocols,omitempty"`
	InterfaceCount     int               `json:"interface_count,omitempty"`
	OperationCount     int               `json:"operation_count,omitempty"`
	ExposedRouteCount  int               `json:"exposed_route_count,omitempty"`
	WorkflowCount      int               `json:"workflow_count,omitempty"`
	TopicCount         int               `json:"topic_count,omitempty"`
	ConsumerCount      int               `json:"consumer_count,omitempty"`
	DependencyCount    int               `json:"dependency_count,omitempty"`
	IncomingOpCount    int               `json:"incoming_op_count,omitempty"`
	ObservedCalls      int64             `json:"observed_calls,omitempty"`
	HasPendingBreaking bool              `json:"has_pending_breaking,omitempty"`
	HasDrift           bool              `json:"has_drift,omitempty"`
}

type compactGraphEdge struct {
	DeclaredAll       bool     `json:"declared_wildcard,omitempty"`
	Unknown           bool     `json:"service_only,omitempty"`
	Samples           []mapKey `json:"scoped_samples,omitempty"`
	keys              []mapKey
	ConsumerID        string   `json:"consumer_id"`
	ConsumerName      string   `json:"consumer_name"`
	ProducerID        string   `json:"producer_id"`
	ProducerName      string   `json:"producer_name"`
	Sources           []string `json:"sources,omitempty"`
	OperationCount    int      `json:"operation_count"`
	SampleOperations  []string `json:"sample_operations,omitempty"`
	OmittedOperations int      `json:"omitted_operations,omitempty"`
	TotalCalls        int64    `json:"total_calls,omitempty"`
	CrossRepo         bool     `json:"cross_repo,omitempty"`
	Undeclared        bool     `json:"undeclared,omitempty"`
}

type serviceMapSummary struct {
	Nodes          []compactGraphNode `json:"nodes"`
	Edges          []compactGraphEdge `json:"edges"`
	TotalNodes     int                `json:"total_nodes"`
	TotalEdges     int                `json:"total_edges"`
	TotalOpLinks   int                `json:"total_op_links"`
	CompactSummary bool               `json:"compact_summary"`
}

func buildServiceMap(ctx context.Context, st store.Store, q mapRequest) (any, error) {
	graph := topology.NewGraphBuilder(st).WithContractKeysOnly()
	teamID, environment, serviceRef, kindFilter := q.Team, q.Environment, q.Service, q.Kind
	var focusID string
	if serviceRef != "" {
		svc, err := resolveService(ctx, st, serviceRef, environment)
		if err != nil {
			return nil, err
		}
		focusID = svc.ID
		if environment == "" {
			environment = svc.Environment
		}
	}
	full, err := graph.BuildServiceGraph(ctx, teamID, environment)
	if err != nil {
		return nil, err
	}

	nodes := full.Nodes
	edges := full.Edges

	if focusID != "" {
		keep := map[string]bool{focusID: true}
		var keptEdges []topology.GraphEdge
		for _, e := range edges {
			if e.ConsumerID == focusID || e.ProducerID == focusID {
				keep[e.ConsumerID] = true
				keep[e.ProducerID] = true
				keptEdges = append(keptEdges, e)
			}
		}
		var keptNodes []topology.GraphNode
		for _, n := range nodes {
			if keep[n.ID] {
				keptNodes = append(keptNodes, n)
			}
		}
		nodes, edges = keptNodes, keptEdges
	}

	if kindFilter != "" {
		want := domain.NodeKind(kindFilter)
		keep := make(map[string]bool, len(nodes))
		var keptNodes []topology.GraphNode
		for _, n := range nodes {
			if n.Kind == want || (focusID != "" && n.ID == focusID) {
				keep[n.ID] = true
				keptNodes = append(keptNodes, n)
			}
		}
		var keptEdges []topology.GraphEdge
		for _, e := range edges {
			if keep[e.ConsumerID] && keep[e.ProducerID] {
				keptEdges = append(keptEdges, e)
			}
		}
		nodes, edges = keptNodes, keptEdges
	}

	// Counts must describe the graph returned after all filters. Edges
	// are unique per pair, so only operation evidence needs deduplication.
	index := map[string]*topology.GraphNode{}
	for i := range nodes {
		n := &nodes[i]
		n.ConsumerCount, n.DependencyCount, n.IncomingOpCount = 0, 0, 0
		index[n.ID] = n
	}
	keys := make([][]mapKey, len(edges))
	all := make([]bool, len(edges))
	for i, e := range edges {
		keys[i], all[i] = edgeKeys(e)
		index[e.ConsumerID].DependencyCount++
		index[e.ProducerID].ConsumerCount++
		index[e.ProducerID].IncomingOpCount += len(keys[i])
	}
	if q.Full {
		if nodes == nil {
			nodes = []topology.GraphNode{}
		}
		if edges == nil {
			edges = []topology.GraphEdge{}
		}
		return &topology.ServiceGraph{Nodes: nodes, Edges: edges}, nil
	}

	out := &serviceMapSummary{
		Nodes:          make([]compactGraphNode, 0, len(nodes)),
		Edges:          make([]compactGraphEdge, 0, len(edges)),
		TotalNodes:     len(nodes),
		TotalEdges:     len(edges),
		CompactSummary: true,
	}
	for _, n := range nodes {
		out.Nodes = append(out.Nodes, compactGraphNode{
			ID:                 n.ID,
			Name:               n.Name,
			Environment:        n.Environment,
			Kind:               n.Kind,
			Language:           n.Language,
			TeamName:           n.TeamName,
			Protocols:          n.Protocols,
			InterfaceCount:     n.InterfaceCount,
			OperationCount:     n.OperationCount,
			ExposedRouteCount:  n.ExposedRouteCount,
			WorkflowCount:      n.WorkflowCount,
			TopicCount:         n.TopicCount,
			ConsumerCount:      n.ConsumerCount,
			DependencyCount:    n.DependencyCount,
			IncomingOpCount:    n.IncomingOpCount,
			ObservedCalls:      n.ObservedCalls,
			HasPendingBreaking: n.HasPendingBreaking,
			HasDrift:           n.HasDrift,
		})
	}
	const maxSampleOps = 3
	for i, e := range edges {
		exact := keys[i]
		opCount := len(exact)
		out.TotalOpLinks += opCount
		var samples []string
		var scoped []mapKey
		omitted := max(0, len(exact)-maxSampleOps)
		if q.Section != "" {
			scoped = slices.Clone(exact[:len(exact)-omitted])
			for i := range scoped {
				sample := &scoped[i]
				if len(sample.Interfaces) > maxSampleOps {
					sample.Omitted = len(sample.Interfaces) - maxSampleOps
					sample.Interfaces = sample.Interfaces[:maxSampleOps]
				}
			}
		} else {
			for _, k := range exact[:len(exact)-omitted] {
				samples = append(samples, k.Operation)
			}
			if opCount == 0 {
				samples = []string{"*"}
			}
		}
		out.Edges = append(out.Edges, compactGraphEdge{
			keys: exact, Samples: scoped, DeclaredAll: all[i], Unknown: q.Section != "" && !all[i] && opCount == 0,
			ConsumerID:        e.ConsumerID,
			ConsumerName:      e.ConsumerName,
			ProducerID:        e.ProducerID,
			ProducerName:      e.ProducerName,
			Sources:           e.Sources,
			OperationCount:    opCount,
			SampleOperations:  samples,
			OmittedOperations: omitted,
			TotalCalls:        e.TotalCalls,
			CrossRepo:         e.CrossRepo,
			Undeclared:        e.Undeclared,
		})
	}
	if q.Section != "" {
		q.Service = focusID
		q.Environment = environment
		return pageMap(q, out)
	}
	return out, nil
}

type consumerRollup struct {
	ConsumerServiceID   string   `json:"consumer_service_id"`
	ConsumerServiceName string   `json:"consumer_service_name"`
	OperationCount      int      `json:"operation_count"`
	SampleOperations    []string `json:"sample_operations,omitempty"`
	OmittedOperations   int      `json:"omitted_operations,omitempty"`
}

type inspection struct {
	ServiceID         string             `json:"service_id"`
	ServiceName       string             `json:"service_name"`
	Environment       string             `json:"environment"`
	OwnerTeamID       string             `json:"owner_team_id,omitempty"`
	OwnerTeamName     string             `json:"owner_team_name,omitempty"`
	Interfaces        []surface          `json:"interfaces"`
	Consumers         []consumerRollup   `json:"consumers,omitempty"`
	Dependencies      []consumerEvidence `json:"dependencies"`
	TotalDependencies int                `json:"total_dependencies"`
	NextOffset        *int               `json:"next_offset,omitempty"`
	Unknowns          []string           `json:"unknowns"`
}

type surfaceHeader struct {
	InterfaceID       string                   `json:"interface_id"`
	InterfaceName     string                   `json:"interface_name"`
	Protocol          domain.Protocol          `json:"protocol"`
	CompatibilityMode domain.CompatibilityMode `json:"compatibility_mode"`
	ActiveContractID  string                   `json:"active_contract_id"`
	Version           string                   `json:"version,omitempty"`
	TotalOperations   int                      `json:"total_operations"`
}

type surface struct {
	surfaceHeader
	OperationKeys     []string `json:"operation_keys"`
	OmittedOperations int      `json:"omitted_operations,omitempty"`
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
	LinkedServerSpans   int64                   `json:"linked_server_spans,omitempty"`
	LastLinkedAt        *time.Time              `json:"last_linked_at,omitempty"`
	LastSeenAt          time.Time               `json:"last_seen_at,omitzero"`
}

// Read owner, active baselines and direct incoming links in a single
// snapshot. Both the combined response and individual sections use it.
func readInspection(ctx context.Context, st store.Store, id, filterLower string, maxOps int) (*inspection, []domain.ServiceDependency, error) {
	out := &inspection{Interfaces: []surface{}, Dependencies: []consumerEvidence{}, Unknowns: []string{}}
	var deps []domain.ServiceDependency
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
				surfaceHeader: surfaceHeader{
					InterfaceID: iface.ID, InterfaceName: iface.Name, Protocol: iface.Protocol,
					CompatibilityMode: iface.CompatibilityMode, ActiveContractID: iface.ActiveContractID,
				},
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
					if filterLower != "" && !strings.Contains(strings.ToLower(op.Key), filterLower) {
						continue
					}
					item.OperationKeys = append(item.OperationKeys, op.Key)
				}
				slices.Sort(item.OperationKeys)
				item.TotalOperations = len(item.OperationKeys)
				if maxOps > 0 && len(item.OperationKeys) > maxOps {
					item.OmittedOperations = len(item.OperationKeys) - maxOps
					item.OperationKeys = item.OperationKeys[:maxOps]
				}
			}
			out.Interfaces = append(out.Interfaces, item)
		}
		deps, err = snapshot.ListDependencies(ctx, "", id)
		if err != nil {
			return err
		}

		return topology.AnnotateDeclarations(ctx, snapshot, deps)
	})
	return out, deps, err
}

func inspectService(ctx context.Context, st store.Store, id string, limit, offset int, opFilter string, maxOps int) (*inspection, error) {
	filterLower := strings.ToLower(strings.TrimSpace(opFilter))
	out, deps, err := readInspection(ctx, st, id, filterLower, maxOps)
	if err != nil {
		return nil, err
	}
	type rollupAcc struct {
		id       string
		name     string
		exactOps map[string]struct{}
		wildcard bool
	}
	rollups := make(map[string]*rollupAcc)
	var observed, wildcard, unknownFields, stale bool
	for _, d := range deps {
		if d.Status == domain.DepRejected {
			continue
		}
		if d.Source == domain.SourceOTLP {
			d.OperationKey = d.ContractOperationKey
			if d.OperationKey == "" {
				d.OperationKey = "*"
			}
		}
		if filterLower != "" && d.OperationKey != "*" && !strings.Contains(strings.ToLower(d.OperationKey), filterLower) {
			continue
		}
		observed = observed || d.Source == domain.SourceOTLP && d.CallCount > 0
		wildcard = wildcard || d.OperationKey == "*"
		unknownFields = unknownFields || len(d.UsedFields) == 0
		stale = stale || d.Status == domain.DepStale || d.Status == domain.DepUnverified

		acc := rollups[d.ConsumerServiceID]
		if acc == nil {
			acc = &rollupAcc{id: d.ConsumerServiceID, name: d.ConsumerServiceName, exactOps: make(map[string]struct{})}
			rollups[d.ConsumerServiceID] = acc
		}
		if d.OperationKey == "" || d.OperationKey == "*" {
			acc.wildcard = true
		} else {
			acc.exactOps[d.OperationKey] = struct{}{}
		}

		out.TotalDependencies++
		if out.TotalDependencies <= offset || len(out.Dependencies) >= limit {
			continue
		}
		out.Dependencies = append(out.Dependencies, consumerEvidence{
			ConsumerServiceID: d.ConsumerServiceID, ConsumerServiceName: d.ConsumerServiceName, InterfaceID: d.InterfaceID, OperationKey: d.OperationKey,
			Source: d.Source, Status: d.Status, UsedFields: d.UsedFields, CallSite: d.CallSite, ObservedCalls: d.CallCount, LastSeenAt: d.LastSeenAt,
			LinkedServerSpans: d.LinkedServerSpans, LastLinkedAt: d.LastLinkedAt,
		})
	}
	if len(rollups) > 0 {
		const maxSampleOps = 3
		out.Consumers = make([]consumerRollup, 0, len(rollups))
		for _, acc := range rollups {
			ops := make([]string, 0, len(acc.exactOps))
			for k := range acc.exactOps {
				ops = append(ops, k)
			}
			slices.Sort(ops)
			var samples []string
			omitted := 0
			if len(ops) > maxSampleOps {
				samples = ops[:maxSampleOps]
				omitted = len(ops) - maxSampleOps
			} else if len(ops) > 0 {
				samples = ops
			} else if acc.wildcard {
				samples = []string{"*"}
			}
			out.Consumers = append(out.Consumers, consumerRollup{
				ConsumerServiceID:   acc.id,
				ConsumerServiceName: acc.name,
				OperationCount:      len(ops),
				SampleOperations:    samples,
				OmittedOperations:   omitted,
			})
		}
		sort.Slice(out.Consumers, func(i, j int) bool {
			if out.Consumers[i].OperationCount != out.Consumers[j].OperationCount {
				return out.Consumers[i].OperationCount > out.Consumers[j].OperationCount
			}
			return out.Consumers[i].ConsumerServiceName < out.Consumers[j].ConsumerServiceName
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
	return out, nil
}

type blastReport struct {
	*topology.BlastRadiusResult
	MatchingInterfaces []string `json:"matching_interfaces,omitempty"`
	Unknowns           []string `json:"unknowns"`
}

func blastRadius(ctx context.Context, st store.Store, id, op string, depth, maxItems int) (*blastReport, error) {
	out := &blastReport{Unknowns: []string{}}
	err := st.WithSnapshot(ctx, func(snapshot store.Store) error {
		r, err := topology.NewGraphBuilder(snapshot).WithContractKeysOnly().BlastRadius(ctx, id, op, depth)
		if err != nil {
			return err
		}
		if maxItems > 0 {
			for i := range r.ImpactedServices {
				hop := &r.ImpactedServices[i]
				if len(hop.Operations) > maxItems {
					hop.OmittedOperations = len(hop.Operations) - maxItems
					hop.Operations = hop.Operations[:maxItems]
				}
				if len(hop.CallSites) > maxItems {
					hop.OmittedCallSites = len(hop.CallSites) - maxItems
					hop.CallSites = hop.CallSites[:maxItems]
				}
			}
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
