package mcp

import (
	"encoding/base64"
	"encoding/json"
	"fmt"
	"strings"
	"testing"

	"github.com/ashita-ai/tessera/internal/coordinator"
	"github.com/ashita-ai/tessera/internal/domain"
)

func TestInspectSectionsAndStaleEvidence(t *testing.T) {
	ctx := t.Context()
	s := databaseServer(t)
	producer := domain.Service{Name: "catalog"}
	buyer := domain.Service{Name: "checkout"}
	archive := domain.Service{Name: "archive"}
	for _, svc := range []*domain.Service{&producer, &buyer, &archive} {
		if err := s.store.CreateService(ctx, svc); err != nil {
			t.Fatal(err)
		}
	}
	in := coordinator.PublishInput{ServiceID: producer.ID}
	for _, name := range []string{"rest", "mirror"} {
		in.Interfaces = append(in.Interfaces, coordinator.InterfaceSubmission{InterfaceName: name, Protocol: domain.ProtocolGraphQL, RawSpec: "type Query { order: ID, sku: String }"})
	}
	pub, err := s.coordinator.Publish(ctx, in)
	if err != nil {
		t.Fatal(err)
	}
	iface := pub.Contracts[0].InterfaceID
	var fields []string
	for i := 0; i < 19; i++ {
		fields = append(fields, fmt.Sprintf("field%d", i))
	}
	declared := domain.ServiceDependency{ConsumerServiceID: buyer.ID, ProducerServiceID: producer.ID, Source: domain.SourceDeclared, InterfaceID: iface, OperationKey: "Query.sku", UsedFields: fields}
	if err := s.store.UpsertDependency(ctx, &declared); err != nil {
		t.Fatal(err)
	}
	for _, d := range []domain.ServiceDependency{
		{ConsumerServiceID: buyer.ID, Source: domain.SourceOTLP, InterfaceID: iface, OperationKey: "Query.sku", CallCount: 17},
		{ConsumerServiceID: archive.ID, Source: domain.SourceOTLP, OperationKey: "GET /unknown/customer-secret", CallCount: 3},
		{ConsumerServiceID: archive.ID, Source: domain.SourceStatic, OperationKey: "*", CallSite: "archive/main.go:5"},
		{ConsumerServiceID: archive.ID, Source: domain.SourceStatic, OperationKey: "Query.order", Status: domain.DepRejected},
	} {
		d.ProducerServiceID = producer.ID
		if err := s.store.UpsertDependency(ctx, &d); err != nil {
			t.Fatal(err)
		}
	}
	const name = "tessera_inspect_service"
	terms := map[string]any{"service": "catalog", "section": "terms", "dependency_id": declared.ID, "limit": 3}
	var before termsPage
	if text := call(t, s, name, terms, &before); len(text) > 1450 || before.Total != 19 || before.Next == nil || before.Next.Expected != before.InspectionID || before.All || len(before.Terms.UsedFields) != 3 || len(before.InspectionID) != 64 {
		t.Fatal(text)
	}
	next := map[string]any{"service": producer.ID, "section": "terms", "dependency_id": declared.ID, "limit": 3, "offset": 3, "expected_inspection": before.InspectionID}
	var second termsPage
	call(t, s, name, next, &second)
	if second.InspectionID != before.InspectionID || second.Offset != 3 || second.Terms.UsedFields[0] == before.Terms.UsedFields[0] {
		t.Fatal(second)
	}
	for _, args := range []map[string]any{
		{"service": "archive", "section": "terms", "dependency_id": declared.ID},
		{"service": "catalog", "section": "terms", "dependency_id": declared.ID, "offset": 1},
		{"service": "catalog", "section": "terms", "consumer_id": buyer.ID},
	} {
		if got := call(t, s, name, args, nil); !strings.Contains(got, "INVALID_INPUT") {
			t.Fatal(got)
		}
	}
	type page struct {
		ID       string `json:"inspection_id"`
		Total    int
		Summary  inspectionSummary
		Coverage coordinator.ServiceCoverage `json:"service_coverage"`
		Items    []json.RawMessage
		Next     map[string]any `json:"next_arguments"`
	}
	read := func(args map[string]any) page {
		t.Helper()
		var p page
		text := call(t, s, name, args, &p)
		if strings.Contains(text, "customer-secret") || strings.Contains(text, "verification_key") || strings.Contains(text, "type Query") {
			t.Fatal(text)
		}
		return p
	}
	q := map[string]any{"service": "catalog", "section": "summary", "limit": 1}
	first := read(q)
	if first.ID == "" || first.Total != 2 || first.Next["expected_inspection"] != first.ID || first.Next["service"] != producer.ID || first.Summary.Conditions != 0 || first.Summary.Operations != 4 || first.Summary.Declared != 1 || first.Summary.Static != 1 || first.Summary.Observed != 2 || first.Summary.Unknown != 2 {
		t.Fatalf("%+v", first)
	}
	last := read(first.Next)
	if last.ID != first.ID || last.Next != nil || len(last.Items) != 1 || string(last.Items[0]) == string(first.Items[0]) {
		t.Fatal(last)
	}
	d, err := s.store.GetDependency(ctx, declared.ID)
	if err != nil {
		t.Fatal(err)
	}
	key := base64.StdEncoding.EncodeToString(make([]byte, 32))
	u, err := s.store.SetReleaseCondition(ctx, d.ID, d.UpdatedAt, &domain.ReleaseCondition{ID: "signed-control", Trigger: domain.SignedInterface, VerificationKey: key})
	if err != nil {
		t.Fatal(err)
	}
	if msg := call(t, s, name, first.Next, nil); !strings.Contains(msg, "INSPECTION_CHANGED") {
		t.Fatal(msg)
	}
	if msg := call(t, s, name, next, nil); !strings.Contains(msg, "AGREEMENT_CHANGED") {
		t.Fatal(msg)
	}
	var current termsPage
	call(t, s, name, terms, &current)
	if current.InspectionID == before.InspectionID || current.Terms.Condition == nil || current.Terms.Condition.VerificationKey != key {
		t.Fatal(current)
	}
	changed := read(q)
	if changed.ID == first.ID || changed.Summary.Signed != 1 || changed.Summary.Conditions != 1 || !strings.Contains(string(changed.Items[0]), buyer.ID) {
		t.Fatalf("%+v", changed)
	}
	agreements := read(map[string]any{"service": producer.ID, "section": "agreements", "expected_inspection": changed.ID, "consumer_id": buyer.ID, "interface_id": iface, "operation_filter": "SKu"})
	c := agreements.Coverage
	if agreements.Total != 1 || c.ActiveOperations != 4 || c.WithCallers != 1 || c.Specific != 1 || c.Unresolved != 2 || c.Observed != 1 || c.Conditioned != 1 || c.Declared != 1 {
		t.Fatalf("%+v", agreements)
	}
	var agreement coordinator.ServiceCaller
	if err := json.Unmarshal(agreements.Items[0], &agreement); err != nil || agreement.DeclarationID != declared.ID || agreement.ConditionID != "signed-control" || agreement.Callers != 1 || len(agreement.Sources) != 2 || agreement.New || agreement.TraceLinked {
		t.Fatalf("%v %+v", err, agreement)
	}
	control := read(map[string]any{"service": producer.ID, "section": "agreements", "interface_id": pub.Contracts[1].InterfaceID})
	if control.Total != 0 || control.Coverage.WithCallers != 1 {
		t.Fatal(control)
	}
	ops := read(map[string]any{"service": producer.ID, "section": "operations", "interface_id": iface, "operation_filter": "SKU", "expected_inspection": changed.ID})
	if ops.Total != 1 || !strings.Contains(string(ops.Items[0]), iface) {
		t.Fatal(ops)
	}
	ifs := read(map[string]any{"service": producer.ID, "section": "interfaces", "limit": 1})
	if ifs.Total != 2 || !strings.Contains(string(ifs.Items[0]), "active_contract_id") || strings.Contains(string(ifs.Items[0]), "operation_keys") {
		t.Fatal(ifs)
	}
	conds := read(map[string]any{"service": producer.ID, "section": "conditions", "interface_id": iface, "consumer_id": buyer.ID})
	if conds.Total != 1 || !strings.Contains(string(conds.Items[0]), "signed_interface_change") || !strings.Contains(string(conds.Items[0]), `"omitted_fields":7`) {
		t.Fatal(conds)
	}
	full := read(map[string]any{"service": producer.ID, "section": "fields", "dependency_id": declared.ID, "limit": 11})
	if full.Total != 19 || len(full.Items) != 11 || len(read(full.Next).Items) != 8 {
		t.Fatal(full)
	}
	links := read(map[string]any{"service": producer.ID, "section": "dependencies", "consumer_id": buyer.ID})
	if links.Total != 2 || !strings.Contains(fmt.Sprintf("%s", links.Items), `"declaration_id"`) {
		t.Fatal(string(links.Items[0]), string(links.Items[1]))
	}
	wild := read(map[string]any{"service": "catalog", "section": "dependencies", "operation_filter": "no-match"})
	if wild.Total != 2 {
		t.Fatal(wild)
	}
	if _, err := s.store.SetReleaseCondition(ctx, d.ID, u.UpdatedAt, nil); err != nil {
		t.Fatal(err)
	}
	if msg := call(t, s, name, full.Next, nil); !strings.Contains(msg, "INSPECTION_CHANGED") {
		t.Fatal(msg)
	}
	for _, bad := range []map[string]any{
		{"section": "conditions", "operation_filter": "x"}, {"section": "operations", "interface_id": "missing"}, {"section": "conditions", "consumer_id": "missing"}, {"consumer_id": buyer.ID}, {"section": "fields"}, {"section": "interfaces", "max_operations": 4}, {"section": "dependencies", "offset": 5}, {"section": "summary", "dependency_id": d.ID},
	} {
		bad["service"] = producer.ID
		call(t, s, name, bad, nil)
	}
}

func TestInspectionPinCoversPolicyNotSamples(t *testing.T) {
	d := domain.ServiceDependency{ID: "dep", Source: domain.SourceOTLP, OperationKey: "GET /private", CallCount: 10}
	id := func() string { return inspectionID(&inspection{ServiceID: "one"}, []domain.ServiceDependency{d}) }
	before := id()
	d.CallCount = 20
	if id() != before {
		t.Error("sample invalidated page")
	}
	d.Status = domain.DepStale
	if id() == before {
		t.Error("stale state kept page")
	}
}
