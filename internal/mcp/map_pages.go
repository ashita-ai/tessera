package mcp

import (
	"cmp"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"slices"
	"strings"

	"github.com/ashita-ai/tessera/internal/domain"
	"github.com/ashita-ai/tessera/internal/topology"
)

type mapRequest struct {
	Section     string `json:"section,omitempty"`
	Service     string `json:"service,omitempty"`
	Kind        string `json:"kind,omitempty"`
	Team        string `json:"team_id,omitempty"`
	Environment string `json:"environment,omitempty"`
	Expected    string `json:"expected_map,omitempty"`
	Limit       int    `json:"limit"`
	Offset      int    `json:"offset,omitempty"`
	Full        bool   `json:"-"`
}

type mapPage struct {
	ID          string      `json:"map_id"`
	Section     string      `json:"section"`
	Focus       string      `json:"service_id,omitempty"`
	Nodes       int         `json:"total_nodes"`
	Edges       int         `json:"total_edges"`
	Operations  int         `json:"total_op_links"`
	Unknown     int         `json:"service_only"`
	DeclaredAll int         `json:"declared_wildcards,omitempty"`
	Total       int         `json:"total"`
	Offset      int         `json:"offset"`
	Items       []any       `json:"items"`
	Next        *mapRequest `json:"next_arguments,omitempty"`
}

type mapService struct {
	ID          string          `json:"id"`
	Name        string          `json:"name"`
	Environment string          `json:"environment"`
	Kind        domain.NodeKind `json:"kind"`
	Consumers   int             `json:"consumer_count"`
	Specific    int             `json:"operation_callers"`
	Outgoing    int             `json:"dependency_count"`
	Incoming    int             `json:"incoming_op_count,omitempty"`
	CrossRepo   int             `json:"cross_repo_callers,omitempty"`
	Pending     bool            `json:"pending_breaking,omitempty"`
}

// A link counts once per distinct operation key on a consumer/producer
// pair. Keep every known scope for that key, including unscoped evidence.
// Only an inspection or preview can determine the active interface.
type mapKey struct {
	Operation  string   `json:"operation"`
	Interfaces []string `json:"interface_ids,omitempty"`
	Unscoped   bool     `json:"unscoped,omitempty"`
	Omitted    int      `json:"omitted_interfaces,omitempty"`
}

func edgeKeys(e topology.GraphEdge) ([]mapKey, bool) {
	index := make(map[string]int)
	var keys []mapKey
	all := false
	for _, op := range e.Operations {
		if op.OperationKey == "" || op.OperationKey == "*" {
			all = all || (op.OperationKey == "*" && op.Source == string(domain.SourceDeclared))
			continue
		}
		i, ok := index[op.OperationKey]
		if !ok {
			i = len(keys)
			index[op.OperationKey] = i
			keys = append(keys, mapKey{Operation: op.OperationKey})
		}
		if op.InterfaceID == "" {
			keys[i].Unscoped = true
		} else {
			keys[i].Interfaces = append(keys[i].Interfaces, op.InterfaceID)
		}
	}
	slices.SortFunc(keys, func(a, b mapKey) int { return strings.Compare(a.Operation, b.Operation) })
	for i := range keys {
		slices.Sort(keys[i].Interfaces)
		keys[i].Interfaces = slices.Compact(keys[i].Interfaces)
	}
	return keys, all
}

func pageMap(q mapRequest, m *serviceMapSummary) (*mapPage, error) {
	p := &mapPage{Section: q.Section, Focus: q.Service, Nodes: m.TotalNodes, Edges: m.TotalEdges, Operations: m.TotalOpLinks, Items: []any{}, Offset: q.Offset}
	byID := map[string]*mapService{}
	for _, n := range m.Nodes {
		byID[n.ID] = &mapService{ID: n.ID, Name: n.Name, Environment: n.Environment, Kind: n.Kind, Consumers: n.ConsumerCount, Outgoing: n.DependencyCount, Incoming: n.IncomingOpCount, Pending: n.HasPendingBreaking}
	}
	for _, e := range m.Edges {
		producer := byID[e.ProducerID]
		if e.OperationCount > 0 {
			producer.Specific++
		} else if !e.DeclaredAll {
			p.Unknown++
		}
		if e.DeclaredAll {
			p.DeclaredAll++
		}
		if e.CrossRepo {
			producer.CrossRepo++
		}
	}
	services := make([]*mapService, 0, len(byID))
	for _, v := range byID {
		services = append(services, v)
	}
	slices.SortFunc(services, func(a, b *mapService) int {
		if (a.ID == q.Service) != (b.ID == q.Service) {
			if a.ID == q.Service {
				return -1
			}
			return 1
		}
		if (a.Kind == domain.NodeService) != (b.Kind == domain.NodeService) {
			if a.Kind == domain.NodeService {
				return -1
			}
			return 1
		}
		return cmp.Or(cmp.Compare(b.Specific, a.Specific), cmp.Compare(b.Incoming, a.Incoming), cmp.Compare(b.Consumers, a.Consumers),
			strings.Compare(a.Name, b.Name), strings.Compare(a.Environment, b.Environment), strings.Compare(a.ID, b.ID))
	})
	slices.SortFunc(m.Edges, func(a, b compactGraphEdge) int {
		return cmp.Or(cmp.Compare(b.OperationCount, a.OperationCount), strings.Compare(a.ProducerName, b.ProducerName), strings.Compare(a.ConsumerName, b.ConsumerName), strings.Compare(a.ProducerID, b.ProducerID), strings.Compare(a.ConsumerID, b.ConsumerID))
	})
	// Volume and timing samples change continuously. Neither can move an
	// item between pages or invalidate a prior page.
	h := sha256.New()
	enc := json.NewEncoder(h)
	_ = enc.Encode([]string{q.Team, q.Kind, q.Service, q.Environment})
	_ = enc.Encode(services)
	for _, e := range m.Edges {
		e.TotalCalls = 0
		_ = enc.Encode(e)
		_ = enc.Encode(e.keys)
	}
	p.ID = fmt.Sprintf("%x", h.Sum(nil)[:16])
	if q.Expected != "" && q.Expected != p.ID {
		return nil, domain.Conflict("MAP_CHANGED", "The filtered map changed. Restart from the first page.")
	}
	p.Total = len(services)
	if q.Section == "edges" {
		p.Total = len(m.Edges)
	}
	for i := q.Offset; i < p.Total && len(p.Items) < q.Limit; i++ {
		if q.Section == "edges" {
			p.Items = append(p.Items, m.Edges[i])
		} else {
			p.Items = append(p.Items, services[i])
		}
	}
	if q.Offset += len(p.Items); q.Offset < p.Total {
		q.Expected = p.ID
		p.Next = &q
	}
	return p, nil
}
