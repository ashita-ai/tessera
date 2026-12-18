package mcp

import (
	"encoding/json"
	"slices"
	"strings"
	"testing"

	"github.com/ashita-ai/tessera/internal/coordinator"
	"github.com/ashita-ai/tessera/internal/domain"
)

func TestServiceMapSections(t *testing.T) {
	s := databaseServer(t)
	ctx := t.Context()
	service := func(name string, kind domain.NodeKind) string {
		t.Helper()
		svc := &domain.Service{Name: name, Kind: kind}
		if err := s.store.CreateService(ctx, svc); err != nil {
			t.Fatal(err)
		}
		return svc.ID
	}
	hub := service("collector", domain.NodeService)
	api := service("orders", domain.NodeService)
	client := service("mobile", domain.NodeService)
	db := service("database", domain.NodeDatabase)
	web := service("web", domain.NodeService)
	in := coordinator.PublishInput{ServiceID: api}
	for _, name := range []string{"public", "internal"} {
		in.Interfaces = append(in.Interfaces, coordinator.InterfaceSubmission{InterfaceName: name, Protocol: domain.ProtocolGraphQL, RawSpec: "type Query { id: ID }"})
	}
	pub, err := s.coordinator.Publish(ctx, in)
	if err != nil {
		t.Fatal(err)
	}
	add := func(from, to, key, iface string, src domain.DependencySource) {
		t.Helper()
		d := &domain.ServiceDependency{ConsumerServiceID: from, ProducerServiceID: to, InterfaceID: iface, OperationKey: key, Source: src}
		if src == domain.SourceOTLP {
			d.CallCount = 1
		}
		if err := s.store.UpsertDependency(ctx, d); err != nil {
			t.Fatal(err)
		}
	}
	for _, c := range pub.Contracts {
		add(client, api, "Query.id", c.InterfaceID, domain.SourceDeclared)
	}
	add(client, api, "Query.id", "", domain.SourceOTLP)
	add(client, api, "Query.id", "", domain.SourceStatic)
	add(web, hub, "*", "", domain.SourceStatic)
	add(client, hub, "*", "", domain.SourceStatic)
	add(hub, db, "*", "", domain.SourceDeclared)
	const tool = "tessera_service_map"
	type page struct {
		mapPage
		Items []json.RawMessage `json:"items"`
		Next  map[string]any    `json:"next_arguments"`
	}
	read := func(q map[string]any) page {
		t.Helper()
		var p page
		call(t, s, tool, q, &p)
		return p
	}
	first := read(map[string]any{"section": "services", "limit": 1})
	if first.Nodes != 5 || first.Edges != 4 || first.DeclaredAll != 1 || first.Unknown != 2 || first.Operations != 1 || first.Total != 5 || len(first.Items) != 1 || first.Next == nil {
		t.Fatalf("%+v", first)
	}
	var top mapService
	if err := json.Unmarshal(first.Items[0], &top); err != nil || top.ID != api || top.Specific != 1 || top.Consumers != 1 || top.Incoming != 1 {
		t.Fatal(string(first.Items[0]), err)
	}
	// A sample from an existing link cannot invalidate a page.
	add(client, api, "Query.id", "", domain.SourceOTLP)
	seen := map[string]bool{top.ID: true}
	for next := first.Next; next != nil; {
		p := read(next)
		var item mapService
		if len(p.Items) != 1 || json.Unmarshal(p.Items[0], &item) != nil || seen[item.ID] || p.ID != first.ID {
			t.Fatalf("bad page %+v", p)
		}
		seen[item.ID] = true
		next = p.Next
	}
	if len(seen) != 5 {
		t.Fatal(seen)
	}
	edges := read(map[string]any{"section": "edges", "expected_map": first.ID, "limit": 2})
	var e compactGraphEdge
	if edges.Total != 4 || len(edges.Items) != 2 || json.Unmarshal(edges.Items[0], &e) != nil || len(e.Samples) != 1 || !e.Samples[0].Unscoped || len(e.Samples[0].Interfaces) != 2 || e.OperationCount != 1 || len(read(edges.Next).Items) != 2 {
		t.Fatalf("scope lost: %s", edges.Items)
	}
	if !slices.IsSorted(e.Samples[0].Interfaces) {
		t.Fatal(e.Samples)
	}
	for _, full := range []bool{false, true} {
		var graph serviceMapSummary
		call(t, s, tool, map[string]any{"kind": "service", "service": "collector", "include_operations": full}, &graph)
		if len(graph.Nodes) != 3 || len(graph.Edges) != 2 {
			t.Fatal(graph)
		}
		for _, n := range graph.Nodes {
			if n.ID == hub && (n.ConsumerCount != 2 || n.DependencyCount != 0) || n.ID == client && n.DependencyCount != 1 {
				t.Fatalf("counts included links outside the filter: %+v", n)
			}
		}
	}
	scoped := read(map[string]any{"section": "services", "kind": "service", "service": "collector", "limit": 1})
	if scoped.Focus != hub || scoped.Nodes != 3 || scoped.Edges != 2 || scoped.Operations != 0 || !strings.Contains(string(scoped.Items[0]), hub) || scoped.Next["service"] != hub {
		t.Fatalf("%+v", scoped)
	}
	add(web, api, "Query.id", "", domain.SourceStatic)
	if msg := call(t, s, tool, first.Next, nil); !strings.Contains(msg, "MAP_CHANGED") {
		t.Fatal(msg)
	}
	if read(scoped.Next).ID != scoped.ID {
		t.Fatal("independent edit invalidated filtered page")
	}
	for _, args := range []map[string]any{{"limit": 1}, {"expected_map": "id"}, {"section": "edges", "include_operations": true}, {"section": "services", "offset": 2}} {
		call(t, s, tool, args, nil)
	}
}
