package coordinator

import (
	"strings"
	"testing"

	"github.com/ashita-ai/tessera/internal/domain"
)

func TestUnknownDeclarationsDoNotNarrowCoverage(t *testing.T) {
	routes := map[string]domain.Operation{"GET /cart": {Key: "GET /cart"}}
	owners := map[string]string{"GET /cart": "api"}
	decl := func(op, iface string) domain.ServiceDependency {
		return domain.ServiceDependency{ConsumerServiceID: "shop", OperationKey: op, InterfaceID: iface, Source: domain.SourceDeclared, Status: domain.DepActive}
	}
	broad := domain.ServiceDependency{ConsumerServiceID: "shop", OperationKey: "*", Source: domain.SourceStatic, Status: domain.DepActive}
	for _, stale := range []domain.ServiceDependency{decl("GET /crat", ""), decl("GET /cart", "wrong")} {
		result := reconcileDependencies([]domain.ServiceDependency{broad, stale, decl("GET /cart", "")}, routes, owners)
		if len(result) != 3 || result[0].Source != domain.SourceStatic {
			t.Fatalf("dropped evidence: %+v", result)
		}
		if analyzeCoverage([]domain.ServiceDependency{stale}, nil, nil, routes, owners).hasDependencies {
			t.Fatal("stale declaration treated as verified coverage")
		}
	}
	if valid := reconcileDependencies([]domain.ServiceDependency{broad, decl("GET /cart", "")}, routes, owners); len(valid) != 1 || valid[0].Source != domain.SourceDeclared {
		t.Fatal(valid)
	}
}

func TestDictionaryFieldProjection(t *testing.T) {
	change := &domain.DiffChange{Direction: "response", Operation: "GET /quotes", FieldPath: "quotes.*[].price"}
	for projection, want := range map[string]bool{
		"quotes": true, "quotes.*": true, "quotes.us.price": true, "quotes.us[].price": true,
		"quotes.us[].price.amount": true, "quotes.*.currency": false, "quotes.us.currency": false,
		"quotesExtra": false, "profile.us.price": false, "*.us.price": true, "id": false,
	} {
		if touchesFields(change, []string{projection}) != want {
			t.Errorf("wrong scope for %s", projection)
		}
	}
}

func TestClosedObjectImpactAppliesToExistingProjections(t *testing.T) {
	change := &domain.DiffChange{Code: "RESPONSE_CLOSED_FIELD_ADDED", Direction: "response", FieldPath: "orders[].currency"}
	if !touchesFields(change, []string{"orders.id"}) || touchesFields(change, []string{"customer.name"}) {
		t.Fatal("expected review only for consumers decoding orders")
	}
	change.FieldPath = "currency"
	if !touchesFields(change, []string{"id"}) {
		t.Fatal("strict root decoders must review new keys")
	}
}

func TestValidationChangesGiveScopedMigrationSteps(t *testing.T) {
	for _, tc := range []struct{ code, dir, field, advice string }{
		{"RESPONSE_PATTERN_REMOVED", "response", "data[].id", "validators"},
		{"REQUEST_PATTERN_ADDED", "request", "data[].id", "retries"},
		{"RESPONSE_UNIQUE_ITEMS_REMOVED", "response", "data", "double counting"},
		{"REQUEST_UNIQUE_ITEMS_ADDED", "request", "data", "repeated entries"},
	} {
		change := domain.DiffChange{Code: tc.code, Direction: tc.dir, FieldPath: tc.field}
		if !touchesFields(&change, []string{"data.id"}) || touchesFields(&change, []string{"total"}) != (tc.dir == "request") {
			t.Errorf("wrong projection for %s", tc.code)
		}
		if action := consumerAction(&change); !strings.Contains(action, tc.field) || !strings.Contains(action, tc.advice) {
			t.Errorf("%s produced %q", tc.code, action)
		}
	}
}
