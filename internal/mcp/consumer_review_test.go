package mcp

import (
	"encoding/base64"
	"fmt"
	"maps"
	"strings"
	"testing"

	"github.com/ashita-ai/tessera/internal/coordinator"
	"github.com/ashita-ai/tessera/internal/domain"
)

func TestConsumerReviewPages(t *testing.T) {
	s := databaseServer(t)
	ctx := t.Context()
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	for _, id := range []string{"catalog", "buyer", "archive", "unrelated"} {
		must(s.store.CreateService(ctx, &domain.Service{ID: id, Name: id}))
	}
	publish := func(spec string) *coordinator.PublishResult {
		t.Helper()
		result, err := s.coordinator.Publish(ctx, coordinator.PublishInput{ServiceID: "catalog", Interfaces: []coordinator.InterfaceSubmission{{InterfaceName: "api", Protocol: domain.ProtocolGraphQL, RawSpec: spec}}})
		must(err)
		return result
	}
	before := publish("type Query { keep: ID sku: ID price: Int count: Int tax: Int }")
	iface := before.Contracts[0].InterfaceID
	key := base64.StdEncoding.EncodeToString(make([]byte, 32))
	var fields []string
	for i := range 80 {
		fields = append(fields, fmt.Sprintf("field%02d", i))
	}
	for _, op := range []string{"sku", "price", "count", "tax"} {
		d := &domain.ServiceDependency{ConsumerServiceID: "buyer", ProducerServiceID: "catalog", Source: domain.SourceDeclared, InterfaceID: iface, OperationKey: "Query." + op, UsedFields: fields}
		must(s.store.UpsertDependency(ctx, d))
		current, err := s.store.GetDependency(ctx, d.ID)
		must(err)
		_, err = s.store.SetReleaseCondition(ctx, d.ID, current.UpdatedAt, &domain.ReleaseCondition{ID: op, Trigger: domain.SignedOperation, VerificationKey: key})
		must(err)
	}
	must(s.store.UpsertDependency(ctx, &domain.ServiceDependency{ConsumerServiceID: "archive", ProducerServiceID: "catalog", Source: domain.SourceStatic, InterfaceID: iface, OperationKey: "Query.sku", CallSite: "other.go:5"}))
	older := publish("type Query { keep: ID price: Int }").ChangeSet.ID
	id := publish("type Query { keep: ID }").ChangeSet.ID
	_, _, err := s.coordinator.Acknowledge(ctx, id, "archive", domain.AckBlocked, "tester", "other notes", nil)
	must(err)

	const pending, get = "tessera_pending_changesets", "tessera_get_changeset"
	var first, last, empty inboxPage
	call(t, s, pending, map[string]any{"consumer_id": "unrelated"}, &empty)
	if empty.Items == nil || len(empty.Items) != 0 || empty.Next != nil {
		t.Fatal(empty)
	}
	call(t, s, pending, map[string]any{"consumer_id": "buyer", "limit": 1}, &first)
	if len(first.Items) != 1 || first.Items[0].ID != id || !first.Items[0].Consumer.Required || first.Next["after_id"] != id {
		t.Fatal(first)
	}
	call(t, s, pending, first.Next, &last)
	if len(last.Items) != 1 || last.Items[0].ID != older || last.Next != nil {
		t.Fatal(last)
	}
	for _, args := range []map[string]any{
		{"consumer_id": "unknown"}, {"consumer_id": " "}, {"consumer_id": "buyer", "service": "catalog"},
		{"consumer_id": "buyer", "offset": 1}, {"consumer_id": "unrelated", "after_id": id},
	} {
		call(t, s, pending, args, nil)
	}
	// The global queue points to the other consumer's block.
	var global struct {
		Next coordinator.ReviewAction `json:"next_action"`
	}
	call(t, s, get, map[string]any{"changeset_id": id, "action_only": true}, &global)
	if global.Next.Kind != "resolve_block" {
		t.Fatal(global)
	}
	read := func(args map[string]any) consumerReviewPage {
		t.Helper()
		var p consumerReviewPage
		text := call(t, s, get, args, &p)
		for _, hidden := range []string{"other notes", "other.go", "archive", "type Query", "field79"} {
			if strings.Contains(text, hidden) {
				t.Fatalf("unexpected %s in %s", hidden, text)
			}
		}
		if len(text) > 5000 {
			t.Fatalf("large review (%d bytes): %s", len(text), text)
		}
		return p
	}
	args := maps.Clone(first.Items[0].Review)
	args["action_only"], args["limit"] = true, 2
	action := read(args)
	if action.NextAction.Kind != "verify_signed_check" || action.Impact != nil || action.NextAction.SignedCheck != nil || action.VerificationKeys != 1 || action.Requirements != 4 || action.FinalApproval || action.PreviousID != "none" || action.Next["expected_review"] != action.ReviewID {
		t.Fatalf("%+v", action)
	}
	page := read(action.Next)
	if len(page.Impact.Requirements) != 2 || len(page.MoreFields) != 2 || page.MoreFields[0].Omitted != 68 || len(page.Impact.Requirements[0].UsedFields) != 12 {
		t.Fatal(page)
	}
	var lookup inspectionPage
	call(t, s, "tessera_inspect_service", page.MoreFields[0].Inspect, &lookup)
	if lookup.Total != 80 || lookup.Next == nil {
		t.Fatal(lookup)
	}
	next := read(page.Next)
	if next.ReviewID != page.ReviewID || next.Offset != 2 || len(next.Impact.Requirements) != 2 || next.Impact.Requirements[0].ID == page.Impact.Requirements[0].ID {
		t.Fatal(next)
	}
	for _, args := range []map[string]any{
		{"changeset_id": id, "offset": 1, "consumer_id": "buyer"}, {"changeset_id": id, "consumer_id": "buyer", "compact": false},
		{"changeset_id": id, "limit": 1}, {"changeset_id": id, "consumer_id": "buyer", "action_only": true, "offset": 0},
	} {
		call(t, s, get, args, nil)
	}
	_, _, err = s.coordinator.Acknowledge(ctx, id, "archive", domain.AckApproved, "tester", "", nil)
	must(err)
	if msg := call(t, s, get, page.Next, nil); !strings.Contains(msg, "CONSUMER_REVIEW_CHANGED") {
		t.Fatal(msg)
	}
	if updated := read(args); !updated.FinalApproval || updated.ReviewID == page.ReviewID {
		t.Fatal(updated)
	}
}
