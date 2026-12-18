package mcp

import (
	"strings"
	"testing"

	"github.com/ashita-ai/tessera/internal/coordinator"
	"github.com/ashita-ai/tessera/internal/domain"
)

func TestCompactReviewDefaults(t *testing.T) {
	s := databaseServer(t)
	ctx := t.Context()
	svc := domain.Service{Name: "orders"}
	if err := s.store.CreateService(ctx, &svc); err != nil {
		t.Fatal(err)
	}
	initial := coordinator.PublishInput{ServiceID: svc.ID, Interfaces: []coordinator.InterfaceSubmission{{InterfaceName: "orders", Protocol: domain.ProtocolGraphQL, RawSpec: "type Query { id: ID total: Int }"}}}
	if _, err := s.coordinator.Publish(ctx, initial); err != nil {
		t.Fatal(err)
	}
	const spec = "type Query { id: ID }"
	initial.Interfaces[0].RawSpec = spec
	proposal, err := s.coordinator.Publish(ctx, initial)
	if err != nil || proposal.ChangeSet == nil {
		t.Fatal(err, proposal)
	}
	for tool, args := range map[string]map[string]any{
		"tessera_pending_changesets": {"service": "orders"},
		"tessera_get_changeset":      {"changeset_id": proposal.ChangeSet.ID},
		"tessera_check_contract":     {"service": svc.ID, "protocol": "graphql", "interface_name": "orders", "raw_spec": spec},
	} {
		var out any
		def := call(t, s, tool, args, &out)
		args["compact"] = true
		short := call(t, s, tool, args, &out)
		args["compact"] = false
		long := call(t, s, tool, args, &out)
		if short != def || strings.Contains(short, spec) || !strings.Contains(short, "Query.total") || !strings.Contains(long, spec) || strings.Replace(long, spec, "", 1) != short {
			t.Fatalf("%s expected the same diff without the spec: %s vs %s", tool, def, long)
		}
	}
}
func TestPendingSummaryPaging(t *testing.T) {
	s := databaseServer(t)
	ctx := t.Context()
	svc := domain.Service{Name: "orders"}
	if err := s.store.CreateService(ctx, &svc); err != nil {
		t.Fatal(err)
	}
	for _, id := range []string{"first", "second"} {
		cs := domain.ChangeSet{ID: id, ServiceID: svc.ID, Title: "Remove field", Changes: []domain.InterfaceChange{{RawSpec: "sensitive"}}}
		if err := s.store.CreateChangeSet(ctx, &cs); err != nil {
			t.Fatal(err)
		}
	}
	const tool = "tessera_pending_changesets"
	var p pendingPage
	raw := call(t, s, tool, map[string]any{"summary_only": true, "limit": 1, "service": "orders"}, &p)
	if strings.Contains(raw, "sensitive") || len(p.Items) != 1 || p.Next["service"] != svc.ID || p.Next["after_id"] != p.Items[0].ID {
		t.Fatal(raw)
	}
	var next pendingPage
	call(t, s, tool, p.Next, &next)
	if len(next.Items) != 1 || next.Items[0].ID == p.Items[0].ID || next.Next != nil {
		t.Fatal(next)
	}
	for _, bad := range []map[string]any{{"summary_only": true, "offset": 3}, {"summary_only": true, "compact": false}, {"after_id": "first"}, {"summary_only": true, "after_id": "missing"}} {
		call(t, s, tool, bad, nil)
	}
}
