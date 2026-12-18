package mcp

import (
	"slices"
	"strings"
	"testing"

	"github.com/ashita-ai/tessera/internal/coordinator"
	"github.com/ashita-ai/tessera/internal/domain"
	"github.com/ashita-ai/tessera/internal/engine"
	"github.com/ashita-ai/tessera/internal/engine/openapi"
	"github.com/ashita-ai/tessera/internal/topology"
)

func TestObservedPathsStayOutOfSharedTools(t *testing.T) {
	ctx := t.Context()
	s := databaseServer(t)
	s.coordinator = coordinator.New(s.store, engine.NewRegistry(openapi.New()), nil, false)
	create := func(name string) string {
		t.Helper()
		svc := &domain.Service{Name: name}
		if err := s.store.CreateService(ctx, svc); err != nil {
			t.Fatal(err)
		}
		return svc.ID
	}
	catalog, buyer, upstream := create("catalog"), create("checkout"), create("web")
	const spec = `openapi: 3.0.3
info: {title: Catalog, version: "1"}
paths:
  /items/{id}:
    get:
      responses:
        '200': {description: OK}
`
	pub, err := s.coordinator.Publish(ctx, coordinator.PublishInput{ServiceID: catalog, Interfaces: []coordinator.InterfaceSubmission{
		{InterfaceName: "public", Protocol: domain.ProtocolOpenAPI, RawSpec: spec},
		{InterfaceName: "mirror", Protocol: domain.ProtocolOpenAPI, RawSpec: strings.Replace(spec, "{id}", "pinned", 1)},
	}})
	if err != nil {
		t.Fatal(err)
	}
	const marker = "private-token"
	const route = "GET /items/{id}"
	edge := func(c, p, iface, op string, n int64) {
		t.Helper()
		d := &domain.ServiceDependency{Source: domain.SourceOTLP, ConsumerServiceID: c, ProducerServiceID: p, InterfaceID: iface, OperationKey: op, CallCount: n}
		if err := s.store.UpsertDependency(ctx, d); err != nil {
			t.Fatal(err)
		}
	}
	edge(buyer, catalog, "", "GET /items/"+marker, 3)
	edge(buyer, catalog, "", "GET /unknown/"+marker, 5)
	edge(upstream, buyer, "", "GET /checkout/"+marker, 7)
	// A literal route on a different interface cannot win a scoped match.
	edge(buyer, catalog, pub.Contracts[0].InterfaceID, "GET /items/pinned", 9)
	if err := s.store.RecordObservedOperation(ctx, &domain.ObservedOperation{ServiceID: catalog, Protocol: domain.ProtocolOpenAPI, OperationKey: "GET /unknown/" + marker, CallCount: 5}); err != nil {
		t.Fatal(err)
	}
	read := func(name string, args map[string]any, dst any) string {
		t.Helper()
		data := call(t, s, "tessera_"+name, args, dst)
		if strings.Contains(data, marker) {
			t.Fatalf("%s exposed a span label", name)
		}
		return data
	}
	var summary serviceMapSummary
	read("service_map", map[string]any{}, &summary)
	if summary.TotalNodes != 3 || summary.TotalOpLinks != 1 {
		t.Fatalf("%+v", summary)
	}
	var graph topology.ServiceGraph
	read("service_map", map[string]any{"include_operations": true}, &graph)
	if len(graph.Edges) != 2 || graph.Edges[0].TotalCalls != 17 {
		t.Fatal(graph)
	}
	var info inspection
	read("inspect_service", map[string]any{"service": catalog}, &info)
	if info.TotalDependencies != 3 || !slices.ContainsFunc(info.Dependencies, func(d consumerEvidence) bool { return d.OperationKey == route && d.ObservedCalls == 3 }) {
		t.Fatal(info)
	}
	read("inspect_service", map[string]any{"service": catalog, "section": "dependencies"}, &inspectionPage{})
	var hops blastReport
	read("blast_radius", map[string]any{"service": catalog}, &hops)
	if hops.TotalServices != 2 || hops.TotalObservedCalls != 24 {
		t.Fatal(hops)
	}
	var scoped blastReport
	read("blast_radius", map[string]any{"service": catalog, "operation": route}, &scoped)
	if scoped.TotalServices != 2 || scoped.TotalObservedCalls != 19 || !slices.Equal(scoped.ImpactedServices[0].Operations, []string{route}) {
		t.Fatal(scoped)
	}
	var control blastReport
	read("blast_radius", map[string]any{"service": catalog, "operation": "GET /items/pinned"}, &control)
	if control.TotalServices != 0 {
		t.Fatal("scoped link escaped to a sibling")
	}
	var drift domain.DriftReport
	read("drift_report", map[string]any{}, &drift)
	if drift.Counts["shadow_operation"] != 1 || drift.Counts["undeclared_consumer"] != 4 {
		t.Fatal(drift)
	}
	// Reads do not edit stored observations.
	original, err := s.store.ListDependencies(ctx, buyer, catalog)
	if err != nil || !slices.ContainsFunc(original, func(d domain.ServiceDependency) bool { return strings.Contains(d.OperationKey, marker) }) {
		t.Fatal(err, original)
	}
}
