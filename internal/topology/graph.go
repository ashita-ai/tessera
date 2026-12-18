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
	ServiceAliases     []string           `json:"service_aliases,omitempty"`
	ID                 string             `json:"id"`
	Name               string             `json:"name"`
	DisplayName        string             `json:"display_name,omitempty"`
	Environment        string             `json:"environment"`
	TeamID             string             `json:"team_id"`
	TeamName           string             `json:"team_name"`
	Kind               domain.NodeKind    `json:"kind"`
	Language           string             `json:"language,omitempty"`
	RepoURL            string             `json:"repo_url,omitempty"`
	RepoPath           string             `json:"repo_path,omitempty"`
	InferredOwners     []string           `json:"inferred_owners,omitempty"`
	NeedsCount         int                `json:"needs_count"`
	Tier               domain.ServiceTier `json:"tier"`
	Protocols          []domain.Protocol  `json:"protocols"`
	InterfaceCount     int                `json:"interface_count"`
	OperationCount     int                `json:"operation_count"`
	ConsumerCount      int                `json:"consumer_count"`
	DependencyCount    int                `json:"dependency_count"`
	IncomingOpCount    int                `json:"incoming_op_count"`
	ExposedRouteCount  int                `json:"exposed_route_count"`
	WorkflowCount      int                `json:"workflow_count,omitempty"`
	TopicCount         int                `json:"topic_count,omitempty"`
	ObservedCalls      int64              `json:"observed_calls"`
	ObservedErrors     int64              `json:"observed_errors"`
	HasPendingBreaking bool               `json:"has_pending_breaking"`
	HasDrift           bool               `json:"has_drift"`
	Tags               []string           `json:"tags,omitempty"`
}

// OperationEdgeStat summarizes one operation's traffic along a consumer->producer edge.
type OperationEdgeStat struct {
	InterfaceID  string  `json:"interface_id,omitempty"`
	Undeclared   bool    `json:"undeclared"`
	OperationKey string  `json:"operation_key"`
	Source       string  `json:"source"`
	CallSite     string  `json:"call_site,omitempty"`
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
	CrossRepo     bool                `json:"cross_repo,omitempty"`
}

// ServiceGraph is the full service topology response for UI visualization and MCP tools.
type ServiceGraph struct {
	Nodes []GraphNode `json:"nodes"`
	Edges []GraphEdge `json:"edges"`
}

// BlastRadiusHop represents one downstream impacted service at a given hop distance.
type BlastRadiusHop struct {
	ServiceID         string   `json:"service_id"`
	ServiceName       string   `json:"service_name"`
	OwnerTeamID       string   `json:"owner_team_id"`
	OwnerTeamName     string   `json:"owner_team_name"`
	RepoURL           string   `json:"repo_url,omitempty"`
	RepoPath          string   `json:"repo_path,omitempty"`
	Environment       string   `json:"environment,omitempty"`
	Depth             int      `json:"depth"`
	ViaServiceID      string   `json:"via_service_id"`
	Operations        []string `json:"operations"`
	OmittedOperations int      `json:"omitted_operations,omitempty"`
	CallSites         []string `json:"call_sites,omitempty"`
	OmittedCallSites  int      `json:"omitted_call_sites,omitempty"`
	Sources           []string `json:"sources,omitempty"`
	ObservedCalls     int64    `json:"observed_calls"`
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
	store            store.Store
	contractKeysOnly bool
}

// NewGraphBuilder constructs a GraphBuilder.
func NewGraphBuilder(st store.Store) *GraphBuilder {
	return &GraphBuilder{store: st}
}

// WithContractKeysOnly keeps observed paths out of the result while
// retaining counts and matching against the original observations.
func (g GraphBuilder) WithContractKeysOnly() *GraphBuilder {
	g.contractKeysOnly = true
	return &g
}

func (g *GraphBuilder) label(d domain.ServiceDependency) string {
	if g.contractKeysOnly && d.Source == domain.SourceOTLP {
		if d.ContractOperationKey == "" {
			return "*"
		}
		return d.ContractOperationKey
	}
	return d.OperationKey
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

	summaries, err := g.store.GraphSummaries(ctx, environment)
	if err != nil {
		return nil, err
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
		summary := summaries[s.ID]
		if summary.Protocols == nil {
			summary.Protocols = []domain.Protocol{}
		}
		kind := s.Kind
		if kind == "" {
			kind = domain.NodeService
		}
		var inferredOwners []string
		needsCount := 0
		exposedRouteCount := 0
		workflowCount := 0
		topicCount := 0
		if s.RuntimeNeeds != nil {
			inferredOwners = s.RuntimeNeeds.InferredOwners
			needsCount = len(s.RuntimeNeeds.Databases) + len(s.RuntimeNeeds.Queues) + len(s.RuntimeNeeds.ExternalAPIs) + len(s.RuntimeNeeds.EnvVars)
			exposedRouteCount = len(s.RuntimeNeeds.ExposedRoutes)
			for _, route := range s.RuntimeNeeds.ExposedRoutes {
				switch {
				case strings.HasPrefix(route, "WORKFLOW ") || strings.HasPrefix(route, "ACTIVITY "):
					workflowCount++
				case strings.HasPrefix(route, "TOPIC ") || strings.HasPrefix(route, "QUEUE "):
					topicCount++
				}
			}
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
			RepoURL:            s.RepoURL,
			RepoPath:           s.RepoPath,
			InferredOwners:     inferredOwners,
			NeedsCount:         needsCount,
			Tier:               s.Tier,
			ServiceAliases:     summary.ServiceAliases,
			Protocols:          summary.Protocols,
			InterfaceCount:     summary.Interfaces,
			OperationCount:     summary.Operations,
			ExposedRouteCount:  exposedRouteCount,
			WorkflowCount:      workflowCount,
			TopicCount:         topicCount,
			ObservedCalls:      summary.Calls,
			ObservedErrors:     summary.Errors,
			HasPendingBreaking: summary.Pending,
			Tags:               s.Tags,
		})
	}

	type pair struct{ c, p string }
	edgeMap := map[pair]*GraphEdge{}
	edgeSources := map[pair]map[string]bool{}
	if err := annotateDeclarations(ctx, g.store, g.contractKeysOnly, allDeps); err != nil {
		return nil, err
	}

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
				CrossRepo:    cSvc.RepoURL != "" && pSvc.RepoURL != "" && cSvc.RepoURL != pSvc.RepoURL,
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
		undeclared := d.Source == domain.SourceOTLP && d.CallCount > 0 && d.DeclarationID == ""
		e.Undeclared = e.Undeclared || undeclared
		e.Operations = append(e.Operations, OperationEdgeStat{
			InterfaceID:  d.InterfaceID,
			Undeclared:   undeclared,
			OperationKey: g.label(d),
			Source:       string(d.Source),
			CallSite:     d.CallSite,
			CallCount:    d.CallCount,
			ErrorCount:   d.ErrorCount,
			LatencyP99Ms: d.LatencyP99Ms,
		})
	}

	edges := make([]GraphEdge, 0, len(edgeMap))
	for k, e := range edgeMap {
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

	consumersByProducer := make(map[string]map[string]bool)
	producersByConsumer := make(map[string]map[string]bool)
	incomingOpsByProducer := make(map[string]int)
	for _, e := range edges {
		if e.ConsumerID != "" && e.ProducerID != "" {
			if consumersByProducer[e.ProducerID] == nil {
				consumersByProducer[e.ProducerID] = map[string]bool{}
			}
			consumersByProducer[e.ProducerID][e.ConsumerID] = true
			if producersByConsumer[e.ConsumerID] == nil {
				producersByConsumer[e.ConsumerID] = map[string]bool{}
			}
			producersByConsumer[e.ConsumerID][e.ProducerID] = true
		}
		for _, op := range e.Operations {
			if op.OperationKey != "" && op.OperationKey != "*" {
				incomingOpsByProducer[e.ProducerID]++
			}
		}
	}
	for i := range nodes {
		id := nodes[i].ID
		nodes[i].ConsumerCount = len(consumersByProducer[id])
		nodes[i].DependencyCount = len(producersByConsumer[id])
		nodes[i].IncomingOpCount = incomingOpsByProducer[id]
	}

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
	if g.contractKeysOnly {
		if err := AnnotateDeclarations(ctx, g.store, allDeps); err != nil {
			return nil, err
		}
	}
	var routes contractRoutes
	if operationKey != "" && operationKey != "*" {
		summaries, err := g.store.ActiveContractSummaries(ctx, []string{src.ID})
		if err != nil {
			return nil, err
		}
		routes = indexRoutes(summaries[src.ID])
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
			if cur.depth == 0 && operationKey != "" && operationKey != "*" {
				// An explicit scope wins even when the concrete path happens
				// to equal a literal operation on a sibling interface.
				if _, known := routes[""][operationKey]; known && d.InterfaceID != "" {
					if _, selected := routes[d.InterfaceID][operationKey]; !selected {
						continue
					}
				}
				if d.OperationKey != "*" && d.OperationKey != operationKey {
					if d.Source == domain.SourceDeclared || !slices.Contains(MatchContractRoutes(d.OperationKey, routes[d.InterfaceID]), operationKey) {
						continue
					}
					d.OperationKey = operationKey
				}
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
			siteSet := map[string]bool{}
			srcSet := map[string]bool{}
			var calls int64
			for _, e := range edges {
				opSet[g.label(e)] = true
				if e.CallSite != "" {
					siteSet[e.CallSite] = true
				}
				if e.Source != "" {
					srcSet[string(e.Source)] = true
				}
				if e.Source == domain.SourceOTLP {
					calls += e.CallCount
				}
			}
			ops := make([]string, 0, len(opSet))
			for op := range opSet {
				ops = append(ops, op)
			}
			sort.Strings(ops)

			var callSites []string
			if len(siteSet) > 0 {
				callSites = make([]string, 0, len(siteSet))
				for site := range siteSet {
					callSites = append(callSites, site)
				}
				sort.Strings(callSites)
			}
			var sources []string
			if len(srcSet) > 0 {
				sources = make([]string, 0, len(srcSet))
				for srcName := range srcSet {
					sources = append(sources, srcName)
				}
				sort.Strings(sources)
			}

			hops = append(hops, BlastRadiusHop{
				ServiceID:     cSvc.ID,
				ServiceName:   cSvc.Name,
				OwnerTeamID:   cSvc.OwnerTeamID,
				OwnerTeamName: cSvc.OwnerTeamName,
				RepoURL:       cSvc.RepoURL,
				RepoPath:      cSvc.RepoPath,
				Environment:   cSvc.Environment,
				Depth:         cur.depth + 1,
				ViaServiceID:  cur.serviceID,
				Operations:    ops,
				CallSites:     callSites,
				Sources:       sources,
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
