package topology

import (
	"context"
	"maps"
	"slices"
	"sort"
	"strings"

	"github.com/ashita-ai/tessera/internal/domain"
	"github.com/ashita-ai/tessera/internal/store"
)

// GraphNode represents a Service or infrastructure node in the interactive topology map.
type GraphNode struct {
	ID                 string             `json:"id"`
	Name               string             `json:"name"`
	DisplayName        string             `json:"display_name,omitempty"`
	Environment        string             `json:"environment"`
	TeamID             string             `json:"team_id"`
	TeamName           string             `json:"team_name"`
	Kind               domain.NodeKind    `json:"kind"`
	Language           string             `json:"language,omitempty"`
	InferredOwners     []string           `json:"inferred_owners,omitempty"`
	NeedsCount         int                `json:"needs_count"`
	Tier               domain.ServiceTier `json:"tier"`
	Protocols          []domain.Protocol  `json:"protocols"`
	InterfaceCount     int                `json:"interface_count"`
	OperationCount     int                `json:"operation_count"`
	ObservedCalls      int64              `json:"observed_calls"`
	ObservedErrors     int64              `json:"observed_errors"`
	HasPendingBreaking bool               `json:"has_pending_breaking"`
	HasDrift           bool               `json:"has_drift"`
	Tags               []string           `json:"tags,omitempty"`
}

// OperationEdgeStat summarizes one operation's traffic along a consumer->producer edge.
type OperationEdgeStat struct {
	OperationKey string  `json:"operation_key"`
	Source       string  `json:"source"`
	CallCount    int64   `json:"call_count"`
	ErrorCount   int64   `json:"error_count"`
	LatencyP99Ms float64 `json:"latency_p99_ms"`
}

// GraphEdge represents an aggregated Consumer -> Producer relationship in the service topology.
type GraphEdge struct {
	ConsumerID    string              `json:"consumer_id"`
	ConsumerName  string              `json:"consumer_name"`
	ProducerID    string              `json:"producer_id"`
	ProducerName  string              `json:"producer_name"`
	Sources       []string            `json:"sources"`
	Operations    []OperationEdgeStat `json:"operations"`
	TotalCalls    int64               `json:"total_calls"`
	TotalErrors   int64               `json:"total_errors"`
	MaxLatencyP99 float64             `json:"max_latency_p99_ms"`
	Undeclared    bool                `json:"undeclared"`
}

// ServiceGraph is the full service topology response for UI visualization and MCP tools.
type ServiceGraph struct {
	Nodes []GraphNode `json:"nodes"`
	Edges []GraphEdge `json:"edges"`
}

// BlastRadiusHop represents one downstream impacted service at a given hop distance.
type BlastRadiusHop struct {
	ServiceID     string   `json:"service_id"`
	ServiceName   string   `json:"service_name"`
	OwnerTeamID   string   `json:"owner_team_id"`
	OwnerTeamName string   `json:"owner_team_name"`
	Depth         int      `json:"depth"`
	ViaServiceID  string   `json:"via_service_id"`
	Operations    []string `json:"operations"`
	ObservedCalls int64    `json:"observed_calls"`
}

// BlastRadiusResult describes direct and transitive downstream impact of changing a service/operation.
type BlastRadiusResult struct {
	SourceServiceID    string           `json:"source_service_id"`
	SourceServiceName  string           `json:"source_service_name"`
	OperationFilter    string           `json:"operation_filter,omitempty"`
	ImpactedServices   []BlastRadiusHop `json:"impacted_services"`
	TotalServices      int              `json:"total_services"`
	TotalTeams         int              `json:"total_teams"`
	TotalObservedCalls int64            `json:"total_observed_calls"`
}

// GraphBuilder constructs service maps and blast-radius analyses from live Store state.
type GraphBuilder struct {
	store store.Store
}

// NewGraphBuilder constructs a GraphBuilder.
func NewGraphBuilder(st store.Store) *GraphBuilder {
	return &GraphBuilder{store: st}
}

func activeHTTPRoutes(ctx context.Context, st store.Store, serviceID string) (map[string]domain.Operation, error) {
	ifaces, err := st.ListInterfacesByService(ctx, serviceID)
	if err != nil {
		return nil, err
	}
	ops := make(map[string]domain.Operation)
	for _, iface := range ifaces {
		if iface.Protocol != domain.ProtocolOpenAPI || iface.ActiveContractID == "" {
			continue
		}
		c, err := st.GetContract(ctx, iface.ActiveContractID)
		if err != nil {
			return nil, err
		}
		for _, op := range c.Operations {
			ops[op.Key] = op
		}
	}
	return ops, nil
}

func listServices(ctx context.Context, st store.Store, environment string) ([]domain.Service, error) {
	filter := store.ServiceFilter{Environment: environment, Limit: 1000}
	var out []domain.Service
	for {
		page, err := st.ListServices(ctx, filter)
		if err != nil {
			return nil, err
		}
		out = append(out, page...)
		if len(page) < filter.Limit {
			return out, nil
		}
		filter.Offset += len(page)
	}
}

// BuildServiceGraph builds the complete service topology (optionally filtered by team or environment).
func (g *GraphBuilder) BuildServiceGraph(ctx context.Context, teamID, environment string) (*ServiceGraph, error) {
	svcs, err := listServices(ctx, g.store, environment)
	if err != nil {
		return nil, err
	}
	svcByID := make(map[string]domain.Service, len(svcs))
	for _, s := range svcs {
		svcByID[s.ID] = s
	}

	pendingCS, err := g.store.ListChangeSets(ctx, store.ChangeSetFilter{Status: domain.ChangeSetPending, Limit: 500})
	if err != nil {
		return nil, err
	}
	breakingSvc := map[string]bool{}
	for _, cs := range pendingCS {
		breakingSvc[cs.ServiceID] = true
	}

	allObs, err := g.store.ListAllObservedOperations(ctx)
	if err != nil {
		return nil, err
	}
	obsCallsBySvc := map[string]int64{}
	obsErrsBySvc := map[string]int64{}
	for _, o := range allObs {
		obsCallsBySvc[o.ServiceID] += o.CallCount
		obsErrsBySvc[o.ServiceID] += o.ErrorCount
	}

	allDeps, err := g.store.ListAllDependencies(ctx)
	if err != nil {
		return nil, err
	}

	// If filtering by team, keep team's services PLUS their immediate 1-hop neighbors.
	included := map[string]bool{}
	if teamID == "" {
		for _, s := range svcs {
			included[s.ID] = true
		}
	} else {
		for _, s := range svcs {
			if s.OwnerTeamID == teamID {
				included[s.ID] = true
			}
		}
		for _, d := range allDeps {
			if d.Status == domain.DepRejected {
				continue
			}
			// Traverse only from team-owned services. Using the growing
			// included set here makes hop depth depend on edge ordering.
			if svcByID[d.ConsumerServiceID].OwnerTeamID == teamID {
				included[d.ProducerServiceID] = true
			}
			if svcByID[d.ProducerServiceID].OwnerTeamID == teamID {
				included[d.ConsumerServiceID] = true
			}
		}
	}

	nodes := make([]GraphNode, 0, len(included))
	for _, s := range svcs {
		if !included[s.ID] {
			continue
		}
		ifaces, err := g.store.ListInterfacesByService(ctx, s.ID)
		if err != nil {
			return nil, err
		}
		protoSet := map[domain.Protocol]bool{}
		opCount := 0
		for _, iface := range ifaces {
			protoSet[iface.Protocol] = true
			if iface.ActiveContractID != "" {
				c, err := g.store.GetContract(ctx, iface.ActiveContractID)
				if err != nil {
					return nil, err
				}
				opCount += len(c.Operations)
			}
		}
		protos := make([]domain.Protocol, 0, len(protoSet))
		for p := range protoSet {
			protos = append(protos, p)
		}
		sort.Slice(protos, func(i, j int) bool { return protos[i] < protos[j] })

		kind := s.Kind
		if kind == "" {
			kind = domain.NodeService
		}
		var inferredOwners []string
		needsCount := 0
		if s.RuntimeNeeds != nil {
			inferredOwners = s.RuntimeNeeds.InferredOwners
			needsCount = len(s.RuntimeNeeds.Databases) + len(s.RuntimeNeeds.Queues) + len(s.RuntimeNeeds.ExternalAPIs) + len(s.RuntimeNeeds.EnvVars)
		}

		nodes = append(nodes, GraphNode{
			ID:                 s.ID,
			Name:               s.Name,
			DisplayName:        s.DisplayName,
			Environment:        s.Environment,
			TeamID:             s.OwnerTeamID,
			TeamName:           s.OwnerTeamName,
			Kind:               kind,
			Language:           s.Language,
			InferredOwners:     inferredOwners,
			NeedsCount:         needsCount,
			Tier:               s.Tier,
			Protocols:          protos,
			InterfaceCount:     len(ifaces),
			OperationCount:     opCount,
			ObservedCalls:      obsCallsBySvc[s.ID],
			ObservedErrors:     obsErrsBySvc[s.ID],
			HasPendingBreaking: breakingSvc[s.ID],
			Tags:               s.Tags,
		})
	}

	type pair struct{ c, p string }
	edgeMap := map[pair]*GraphEdge{}
	edgeSources := map[pair]map[string]bool{}

	for _, d := range allDeps {
		if d.Status == domain.DepRejected {
			continue
		}
		if !included[d.ConsumerServiceID] || !included[d.ProducerServiceID] {
			continue
		}
		cSvc, okC := svcByID[d.ConsumerServiceID]
		pSvc, okP := svcByID[d.ProducerServiceID]
		if !okC || !okP {
			continue
		}
		key := pair{d.ConsumerServiceID, d.ProducerServiceID}
		e, ok := edgeMap[key]
		if !ok {
			e = &GraphEdge{
				ConsumerID:   cSvc.ID,
				ConsumerName: cSvc.Name,
				ProducerID:   pSvc.ID,
				ProducerName: pSvc.Name,
			}
			edgeMap[key] = e
			edgeSources[key] = map[string]bool{}
		}
		edgeSources[key][string(d.Source)] = true
		e.TotalCalls += d.CallCount
		e.TotalErrors += d.ErrorCount
		if d.LatencyP99Ms > e.MaxLatencyP99 {
			e.MaxLatencyP99 = d.LatencyP99Ms
		}
		e.Operations = append(e.Operations, OperationEdgeStat{
			OperationKey: d.OperationKey,
			Source:       string(d.Source),
			CallCount:    d.CallCount,
			ErrorCount:   d.ErrorCount,
			LatencyP99Ms: d.LatencyP99Ms,
		})
	}

	edges := make([]GraphEdge, 0, len(edgeMap))
	for k, e := range edgeMap {
		declared := map[string]domain.Operation{}
		for _, op := range e.Operations {
			if op.Source == string(domain.SourceDeclared) {
				declared[op.OperationKey] = domain.Operation{Key: op.OperationKey}
			}
		}
		if _, all := declared["*"]; !all {
			for _, op := range e.Operations {
				if op.Source == string(domain.SourceOTLP) && op.CallCount > 0 && MatchContractOp(op.OperationKey, declared) == "" {
					e.Undeclared = true
					break
				}
			}
		}
		for src := range edgeSources[k] {
			e.Sources = append(e.Sources, src)
		}
		sort.Strings(e.Sources)
		edges = append(edges, *e)
	}
	sort.Slice(edges, func(i, j int) bool {
		if edges[i].TotalCalls != edges[j].TotalCalls {
			return edges[i].TotalCalls > edges[j].TotalCalls
		}
		if edges[i].ConsumerName == edges[j].ConsumerName {
			return edges[i].ProducerName < edges[j].ProducerName
		}
		return edges[i].ConsumerName < edges[j].ConsumerName
	})

	return &ServiceGraph{Nodes: nodes, Edges: edges}, nil
}

// BlastRadius traverses downstream consumers (BFS) starting from producerServiceID.
// When operationKey is non-empty, hop 1 only follows edges matching that operation (or "*").
func (g *GraphBuilder) BlastRadius(ctx context.Context, producerServiceID, operationKey string, maxDepth int) (*BlastRadiusResult, error) {
	if maxDepth <= 0 {
		maxDepth = 5
	}
	src, err := g.store.GetService(ctx, producerServiceID)
	if err != nil {
		return nil, err
	}
	allSvcs, err := listServices(ctx, g.store, "")
	if err != nil {
		return nil, err
	}
	svcByID := map[string]domain.Service{}
	for _, s := range allSvcs {
		svcByID[s.ID] = s
	}
	allDeps, err := g.store.ListAllDependencies(ctx)
	if err != nil {
		return nil, err
	}

	// A trace may predate contract discovery and retain a concrete path.
	var routes map[string]domain.Operation
	if strings.Contains(operationKey, " /") {
		routes, err = activeHTTPRoutes(ctx, g.store, src.ID)
		if err != nil {
			return nil, err
		}
	}

	// Adjacency: producer -> []ServiceDependency
	downstream := map[string][]domain.ServiceDependency{}
	for _, d := range allDeps {
		if d.Status == domain.DepRejected {
			continue
		}
		downstream[d.ProducerServiceID] = append(downstream[d.ProducerServiceID], d)
	}

	type queueItem struct {
		serviceID string
		depth     int
	}
	visited := map[string]bool{producerServiceID: true}
	queue := []queueItem{{serviceID: producerServiceID, depth: 0}}
	hops := []BlastRadiusHop{}
	teams := map[string]bool{}
	var totalCalls int64

	for len(queue) > 0 {
		cur := queue[0]
		queue = queue[1:]
		if cur.depth >= maxDepth {
			continue
		}

		// Group edges from cur.serviceID by consumer service
		grouped := map[string][]domain.ServiceDependency{}
		for _, d := range downstream[cur.serviceID] {
			if cur.depth == 0 && operationKey != "" && operationKey != "*" && d.OperationKey != "*" && d.OperationKey != operationKey {
				if d.Source != domain.SourceOTLP || MatchContractOp(d.OperationKey, routes) != operationKey {
					continue
				}
				d.OperationKey = operationKey
			}
			grouped[d.ConsumerServiceID] = append(grouped[d.ConsumerServiceID], d)
		}

		for _, consumerID := range slices.Sorted(maps.Keys(grouped)) {
			edges := grouped[consumerID]
			if visited[consumerID] {
				continue
			}
			visited[consumerID] = true
			cSvc, ok := svcByID[consumerID]
			if !ok {
				continue
			}
			opSet := map[string]bool{}
			var calls int64
			for _, e := range edges {
				opSet[e.OperationKey] = true
				calls += e.CallCount
			}
			ops := make([]string, 0, len(opSet))
			for op := range opSet {
				ops = append(ops, op)
			}
			sort.Strings(ops)

			hops = append(hops, BlastRadiusHop{
				ServiceID:     cSvc.ID,
				ServiceName:   cSvc.Name,
				OwnerTeamID:   cSvc.OwnerTeamID,
				OwnerTeamName: cSvc.OwnerTeamName,
				Depth:         cur.depth + 1,
				ViaServiceID:  cur.serviceID,
				Operations:    ops,
				ObservedCalls: calls,
			})
			if cSvc.OwnerTeamID != "" {
				teams[cSvc.OwnerTeamID] = true
			}
			totalCalls += calls
			queue = append(queue, queueItem{serviceID: consumerID, depth: cur.depth + 1})
		}
	}

	sort.Slice(hops, func(i, j int) bool {
		if hops[i].Depth != hops[j].Depth {
			return hops[i].Depth < hops[j].Depth
		}
		if hops[i].ObservedCalls == hops[j].ObservedCalls {
			return hops[i].ServiceName < hops[j].ServiceName
		}
		return hops[i].ObservedCalls > hops[j].ObservedCalls
	})

	return &BlastRadiusResult{
		SourceServiceID:    src.ID,
		SourceServiceName:  src.Name,
		OperationFilter:    operationKey,
		ImpactedServices:   hops,
		TotalServices:      len(hops),
		TotalTeams:         len(teams),
		TotalObservedCalls: totalCalls,
	}, nil
}
