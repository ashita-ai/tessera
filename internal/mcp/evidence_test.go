package mcp

import (
	"encoding/json"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/ashita-ai/tessera/internal/coordinator"
	"github.com/ashita-ai/tessera/internal/domain"
	"github.com/ashita-ai/tessera/internal/engine"
	graphqlengine "github.com/ashita-ai/tessera/internal/engine/graphql"
	"github.com/ashita-ai/tessera/internal/store/sqlstore"
)

func databaseServer(t *testing.T) *Server {
	t.Helper()
	st, err := sqlstore.Open(t.Context(), "sqlite://:memory:")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	return NewServer(st, coordinator.New(st, engine.NewRegistry(graphqlengine.New()), nil, false), time.Hour)
}

func call(t *testing.T, s *Server, name string, args map[string]any, dst any) string {
	t.Helper()
	params, err := json.Marshal(map[string]any{"name": name, "arguments": args})
	if err != nil {
		t.Fatal(err)
	}
	r := s.Handle(t.Context(), rpcRequest{JSONRPC: "2.0", ID: 1, Method: "tools/call", Params: params})
	if r == nil || r.Error != nil {
		t.Fatalf("unexpected RPC response: %+v", r)
	}
	data, err := json.Marshal(r.Result)
	var tool struct {
		IsError           bool
		Content           []struct{ Text string }
		StructuredContent json.RawMessage
	}
	if err != nil || json.Unmarshal(data, &tool) != nil || len(tool.Content) != 1 {
		t.Fatalf("invalid result: %s %v", data, err)
	}
	text := tool.Content[0].Text
	if dst == nil {
		if !tool.IsError {
			t.Fatalf("expected tool error for %s, got %s", name, text)
		}
		return text
	}
	if tool.IsError || json.Unmarshal([]byte(text), dst) != nil {
		t.Fatalf("%s returned %s", name, text)
	}
	if strings.HasPrefix(text, "{") && string(tool.StructuredContent) != text {
		t.Fatalf("structured content differs from text: %s", data)
	}
	return text
}

func TestInspectThenCheck(t *testing.T) {
	ctx := t.Context()
	s := databaseServer(t)
	team := domain.Team{Name: "Orders", Slug: "orders"}
	if err := s.store.CreateTeam(ctx, &team); err != nil {
		t.Fatal(err)
	}
	provider := domain.Service{Name: "catalog", OTelServiceName: "catalog-http", OwnerTeamID: team.ID}
	client := domain.Service{Name: "checkout", OwnerTeamID: team.ID}
	for _, svc := range []*domain.Service{&provider, &client} {
		if err := s.store.CreateService(ctx, svc); err != nil {
			t.Fatal(err)
		}
	}
	initial := coordinator.PublishInput{ServiceID: provider.ID, Interfaces: []coordinator.InterfaceSubmission{{
		InterfaceName: "api", Protocol: domain.ProtocolGraphQL, RawSpec: "type Query { sku: ID, name: String }",
	}}}
	published, err := s.coordinator.Publish(ctx, initial)
	if err != nil {
		t.Fatal(err)
	}
	current := published.Contracts[0]
	for _, d := range []domain.ServiceDependency{
		{Source: domain.SourceDeclared, InterfaceID: current.InterfaceID, OperationKey: "Query.sku", UsedFields: []string{"sku"}},
		{Source: domain.SourceOTLP, OperationKey: "Query.sku", CallCount: 31, CallSite: "client/read.go:19"},
		{Source: domain.SourceStatic, OperationKey: "*", Status: domain.DepRejected},
	} {
		d.ConsumerServiceID, d.ProducerServiceID = client.ID, provider.ID
		if err := s.store.UpsertDependency(ctx, &d); err != nil {
			t.Fatal(err)
		}
	}
	var info inspection
	text := call(t, s, "tessera_inspect_service", map[string]any{"service": "catalog-http", "limit": 1}, &info)
	if info.ServiceID != provider.ID || info.OwnerTeamID != team.ID || len(info.Interfaces) != 1 || strings.Contains(text, "type Query") {
		t.Fatalf("incorrect producer or raw contract returned: %s", text)
	}
	i := info.Interfaces[0]
	if i.InterfaceName != "api" || i.ActiveContractID != current.ID || i.Version != current.Version || !slices.Equal(i.OperationKeys, []string{"Query.name", "Query.sku"}) {
		t.Fatalf("missing exact keys: %+v", i)
	}
	if info.TotalDependencies != 2 || info.NextOffset == nil || *info.NextOffset != 1 || len(info.Dependencies) != 1 || !strings.Contains(text, "used_fields") {
		t.Fatalf("invalid evidence page: %s", text)
	}
	d := info.Dependencies[0]
	if d.ObservedCalls != 31 || d.Source != domain.SourceOTLP || d.CallSite != "client/read.go:19" || d.ConsumerServiceName != client.Name || d.LastSeenAt.IsZero() {
		t.Fatalf("missing traffic evidence: %+v", d)
	}
	var page inspection
	call(t, s, "tessera_inspect_service", map[string]any{"service": provider.ID, "offset": *info.NextOffset}, &page)
	if len(page.Dependencies) != 1 || page.NextOffset != nil || !slices.Equal(page.Dependencies[0].UsedFields, []string{"sku"}) {
		t.Fatalf("missing second page: %+v", page)
	}

	var radius blastReport
	call(t, s, "tessera_blast_radius", map[string]any{"service": provider.Name, "operation": "Query.sku", "max_depth": 1}, &radius)
	if !slices.Equal(radius.MatchingInterfaces, []string{"api"}) || len(radius.ImpactedServices) != 1 || radius.ImpactedServices[0].OwnerTeamID != team.ID || radius.TotalObservedCalls != 31 {
		t.Fatalf("wrong radius: %+v", radius)
	}
	var unknown blastReport
	text = call(t, s, "tessera_blast_radius", map[string]any{"service": provider.Name, "operation": "Query.skew"}, &unknown)
	if unknown.TotalServices != 0 || !strings.Contains(text, "exact operation") || !strings.Contains(text, "safe") {
		t.Fatalf("missing unknown operation caveat: %s", text)
	}

	const candidate = "type Query { name: String }"
	args := map[string]any{"service": "catalog", "interface_name": i.InterfaceName, "expected_contract_id": i.ActiveContractID, "protocol": i.Protocol, "raw_spec": candidate, "compact": true, "require_baseline": true}
	var result coordinator.CheckResult
	text = call(t, s, "tessera_check_contract", args, &result)
	if result.SafeToShip || !result.RequiresProposal || len(result.AffectedServices) != 1 || result.AffectedServices[0].ServiceID != client.ID || len(result.AffectedServices[0].MigrationSteps) == 0 || strings.Contains(text, "type Query") {
		t.Fatalf("check did not identify consumer: %s", text)
	}
	args["expected_contract_id"] = "superseded"
	if text := call(t, s, "tessera_check_contract", args, nil); !strings.Contains(text, "CHECK_STALE") {
		t.Errorf("stale baseline: %s", text)
	}
	args["interface_name"], args["expected_contract_id"] = "typo", ""
	var missing coordinator.CheckResult
	call(t, s, "tessera_check_contract", args, &missing)
	if missing.SafeToShip || !slices.Equal(missing.MissingBaselines, []string{"typo"}) || !strings.Contains(missing.Summary, "tessera_inspect_service") {
		t.Errorf("incorrect missing baseline: %+v", missing)
	}
	var pending []domain.ChangeSet
	call(t, s, "tessera_pending_changesets", map[string]any{}, &pending)
	if len(pending) != 0 {
		t.Fatal("dry run created pending work")
	}
	initial.Interfaces[0].RawSpec = candidate
	proposal, err := s.coordinator.Publish(ctx, initial)
	if err != nil || proposal.ChangeSet == nil {
		t.Fatalf("proposal: %+v %v", proposal, err)
	}
	call(t, s, "tessera_pending_changesets", map[string]any{"service": "checkout"}, &pending)
	if len(pending) != 0 {
		t.Fatal("producer-only default changed")
	}
	call(t, s, "tessera_pending_changesets", map[string]any{"service": "checkout", "include_consumer": true, "compact": true}, &pending)
	if len(pending) != 1 || pending[0].ID != proposal.ChangeSet.ID || pending[0].Changes[0].RawSpec != "" {
		t.Fatalf("missing consumer work: %+v", pending)
	}
	var action struct {
		Next coordinator.ReviewAction `json:"next_action"`
		ID   string                   `json:"changeset_id"`
	}
	short := call(t, s, "tessera_get_changeset", map[string]any{"changeset_id": pending[0].ID, "action_only": true}, &action)
	if action.ID != pending[0].ID || action.Next.ServiceID != client.ID || action.Next.Question == "" || action.Next.Verification == "" || strings.Contains(short, "raw_spec") || strings.Contains(short, "acknowledgments") {
		t.Fatalf("action: %s", short)
	}
	var review coordinator.Review
	call(t, s, "tessera_get_changeset", map[string]any{"changeset_id": pending[0].ID, "compact": true}, &review)
	if review.ChangeSet.Changes[0].RawSpec != "" {
		t.Fatal("compact review leaked spec")
	}
	call(t, s, "tessera_get_changeset", map[string]any{"changeset_id": pending[0].ID}, &review)
	if review.ChangeSet.Changes[0].RawSpec != candidate {
		t.Fatal("compact read mutated original")
	}
}

func TestServiceNamesAndEnvironment(t *testing.T) {
	s := databaseServer(t)
	prod := domain.Service{Name: "catalog"}
	staging := domain.Service{Name: "catalog", Environment: "staging"}
	for _, svc := range []*domain.Service{&prod, &staging} {
		if err := s.store.CreateService(t.Context(), svc); err != nil {
			t.Fatal(err)
		}
	}
	if msg := call(t, s, "tessera_inspect_service", map[string]any{"service": "catalog"}, nil); !strings.Contains(msg, "Multiple") {
		t.Fatal(msg)
	}
	if msg := call(t, s, "tessera_blast_radius", map[string]any{"service": prod.ID, "environment": "staging"}, nil); !strings.Contains(msg, "environment") {
		t.Fatal(msg)
	}
	var info inspection
	call(t, s, "tessera_inspect_service", map[string]any{"service": "catalog", "environment": "staging"}, &info)
	if info.ServiceID != staging.ID || info.Environment != "staging" || len(info.Unknowns) == 0 || len(info.Interfaces) != 0 {
		t.Fatalf("wrong baseline or missing caveats: %+v", info)
	}
	if err := s.store.UpsertDependency(t.Context(), &domain.ServiceDependency{ConsumerServiceID: prod.ID, ProducerServiceID: staging.ID, Source: domain.SourceStatic, OperationKey: "*", Status: domain.DepUnverified}); err != nil {
		t.Fatal(err)
	}
	var radius blastReport
	text := call(t, s, "tessera_blast_radius", map[string]any{"service": staging.ID, "operation": "Query.item"}, &radius)
	if radius.TotalServices != 1 || !strings.Contains(text, "Wildcard") || !strings.Contains(text, "No observed calls") {
		t.Fatalf("overstated static evidence: %s", text)
	}
}
