package mcp

import (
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
	var empty releaseCallerPage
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
	var first, last releaseCallerPage
	text := call(t, s, "tessera_release", args, &first)
	if first.Total != 2 || len(first.Items) != 1 || first.Items[0].ConsumerID != "a" || first.Next == nil || len(text) > 1600 {
		t.Fatal(text)
	}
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
	must(s.store.DeleteDependency(ctx, old))
	add("c", "Query.sku")
	if text := call(t, s, "tessera_release", first.Next, nil); !strings.Contains(text, "CALLER_COMPARISON_CHANGED") {
		t.Fatal(text)
	}
}
