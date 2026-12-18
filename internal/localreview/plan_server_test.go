package localreview

import (
	"encoding/json"
	"net/http"
	"strings"
	"testing"

	"github.com/ashita-ai/tessera/internal/domain"
	"github.com/ashita-ai/tessera/internal/mcp"
)

func TestPlanSeparatesRegisteredConditionsFromConsumers(t *testing.T) {
	p := newRangeFixture(t)
	p.write("services/orders/openapi.yaml", serverBridgeOrdersSpec)
	p.save()
	const op = "GET /orders/{id}"
	row := func(consumer, iface, key string, trigger domain.ReleaseTrigger) domain.ServiceDependency {
		return domain.ServiceDependency{ConsumerServiceName: consumer, InterfaceID: iface, OperationKey: key, Status: domain.DepActive, Source: domain.SourceDeclared,
			ReleaseCondition: &domain.ReleaseCondition{Trigger: trigger, ID: consumer + "-rule", VerificationKey: "private-marker"}}
	}
	response := serverDependencies{Producer: "producer", Active: serverInterfaces{{"public", "base", []string{op, "GET /sibling"}}, {"internal", "other", []string{"GET /private"}}},
		Dependencies: []domain.ServiceDependency{
			row("billing", "public", op, domain.SignedOperation),
			row("warehouse", "public", "GET /sibling", domain.ReviewInterface),
			row("shipping", "public", "GET /sibling", domain.SignedOperation),
			row("staff", "internal", "GET /private", domain.ReviewInterface),
		},
	}
	rt := roundTripFunc(func(req *http.Request) (*http.Response, error) {
		if req.Method != "GET" || strings.Contains(req.URL.String(), "%2F") || strings.Contains(req.URL.String(), "remove") {
			t.Fatal("transmitted local intent")
		}
		switch req.URL.Path {
		case "/api/v1/services":
			return jsonResponse(200, map[string]any{"services": []domain.Service{{ID: "producer", Name: "orders"}}}), nil
		case "/api/v1/dependencies":
			if req.URL.Query().Get("view") != "plan" || req.URL.Query().Get("producer_service_id") != "producer" || len(req.URL.Query()) != 2 {
				t.Fatal(req.URL)
			}
			return jsonResponse(200, response), nil
		}
		return rawResponse(404, "", nil), nil
	})
	proj, err := NewProject(t.Context(), p.dir, "HEAD", "", true, false)
	if err != nil {
		t.Fatal(err)
	}
	proj.WithServer(&ServerConfig{URL: "https://tessera.internal", HTTPClient: &http.Client{Transport: rt}})
	req := mcp.PlanRequest{Service: "orders", Operation: op, Change: "remove_operation", Limit: 1}
	plan := func() ChangePlan {
		t.Helper()
		v, err := proj.Investigate(t.Context(), req)
		if err != nil {
			t.Fatal(err)
		}
		raw, err := json.Marshal(v)
		if err != nil || strings.Contains(string(raw), "private-marker") || strings.Contains(string(raw), "GET /private") || strings.Contains(string(raw), "shipping") {
			t.Fatal(err, string(raw))
		}
		return v.(ChangePlan)
	}
	first := plan()
	a := first.Target
	if a == nil || a.PlanReview == nil || a.Preview == nil || *a.Preview != (PreviewArguments{"producer", "public", "base", op}) || a.Inspect != nil ||
		first.NextOffset != 1 || a.ConditionCount == nil || *a.ConditionCount != 2 || len(a.Conditions) != 1 || a.Conditions[0].Trigger != domain.SignedOperation ||
		len(a.ServerConsumers) != 1 || a.ServerConsumers[0].Trigger != domain.SignedOperation {
		t.Fatalf("%+v", a)
	}
	req.ExpectedPlan, req.Offset = first.ID, first.NextOffset
	second := plan()
	if len(second.Target.ServerConsumers) != 0 || len(second.Target.Conditions) != 1 || second.Target.Conditions[0].Consumer != "warehouse" || second.NextOffset != 0 {
		t.Fatal(second)
	}
	response.Dependencies[1].ReleaseCondition.ID = "changed"
	if _, err := proj.Investigate(t.Context(), req); err == nil || !strings.Contains(err.Error(), "expected_plan mismatch") {
		t.Fatal(err)
	}
	req.ExpectedPlan, req.Offset = "", 0
	response.Active[1].Keys = []string{op}
	if target := plan().Target; target.Inspect == nil || target.ConditionCount != nil || target.Preview != nil || len(target.Conditions) != 0 {
		t.Fatal("silently chose one of two providers")
	}
	response.Active = nil
	response.Producer = ""
	if target := plan().Target; target.Inspect == nil || target.ConditionCount != nil || target.Preview != nil || len(target.Conditions) != 0 {
		t.Fatal("legacy server invented a pin")
	}
	response.Producer = "different"
	if target := plan().Target; target.PlanReview != nil || len(target.ServerConsumers) > 0 || target.ServerStatus.Status != "failed" {
		t.Fatal("mismatched producer")
	}
}
