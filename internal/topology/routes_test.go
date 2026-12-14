package topology

import (
	"slices"
	"testing"
	"time"

	"github.com/ashita-ai/tessera/internal/domain"
	"github.com/ashita-ai/tessera/internal/store"
)

func TestRouteGroupingPreservesTies(t *testing.T) {
	const (
		order   = "GET /orders/{id}/{item}"
		product = "GET /{resource}/paid/{product}"
		literal = "GET /orders/paid/report"
		broad   = "GET /{resource}/{status}/{key}"
	)
	routes := map[string]domain.Operation{order: {}, product: {}, literal: {}, broad: {}}
	for _, tc := range []struct {
		path, group string
		matches     []string
	}{
		{"GET /orders/paid/987", "GET /orders/paid/{}", []string{order, product}},
		{"GET /orders/paid/report", literal, []string{literal}},
		{"GET /orders/late/987", order, []string{order}},
		{product, product, []string{product}},
		{"GET /purchases/late/987", broad, []string{broad}},
		{"POST /orders/paid/987", "", nil},
	} {
		group := MatchContractOp(tc.path, routes)
		if group != tc.group {
			t.Errorf("group %q = %q, want %q", tc.path, group, tc.group)
		}
		for _, key := range []string{tc.path, group} {
			if got := MatchContractRoutes(key, routes); !slices.Equal(got, tc.matches) {
				t.Errorf("routes for %q = %v, want %v", key, got, tc.matches)
			}
		}
	}
}

func TestAmbiguousTrafficIsInsufficientForDriftAttribution(t *testing.T) {
	const first, second, other = "GET /orders/{id}", "GET /orders/{ref}", "GET /unused"
	const group = "GET /orders/{}"
	now := time.Now()
	old := now.Add(-48 * time.Hour)
	cutoff := now.Add(-24 * time.Hour)
	budget := 10.0
	contracts := []store.ActiveContractSummary{
		{InterfaceID: "public", Protocol: domain.ProtocolOpenAPI, OperationKeys: []string{first, other}, PublishedAt: old, Guarantees: &domain.ServiceGuarantees{LatencyP99Ms: &budget}},
		{InterfaceID: "internal", Protocol: domain.ProtocolOpenAPI, OperationKeys: []string{second}, PublishedAt: old},
	}
	svc := domain.Service{ID: "orders"}
	active := map[string]*store.ActiveContractSummary{first: &contracts[0], second: &contracts[1], other: &contracts[0]}
	var findings []domain.DriftFinding
	add := func(f domain.DriftFinding) { findings = append(findings, f) }
	operationDrift(svc, []domain.ObservedOperation{{
		Protocol: domain.ProtocolOpenAPI, OperationKey: group, FirstSeenAt: old, LastSeenAt: now, LatencyP99Ms: 90, CallCount: 2,
	}}, active, nil, cutoff, add)
	if len(findings) != 1 || findings[0].Kind != domain.DriftZombieOperation || findings[0].OperationKey != other {
		t.Fatalf("wrong operation findings: %+v", findings)
	}
	findings = nil
	decl := func(iface, op string) domain.ServiceDependency {
		return domain.ServiceDependency{ID: op, ConsumerServiceID: "web", ConsumerServiceName: "web", InterfaceID: iface, OperationKey: op, FirstSeenAt: old, Source: domain.SourceDeclared, Status: domain.DepActive}
	}
	dependencyDrift(svc, []domain.ServiceDependency{
		decl("public", first), decl("internal", second), decl("public", other),
		{ConsumerServiceID: "web", ConsumerServiceName: "web", OperationKey: group, FirstSeenAt: old, LastSeenAt: now, CallCount: 2, Source: domain.SourceOTLP},
	}, indexRoutes(contracts), cutoff, add)
	if len(findings) != 2 || findings[0].Kind != domain.DriftUndeclaredConsumer || findings[0].PromotionIssue == "" || findings[0].ObservedCalls != 2 || findings[1].Kind != domain.DriftStaleDependency || findings[1].OperationKey != other {
		t.Fatalf("wrong declaration findings: %+v", findings)
	}
}
