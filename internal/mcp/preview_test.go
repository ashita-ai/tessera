package mcp

import (
	"encoding/base64"
	"encoding/json"
	"strings"
	"testing"

	"github.com/ashita-ai/tessera/internal/coordinator"
	"github.com/ashita-ai/tessera/internal/domain"
)

func TestPreviewPagesAndApprovalScope(t *testing.T) {
	ctx := t.Context()
	s := databaseServer(t)
	create := func(name string) string {
		t.Helper()
		svc := &domain.Service{Name: name}
		if err := s.store.CreateService(ctx, svc); err != nil {
			t.Fatal(err)
		}
		return svc.ID
	}
	producer := create("catalog")
	in := coordinator.PublishInput{ServiceID: producer, Interfaces: []coordinator.InterfaceSubmission{{InterfaceName: "public", Protocol: domain.ProtocolGraphQL, RawSpec: "type Query { sku: ID name: String currency: String }"}}}
	pub, err := s.coordinator.Publish(ctx, in)
	if err != nil {
		t.Fatal(err)
	}
	iface := pub.Contracts[0].InterfaceID
	add := func(name, op string, source domain.DependencySource) *domain.ServiceDependency {
		t.Helper()
		d := &domain.ServiceDependency{ProducerServiceID: producer, ConsumerServiceID: create(name), OperationKey: op, Source: source, InterfaceID: iface}
		if source == domain.SourceStatic {
			d.CallSite = "handler.go:4"
		}
		if err := s.store.UpsertDependency(ctx, d); err != nil {
			t.Fatal(err)
		}
		return d
	}
	other := add("export", "Query.name", domain.SourceDeclared)
	plain := add("cart", "Query.sku", domain.SourceStatic)
	broad := add("jobs", "*", domain.SourceStatic)
	control := add("money", "Query.currency", domain.SourceDeclared)
	if _, err := s.store.SetReleaseCondition(ctx, control.ID, control.UpdatedAt, &domain.ReleaseCondition{ID: "control", Trigger: domain.ReviewOperation}); err != nil {
		t.Fatal(err)
	}
	secret := base64.StdEncoding.EncodeToString(make([]byte, 32))
	changed, err := s.store.SetReleaseCondition(ctx, other.ID, other.UpdatedAt, &domain.ReleaseCondition{ID: "signed", Trigger: domain.SignedInterface, VerificationKey: secret})
	if err != nil {
		t.Fatal(err)
	}
	const tool = "tessera_preview_operation"
	type page struct {
		previewPage
		Items []json.RawMessage `json:"items"`
		Next  map[string]any    `json:"next_arguments"`
	}
	get := func(args map[string]any) page {
		t.Helper()
		var p page
		raw := call(t, s, tool, args, &p)
		for _, bad := range []string{"safe_to_ship", "check_token", secret, "type Query", control.ConsumerServiceID} {
			if strings.Contains(raw, bad) {
				t.Fatalf("leaked %s in %s", bad, raw)
			}
		}
		return p
	}
	q := map[string]any{"service": "catalog", "operation": "Query.sku", "limit": 1}
	first := get(q)
	if first.Total != 3 || first.ActiveCallers != 1 || first.ServiceOnly != 1 || first.IfBreaking != 3 || first.IfCompatible != 1 || first.Signed != 1 || len(first.Items) != 1 || first.Next == nil {
		t.Fatalf("wrong header %+v", first)
	}
	var who previewConsumer
	if err := json.Unmarshal(first.Items[0], &who); err != nil || who.ID != other.ConsumerServiceID || !who.Compatible || who.Scope != "condition_only" || who.Declared || who.Observed {
		t.Fatalf("condition on another operation attributed to this route: %s", first.Items[0])
	}
	second := get(first.Next)
	third := get(second.Next)
	if !strings.Contains(string(second.Items[0]), plain.ConsumerServiceID) || !strings.Contains(string(second.Items[0]), "handler.go:4") || !strings.Contains(string(third.Items[0]), broad.ConsumerServiceID) || !strings.Contains(string(third.Items[0]), "verify_usage") || third.Next != nil {
		t.Fatal(string(second.Items[0]), string(third.Items[0]))
	}
	q["expected_preview"] = first.ID
	q["section"] = "conditions"
	rules := get(q)
	if rules.Total != 1 || !strings.Contains(string(rules.Items[0]), "Query.name") {
		t.Fatal(rules)
	}
	q["section"] = "evidence"
	rows := get(q)
	if rows.Total != 2 || len(get(rows.Next).Items) != 1 {
		t.Fatal(rows)
	}
	q["section"] = "response_fields"
	if got := get(q); got.Total != 0 {
		t.Fatal(got)
	}
	for _, bad := range []map[string]any{{"offset": 1}, {"expected_contract_id": "wrong"}, {"interface_id": "missing"}, {"response_field": "name"}, {"operation": "*"}, {"operation": "query.sku"}} {
		bad["service"] = producer
		if bad["operation"] == nil {
			bad["operation"] = "Query.sku"
		}
		call(t, s, tool, bad, nil)
	}
	if _, err := s.store.SetReleaseCondition(ctx, other.ID, changed.UpdatedAt, nil); err != nil {
		t.Fatal(err)
	}
	if msg := call(t, s, tool, first.Next, nil); !strings.Contains(msg, "PREVIEW_CHANGED") {
		t.Fatal(msg)
	}
}

func TestPreviewKeepsSpecificMatchAcrossSources(t *testing.T) {
	links := []coordinator.EvidenceRow{
		{Source: "static", Match: "unknown_operation", CallSite: "config.go:1"},
		{Source: "declared", Match: "declared_wildcard"},
		{Source: "otlp", Match: "ambiguous_route", ObservedCalls: 3},
		{Source: "static", Match: "exact", ConsumerID: "client", InterfaceID: "rest", Operation: "GET /books", CallSite: "caller.go:123", Status: domain.DepActive},
	}
	for i, want := range []string{"service_only", "declared_wildcard", "possible_operation", "operation"} {
		for _, reverse := range []bool{false, true} {
			c := previewConsumer{Scope: "condition_only"}
			for j := 0; j <= i; j++ {
				k := j
				if reverse {
					k = i - j
				}
				c.observe(links[k])
			}
			if c.Scope != want || c.confirmed != (i == 3) || c.Site == "config.go:1" {
				t.Fatalf("want %s, got %+v", want, c)
			}
		}
	}
}

func TestPreviewDistinguishesTraceLinksFromClientHints(t *testing.T) {
	ctx := t.Context()
	s := databaseServer(t)
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	for _, id := range []string{"shop", "gateway"} {
		must(s.store.CreateService(ctx, &domain.Service{ID: id, Name: id}))
	}
	service := "shop"
	_, err := s.coordinator.Publish(ctx, coordinator.PublishInput{ServiceID: service, Interfaces: []coordinator.InterfaceSubmission{{InterfaceName: "api", Protocol: domain.ProtocolGraphQL, RawSpec: "type Query { price: Int stock: Int }"}}})
	must(err)
	args := map[string]any{"service": service, "operation": "Query.price"}
	observe := func(op string, paired int64) {
		must(s.store.RecordObservedOperation(ctx, &domain.ObservedOperation{ServiceID: service, Protocol: domain.ProtocolGraphQL, OperationKey: op, CallCount: 1}))
		must(s.store.UpsertDependency(ctx, &domain.ServiceDependency{ProducerServiceID: service, ConsumerServiceID: "gateway", Source: domain.SourceOTLP, OperationKey: op, CallCount: 1, LinkedServerSpans: paired}))
	}
	get := func() previewPage {
		t.Helper()
		var p previewPage
		call(t, s, "tessera_preview_operation", args, &p)
		return p
	}
	observe("Query.price", 0)
	observe("Query.stock", 1)
	a := get()
	if a.Linked != 0 || a.Unconfirmed != 1 || a.ServerCalls != 1 || len(a.Unknowns) == 0 {
		t.Fatal(a)
	}
	observe("Query.price", 1)
	b := get()
	if b.ID == a.ID || b.ServerCalls != 2 || b.Linked != 1 || b.Unconfirmed != 1 || len(b.Items) != 1 || b.Items[0].(map[string]any)["trace_linked"] != true {
		t.Fatal(b)
	}
	args["expected_preview"] = b.ID
	observe("Query.price", 1)
	if c := get(); c.Linked != 2 || c.Unconfirmed != 1 || c.ID != b.ID {
		t.Fatal(c)
	}
	delete(args, "expected_preview")
	args["operation"] = "Query.stock"
	if c := get(); c.Linked != 1 || c.Unconfirmed != 0 || len(c.Unknowns) != 0 {
		t.Fatal(c)
	}
	// The same key is now offered on two interfaces. Selecting either
	// contract cannot disambiguate the older, unscoped span.
	other, err := s.coordinator.Publish(ctx, coordinator.PublishInput{ServiceID: service, Interfaces: []coordinator.InterfaceSubmission{{InterfaceName: "partner", Protocol: domain.ProtocolGraphQL, RawSpec: "type Query { stock: Int }"}}})
	must(err)
	args["interface_id"] = other.Contracts[0].InterfaceID
	if c := get(); c.Linked != 0 || c.Unconfirmed != 1 || len(c.Unknowns) == 0 || len(c.Items) != 1 || c.Items[0].(map[string]any)["trace_linked"] != nil {
		t.Fatal(c)
	}
	args["operation"] = "Query.price"
	delete(args, "interface_id")
	if c := get(); c.Linked != 2 || c.Unconfirmed != 1 {
		t.Fatal(c)
	}
}

func TestPreviewRequiresActiveOperationEvidence(t *testing.T) {
	ctx := t.Context()
	s := databaseServer(t)
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	for _, id := range []string{"catalog", "expired", "potential", "empty", "active"} {
		must(s.store.CreateService(ctx, &domain.Service{ID: id, Name: id}))
	}
	pub, err := s.coordinator.Publish(ctx, coordinator.PublishInput{ServiceID: "catalog", Interfaces: []coordinator.InterfaceSubmission{{InterfaceName: "api", Protocol: domain.ProtocolGraphQL, RawSpec: "type Query { sku: String title: String }"}}})
	must(err)
	add := func(client string, source domain.DependencySource, status domain.DependencyStatus) {
		must(s.store.UpsertDependency(ctx, &domain.ServiceDependency{ConsumerServiceID: client, ProducerServiceID: "catalog", InterfaceID: pub.Contracts[0].InterfaceID, OperationKey: "Query.sku", Source: source, Status: status}))
	}
	add("expired", domain.SourceStatic, domain.DepStale)
	add("potential", domain.SourceStatic, domain.DepUnverified)
	add("empty", domain.SourceOTLP, domain.DepActive)
	args := map[string]any{"service": "catalog", "operation": "Query.sku"}
	var first previewPage
	raw := call(t, s, "tessera_preview_operation", args, &first)
	if first.ActiveCallers != 0 || len(first.Unknowns) == 0 || strings.Count(raw, "\"verify_usage\":true") != 3 {
		t.Fatal(raw)
	}
	add("active", domain.SourceDeclared, domain.DepActive)
	add("active", domain.SourceStatic, domain.DepActive)
	var second previewPage
	call(t, s, "tessera_preview_operation", args, &second)
	if second.ActiveCallers != 1 || len(second.Unknowns) > 0 || second.ID == first.ID || second.Total != 4 {
		t.Fatalf("%+v", second)
	}
}
