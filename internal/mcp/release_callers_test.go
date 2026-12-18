package mcp

import (
	"encoding/json"
	"maps"
	"strings"
	"testing"

	"github.com/ashita-ai/tessera/internal/coordinator"
	"github.com/ashita-ai/tessera/internal/domain"
)

func TestReleaseCallerPagesBindUnderlyingLinks(t *testing.T) {
	s := databaseServer(t)
	ctx := t.Context()
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	for _, id := range []string{"catalog", "a", "b", "c"} {
		must(s.store.CreateService(ctx, &domain.Service{ID: id, Name: id}))
	}
	publish := func(spec string) domain.Contract {
		t.Helper()
		result, err := s.coordinator.Publish(ctx, coordinator.PublishInput{ServiceID: "catalog", Interfaces: []coordinator.InterfaceSubmission{{InterfaceName: "api", Protocol: domain.ProtocolGraphQL, RawSpec: spec}}})
		must(err)
		return result.Contracts[0]
	}
	before := publish("type Query { sku: String price: Int }")
	after := publish("type Query { sku(locale: String): String price: Int }")
	args := map[string]any{"section": "callers", "contract_id": after.ID, "limit": 1}
	call(t, s, "tessera_release", args, nil)
	args["from_contract_ids"] = []string{before.ID}
	var empty releaseCallerPage[coordinator.CallerChange]
	call(t, s, "tessera_release", args, &empty)
	if empty.Status != "publication" || empty.Total != 0 || empty.Items == nil {
		t.Fatal(empty)
	}
	add := func(id, op string) string {
		t.Helper()
		d := &domain.ServiceDependency{ProducerServiceID: "catalog", ConsumerServiceID: id, InterfaceID: before.InterfaceID, OperationKey: op, Source: domain.SourceStatic}
		must(s.store.UpsertDependency(ctx, d))
		return d.ID
	}
	add("a", "Query.sku")
	old := add("b", "Query.sku")
	var first, last releaseCallerPage[coordinator.CallerChange]
	text := call(t, s, "tessera_release", args, &first)
	if first.Total != 2 || len(first.Items) != 1 || first.Items[0].ConsumerID != "a" || first.Next == nil || len(text) > 1600 {
		t.Fatal(text)
	}
	// Decode the flat envelope and the first row as a client predating
	// agreement pages would. The shared page struct must preserve both.
	var oldClient struct {
		Contract string `json:"contract_id"`
		Summary  struct {
			New int `json:"new_links"`
		} `json:"caller_changes"`
		Items []struct {
			Consumer string `json:"consumer_id"`
			Op       string `json:"operation"`
		} `json:"items"`
	}
	if err := json.Unmarshal([]byte(text), &oldClient); err != nil || oldClient.Contract != after.ID || oldClient.Summary.New != 2 || len(oldClient.Items) != 1 || oldClient.Items[0].Consumer != "a" || oldClient.Items[0].Op != "Query.sku" {
		t.Fatalf("client lost caller details: %+v, %v", oldClient, err)
	}
	filtered := maps.Clone(args)
	filtered["section"] = "agreements"
	var links releaseCallerPage[coordinator.CallerAgreement]
	call(t, s, "tessera_release", filtered, &links)
	if links.Total != 2 || len(links.Items) != 1 || links.Items[0].ConsumerID != "a" || links.Next == nil || links.Next["section"] != "agreements" || links.Summary.Agreements.Declared != 0 {
		t.Fatal(links)
	}
	wrong := maps.Clone(links.Next)
	wrong["section"] = "callers"
	call(t, s, "tessera_release", wrong, nil)
	add("c", "Query.price")
	call(t, s, "tessera_release", first.Next, &last)
	if last.Next != nil || len(last.Items) != 1 || last.Items[0].ConsumerID != "b" || last.Summary.NewLinks != 2 {
		t.Fatal(last)
	}
	for name, value := range map[string]any{"expected_status": "", "expected_sha256": "bad", "from_contract_ids": []string{after.ID}, "consumer_id": "a", "operation": "Query.sku"} {
		bad := maps.Clone(first.Next)
		bad[name] = value
		call(t, s, "tessera_release", bad, nil)
	}
	var later releaseCallerPage[coordinator.CallerAgreement]
	call(t, s, "tessera_release", links.Next, &later)
	if later.Next != nil || len(later.Items) != 1 || later.Items[0].ConsumerID != "b" {
		t.Fatal(later)
	}
	must(s.store.DeleteDependency(ctx, old))
	add("c", "Query.sku")
	if text := call(t, s, "tessera_release", links.Next, nil); !strings.Contains(text, "CALLER_COMPARISON_CHANGED") {
		t.Fatal(text)
	}
	if text := call(t, s, "tessera_release", first.Next, nil); !strings.Contains(text, "CALLER_COMPARISON_CHANGED") {
		t.Fatal(text)
	}
}

func TestBreakingCoverageAcrossReviewedAndUnreviewedOperations(t *testing.T) {
	s := databaseServer(t)
	ctx := t.Context()
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	for _, id := range []string{"catalog", "buyer", "reader"} {
		must(s.store.CreateService(ctx, &domain.Service{ID: id, Name: id}))
	}
	input := func(fields string) coordinator.PublishInput {
		return coordinator.PublishInput{ServiceID: "catalog", Interfaces: []coordinator.InterfaceSubmission{{InterfaceName: "api", Protocol: domain.ProtocolGraphQL, RawSpec: "type Query { " + fields + " }"}}}
	}
	old, err := s.coordinator.Publish(ctx, input("keep: ID sku: String tax: Int price: Int"))
	must(err)
	before := old.Contracts[0]
	add := func(consumer, op string) {
		must(s.store.UpsertDependency(ctx, &domain.ServiceDependency{ProducerServiceID: "catalog", ConsumerServiceID: consumer, InterfaceID: before.InterfaceID, OperationKey: op, Source: domain.SourceStatic}))
	}
	add("buyer", "Query.sku")
	add("reader", "Query.keep")
	// A specific reader of keep cannot establish coverage of tax.
	only, err := s.coordinator.Check(ctx, input("keep: ID sku: String price: Int"))
	must(err)
	if !only.SafeToShip || only.BreakingCoverage == nil || only.BreakingCoverage.WithoutCaller != 1 || only.BreakingCoverage.Example.Operation != "Query.tax" {
		t.Fatalf("%+v", only)
	}
	candidate := input("keep: ID")
	var check coordinator.CheckBrief
	body := call(t, s, "tessera_check_contract", map[string]any{"service": "catalog", "protocol": "graphql", "interface_name": "api", "raw_spec": candidate.Interfaces[0].RawSpec, "summary_only": true}, &check)
	if check.Safe || check.Blocking != 1 || check.BreakingCoverage == nil || check.BreakingCoverage.Operations != 3 || check.BreakingCoverage.WithoutCaller != 2 || check.BreakingCoverage.Example.Operation != "Query.price" {
		t.Fatal(body)
	}
	proposal, err := s.coordinator.Publish(ctx, candidate)
	must(err)
	_, published, err := s.coordinator.Acknowledge(ctx, proposal.ChangeSet.ID, "buyer", domain.AckApproved, "buyer", "", nil)
	must(err)
	args := map[string]any{"section": "missing_callers", "contract_id": published[0].ID, "from_contract_ids": []string{before.ID}, "limit": 1}
	read := func(a map[string]any) releaseCallerPage[coordinator.CallerGap] {
		t.Helper()
		var page releaseCallerPage[coordinator.CallerGap]
		call(t, s, "tessera_release", a, &page)
		return page
	}
	traces := maps.Clone(args)
	traces["section"] = "missing_traces"
	traces["max_breaking_trace_age"] = "24h"
	links := read(traces)
	if links.Total != 3 || links.Next == nil || links.Next["max_breaking_trace_age"] != "24h0m0s" || links.Items[0].TraceGap != "no_server_span" {
		t.Fatal(links)
	}
	if read(links.Next).Offset != 1 {
		t.Fatal("page did not advance")
	}
	links.Next["max_breaking_trace_age"] = "48h"
	if msg := call(t, s, "tessera_release", links.Next, nil); !strings.Contains(msg, "CALLER_COMPARISON_CHANGED") {
		t.Fatal(msg)
	}
	for _, bad := range []string{"", "0s", "-1h", "24"} {
		traces["max_breaking_trace_age"] = bad
		call(t, s, "tessera_release", traces, nil)
	}
	traces["section"] = "missing_callers"
	traces["max_breaking_trace_age"] = "1h"
	call(t, s, "tessera_release", traces, nil)
	first := read(args)
	if first.Status != "publication" || first.Total != 2 || first.Summary.CurrentLinks != 1 || first.Items[0].Operation != "Query.price" || first.Next == nil {
		t.Fatalf("%+v", first)
	}
	second := read(first.Next)
	if second.Total != 2 || second.Items[0].Operation != "Query.tax" || second.Next != nil || second.Items[0].InterfaceID != before.InterfaceID {
		t.Fatalf("%+v", second)
	}
	add("reader", "Query.tax")
	if got := call(t, s, "tessera_release", first.Next, nil); !strings.Contains(got, "CALLER_COMPARISON_CHANGED") {
		t.Fatal(got)
	}
	if now := read(args); now.Status != "publication_held" || now.Total != 1 || now.Items[0].Operation != "Query.price" {
		t.Fatalf("%+v", now)
	}
}
