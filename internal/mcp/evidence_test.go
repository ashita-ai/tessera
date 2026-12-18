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
	if result.Evidence != nil {
		t.Fatal("unexpected evidence in compact check")
	}
	args["include_evidence"] = true
	call(t, s, "tessera_check_contract", args, &result)
	if result.Evidence == nil || len(result.Evidence.Rows) != 2 || result.Evidence.Retired != 1 {
		t.Fatal(result.Evidence)
	}
	args["summary_only"] = true
	var brief coordinator.CheckBrief
	text = call(t, s, "tessera_check_contract", args, &brief)
	if brief.Token != result.CheckToken || brief.Safe || brief.Blocking != 1 || len(brief.Consumers) != 1 || brief.Consumers[0].ID != client.ID || len(brief.Interfaces) != 1 || brief.Interfaces[0].BaselineContractID != i.ActiveContractID || brief.Evidence == nil || strings.Contains(text, "raw_spec") {
		t.Fatal(text)
	}
	args["compact"] = false
	if text = call(t, s, "tessera_check_contract", args, nil); !strings.Contains(text, "summary_only") {
		t.Fatal(text)
	}
	delete(args, "summary_only")
	args["compact"] = true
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
	call(t, s, "tessera_get_changeset", map[string]any{"changeset_id": pending[0].ID, "compact": false}, &review)
	if review.ChangeSet.Changes[0].RawSpec != candidate {
		t.Fatal("compact read mutated original")
	}
	id := proposal.ChangeSet.ID
	call(t, s, "tessera_release", map[string]any{"changeset_id": id}, nil)
	var p releasePage
	first := call(t, s, "tessera_release", map[string]any{"changeset_id": id, "phase": "proposed", "consumer_id": client.ID, "operation": "Query.sku", "limit": 1}, &p)
	if p.Decision != "pending" || p.Unmet != 1 || p.Matched != 2 || len(p.Items) != 1 || p.Next["expected_sha256"] != proposal.Receipt.SHA256 || p.Next["receipt_id"] != proposal.Receipt.ID || strings.Contains(first, "type Query") {
		t.Fatal(first)
	}
	_, contracts, err := s.coordinator.Acknowledge(ctx, id, client.ID, domain.AckApproved, "consumer", "", nil)
	if err != nil {
		t.Fatal(err)
	}
	var second releasePage
	call(t, s, "tessera_release", p.Next, &second)
	if second.Receipt != p.Receipt || second.Offset != 1 || second.Next != nil || second.Unmet != 1 {
		t.Fatal(second)
	}
	var release releasePage
	call(t, s, "tessera_release", map[string]any{"contract_id": contracts[0].ID, "section": "obligations"}, &release)
	if release.Unmet != 0 || release.Required != 1 || release.Decision != "approved" || release.UnauthenticatedApprovals != 1 || release.Proposal == nil || *release.Proposal != p.Receipt {
		t.Fatal(release)
	}
	live := map[string]any{"contract_id": contracts[0].ID, "section": "current", "limit": 1, "expected_sha256": release.Receipt.SHA256}
	var checked currentReleasePage
	check := call(t, s, "tessera_release", live, &checked)
	if !checked.Current || checked.BaselinesChecked || checked.Required != 1 || checked.Total != 0 || !checked.HasObservedTraffic || strings.Contains(check, "type Query") {
		t.Fatal(check)
	}
	for _, pins := range []any{nil, "invalid", []any{}, []any{""}, []any{1}, []any{map[string]any{}}, []any{current.ID, current.ID}} {
		live["from_contract_ids"] = pins
		call(t, s, "tessera_release", live, nil)
	}
	live["from_contract_ids"] = []string{contracts[0].ID}
	if msg := call(t, s, "tessera_release", live, nil); !strings.Contains(msg, "RELEASE_BASELINE_MISMATCH") || !strings.Contains(msg, "section=transition") {
		t.Fatal(msg)
	}
	live["from_contract_ids"] = []string{current.ID}
	call(t, s, "tessera_release", live, &checked)
	if !checked.Current || !checked.BaselinesChecked {
		t.Fatal(checked)
	}
	addCaller := func(name string) {
		t.Helper()
		svc := &domain.Service{Name: name}
		if err := s.store.CreateService(ctx, svc); err != nil {
			t.Fatal(err)
		}
		if err := s.store.UpsertDependency(ctx, &domain.ServiceDependency{ProducerServiceID: provider.ID, ConsumerServiceID: svc.ID, Source: domain.SourceStatic, OperationKey: "Query.sku"}); err != nil {
			t.Fatal(err)
		}
	}
	addCaller("reader")
	addCaller("index")
	var blocked, more currentReleasePage
	call(t, s, "tessera_release", live, &blocked)
	if blocked.Current || blocked.Total != 2 || len(blocked.Holds) != 1 || blocked.Holds[0].Operation != "Query.sku" || blocked.Next == nil {
		t.Fatal(blocked)
	}
	call(t, s, "tessera_release", blocked.Next, &more)
	if more.Current || !more.BaselinesChecked || more.Offset != 1 || more.Total != 2 || len(more.Holds) != 1 || more.Holds[0].ConsumerID == blocked.Holds[0].ConsumerID || more.Next != nil {
		t.Fatal(more)
	}
	pins := blocked.Next["from_contract_ids"]
	delete(blocked.Next, "from_contract_ids")
	if msg := call(t, s, "tessera_release", blocked.Next, nil); !strings.Contains(msg, "RELEASE_STATUS_CHANGED") {
		t.Fatal(msg)
	}
	blocked.Next["from_contract_ids"] = pins
	trace := map[string]any{"section": "transition", "contract_id": contracts[0].ID, "from_contract_ids": pins, "limit": 1}
	var firstPage, nextPage transitionPage
	reply := call(t, s, "tessera_release", trace, &firstPage)
	if !firstPage.BaselinesMatch || firstPage.Blocking != 3 || firstPage.ConsumersTotal != 3 || firstPage.Next == nil ||
		len(firstPage.Consumers) != 1 || len(firstPage.Evidence.Rows) != 1 || strings.Contains(reply, "type Query") || strings.Contains(reply, "safe_to_ship") {
		t.Fatal(reply)
	}
	call(t, s, "tessera_release", firstPage.Next, &nextPage)
	if nextPage.Offset != 1 || len(nextPage.Consumers) != 1 || nextPage.Consumers[0].ID == firstPage.Consumers[0].ID {
		t.Fatal(nextPage)
	}
	addCaller("reporting")
	if msg := call(t, s, "tessera_release", firstPage.Next, nil); !strings.Contains(msg, "RELEASE_STATUS_CHANGED") {
		t.Fatal(msg)
	}
	if msg := call(t, s, "tessera_release", blocked.Next, nil); !strings.Contains(msg, "RELEASE_STATUS_CHANGED") {
		t.Fatal(msg)
	}
	for _, invalid := range []map[string]any{
		{"section": "transition", "contract_id": contracts[0].ID},
		{"section": "transition", "contract_id": contracts[0].ID, "from_contract_ids": pins, "offset": 1},
		{"section": "transition", "contract_id": contracts[0].ID, "from_contract_ids": pins, "operation": "Query.sku"},
		{"section": "transition", "contract_id": contracts[0].ID, "from_contract_ids": pins, "expected_sha256": "wrong"},
		{"contract_id": contracts[0].ID, "from_contract_ids": []string{current.ID}},
		{"contract_id": contracts[0].ID, "section": "current", "consumer_id": client.ID},
		{"contract_id": contracts[0].ID, "section": "current", "offset": 1},
		{"contract_id": contracts[0].ID, "section": "current", "expected_sha256": p.Receipt.SHA256},
		{"changeset_id": id, "section": "current"},
		{"contract_id": contracts[0].ID, "expected_status": "stale"},
		{}, {"receipt_id": p.Receipt.ID, "changeset_id": id}, {"receipt_id": p.Receipt.ID, "phase": "proposed"},
		{"changeset_id": id, "expected_sha256": p.Receipt.SHA256}, {"changeset_id": id, "section": "obligations", "operation": "Query.sku"},
		{"receipt_id": p.Receipt.ID, "section": "interfaces", "consumer_id": client.ID},
	} {
		call(t, s, "tessera_release", invalid, nil)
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

func TestCompactBoundedMCPResponses(t *testing.T) {
	ctx := t.Context()
	s := databaseServer(t)

	apiSvc := domain.Service{Name: "orders-api", Kind: domain.NodeService}
	webSvc := domain.Service{Name: "web-app", Kind: domain.NodeService}
	dbSvc := domain.Service{Name: "orders-db", Kind: domain.NodeDatabase}
	otherSvc := domain.Service{Name: "isolated-worker", Kind: domain.NodeService}
	for _, svc := range []*domain.Service{&apiSvc, &webSvc, &dbSvc, &otherSvc} {
		if err := s.store.CreateService(ctx, svc); err != nil {
			t.Fatal(err)
		}
	}

	// Publish 30 GraphQL operations on orders-api so default max_operations (25) truncates cleanly.
	var sb strings.Builder
	sb.WriteString("type Query {\n")
	for i := 1; i <= 30; i++ {
		sb.WriteString("  op")
		sb.WriteString(string(rune('A' + (i-1)/26)))
		sb.WriteString(string(rune('a' + (i-1)%26)))
		sb.WriteString(": String\n")
	}
	sb.WriteString("}\n")
	published, err := s.coordinator.Publish(ctx, coordinator.PublishInput{
		ServiceID: apiSvc.ID,
		Interfaces: []coordinator.InterfaceSubmission{{
			InterfaceName: "graphql", Protocol: domain.ProtocolGraphQL, RawSpec: sb.String(),
		}},
	})
	if err != nil {
		t.Fatal(err)
	}
	ifaceID := published.Contracts[0].InterfaceID

	// Add 15 distinct operations called by web-app -> orders-api, plus 1 DB dep.
	for i := 1; i <= 15; i++ {
		op := "Query.op" + string(rune('A'+(i-1)/26)) + string(rune('a'+(i-1)%26))
		dep := domain.ServiceDependency{
			ConsumerServiceID: webSvc.ID,
			ProducerServiceID: apiSvc.ID,
			InterfaceID:       ifaceID,
			OperationKey:      op,
			Source:            domain.SourceStatic,
			CallSite:          "web/client.ts:" + string(rune('0'+i%10)),
		}
		if err := s.store.UpsertDependency(ctx, &dep); err != nil {
			t.Fatal(err)
		}
	}
	if err := s.store.UpsertDependency(ctx, &domain.ServiceDependency{
		ConsumerServiceID: apiSvc.ID,
		ProducerServiceID: dbSvc.ID,
		OperationKey:      "*",
		Source:            domain.SourceStatic,
	}); err != nil {
		t.Fatal(err)
	}

	// 1. Compact service map by default: sample_operations capped at 3 + omitted_operations = 12.
	var compactMap serviceMapSummary
	call(t, s, "tessera_service_map", map[string]any{}, &compactMap)
	if !compactMap.CompactSummary || compactMap.TotalNodes != 4 || compactMap.TotalEdges != 2 || compactMap.TotalOpLinks != 15 {
		t.Fatalf("unexpected compact map summary: %+v", compactMap)
	}
	var foundEdge *compactGraphEdge
	for i := range compactMap.Edges {
		if compactMap.Edges[i].ConsumerName == "web-app" && compactMap.Edges[i].ProducerName == "orders-api" {
			foundEdge = &compactMap.Edges[i]
		}
	}
	if foundEdge == nil || foundEdge.OperationCount != 15 || len(foundEdge.SampleOperations) != 3 || foundEdge.OmittedOperations != 12 {
		t.Fatalf("expected compact edge with 3 sample ops and 12 omitted, got %+v", foundEdge)
	}

	// 2. Filter service map by service & kind.
	var focused serviceMapSummary
	call(t, s, "tessera_service_map", map[string]any{"service": "orders-api", "kind": "service"}, &focused)
	if focused.TotalNodes != 2 || focused.TotalEdges != 1 {
		t.Fatalf("expected orders-api + web-app only (excluding db and isolated-worker), got %+v", focused)
	}

	// 3. include_operations=true returns full per-operation edge stats.
	var fullMap struct {
		Edges []struct {
			Operations []any `json:"operations"`
		} `json:"edges"`
	}
	call(t, s, "tessera_service_map", map[string]any{"service": "orders-api", "kind": "service", "include_operations": true}, &fullMap)
	if len(fullMap.Edges) != 1 || len(fullMap.Edges[0].Operations) != 15 {
		t.Fatalf("expected full 15 operations with include_operations=true, got %+v", fullMap)
	}

	// 4. tessera_inspect_service caps operation_keys at default 25 and includes consumers rollup.
	var info inspection
	call(t, s, "tessera_inspect_service", map[string]any{"service": "orders-api"}, &info)
	if len(info.Interfaces) != 1 || info.Interfaces[0].TotalOperations != 30 || len(info.Interfaces[0].OperationKeys) != 25 || info.Interfaces[0].OmittedOperations != 5 {
		t.Fatalf("expected 25/30 ops with 5 omitted, got %+v", info.Interfaces)
	}
	if len(info.Consumers) != 1 || info.Consumers[0].ConsumerServiceName != "web-app" || info.Consumers[0].OperationCount != 15 || info.Consumers[0].OmittedOperations != 12 {
		t.Fatalf("expected consumer rollup for web-app, got %+v", info.Consumers)
	}

	// 5. tessera_inspect_service operation_filter narrows both operation_keys and dependencies.
	var filtered inspection
	call(t, s, "tessera_inspect_service", map[string]any{"service": "orders-api", "operation_filter": "opAa"}, &filtered)
	if len(filtered.Interfaces[0].OperationKeys) != 1 || filtered.Interfaces[0].OperationKeys[0] != "Query.opAa" || filtered.TotalDependencies != 1 {
		t.Fatalf("operation_filter failed: %+v", filtered)
	}

	// 6. tessera_blast_radius caps per-hop operations/call_sites via default max_items (10) and custom max_items.
	var br blastReport
	call(t, s, "tessera_blast_radius", map[string]any{"service": "orders-api"}, &br)
	if len(br.ImpactedServices) != 1 || len(br.ImpactedServices[0].Operations) != 10 || br.ImpactedServices[0].OmittedOperations != 5 {
		t.Fatalf("expected blast radius capped at 10/15 ops, got %+v", br.ImpactedServices)
	}
	var brSmall blastReport
	call(t, s, "tessera_blast_radius", map[string]any{"service": "orders-api", "max_items": 4}, &brSmall)
	if len(brSmall.ImpactedServices[0].Operations) != 4 || brSmall.ImpactedServices[0].OmittedOperations != 11 {
		t.Fatalf("expected blast radius capped at 4/15 ops, got %+v", brSmall.ImpactedServices)
	}
}
