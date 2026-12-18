package coordinator

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/ashita-ai/tessera/internal/domain"
)

func TestInspectAgreements(t *testing.T) {
	const order = "GET /orders/{id}"
	keys := map[string][]string{"api": {order, "GET /status", "GET /items/{id}", "GET /items/{sku}"}, "second": {"GET /status"}}
	dep := func(consumer, iface, op string, src domain.DependencySource) domain.ServiceDependency {
		return domain.ServiceDependency{ID: consumer + string(src), ConsumerServiceID: consumer, InterfaceID: iface, OperationKey: op, Source: src, Status: domain.DepActive}
	}
	site := dep("shop", "", order, domain.SourceStatic)
	site.CallSite = "client.go:5"
	obs := dep("shop", "", "GET /orders/customer-secret", domain.SourceOTLP)
	obs.CallCount, obs.LinkedServerSpans = 4, 1
	rule := dep("shop", "api", "*", domain.SourceDeclared)
	rule.ReleaseCondition = &domain.ReleaseCondition{ID: "all"}
	stale := dep("former", "api", order, domain.SourceDeclared)
	stale.Status = domain.DepStale
	rejected := dep("no", "api", order, domain.SourceDeclared)
	rejected.Status = domain.DepRejected
	c := InspectAgreements(keys, []domain.ServiceDependency{
		site, obs, rule, stale, rejected,
		dep("admin", "", "GET /status", domain.SourceStatic),
		dep("admin", "", "GET /items/customer-secret", domain.SourceStatic),
		dep("admin", "second", order, domain.SourceStatic),
		dep("admin", "api", "GET /orders/customer-secret", domain.SourceDeclared),
		dep("admin", "second", "GET /status", domain.SourceStatic),
		dep("other", "api", order, domain.SourceDeclared),
	})
	if c.ActiveOperations != 5 || c.WithCallers != 2 || c.Specific != 3 || c.Observed != 1 || c.Declared != 1 || c.Conditioned != 0 || c.Unconfirmed != 1 || c.Unresolved != 5 || len(c.Links) != 3 {
		t.Fatalf("%+v", c)
	}
	first := c.Links[0]
	if first.ConsumerID != "shop" || first.Operation != order || first.InterfaceID != "api" || first.Callers != 2 || first.ConditionID != "" || first.DeclarationID != "" || first.CallSite != site.CallSite || !first.TraceLinked || first.New || len(first.Sources) != 2 || c.Links[1].ConsumerID != "admin" || c.Links[2].ConsumerID != "other" {
		t.Fatalf("%+v", c.Links)
	}
	if result, err := json.Marshal(c.Links); err != nil || strings.Contains(string(result), "customer-secret") {
		t.Fatalf("%v %s", err, result)
	}
}
