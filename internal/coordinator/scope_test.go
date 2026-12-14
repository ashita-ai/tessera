package coordinator

import (
	"strings"
	"testing"

	"github.com/ashita-ai/tessera/internal/domain"
)

func TestUnknownDeclarationsDoNotNarrowCoverage(t *testing.T) {
	active := newActiveOperations()
	active.add("api", []domain.Operation{{Key: "GET /cart"}})
	decl := func(op, iface string) domain.ServiceDependency {
		return domain.ServiceDependency{ConsumerServiceID: "shop", OperationKey: op, InterfaceID: iface, Source: domain.SourceDeclared, Status: domain.DepActive}
	}
	broad := domain.ServiceDependency{ConsumerServiceID: "shop", OperationKey: "*", Source: domain.SourceStatic, Status: domain.DepActive}
	for _, stale := range []domain.ServiceDependency{decl("GET /crat", ""), decl("GET /cart", "wrong")} {
		result := reconcileDependencies([]domain.ServiceDependency{broad, stale, decl("GET /cart", "")}, active)
		if len(result) != 3 || result[0].Source != domain.SourceStatic {
			t.Fatalf("dropped evidence: %+v", result)
		}
		if analyzeCoverage([]domain.ServiceDependency{stale}, nil, nil, active).hasDependencies {
			t.Fatal("stale declaration treated as verified coverage")
		}
	}
	if valid := reconcileDependencies([]domain.ServiceDependency{broad, decl("GET /cart", "")}, active); len(valid) != 1 || valid[0].Source != domain.SourceDeclared {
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

func TestActiveOperationScope(t *testing.T) {
	const route = "GET /orders/{id}"
	active := newActiveOperations()
	active.add("public", []domain.Operation{{Key: route}})
	active.add("private", []domain.Operation{{Key: route}, {Key: "GET /orders/current"}})
	active.add("jobs", []domain.Operation{{Key: "POST /export"}})
	for _, source := range []domain.DependencySource{domain.SourceDeclared, domain.SourceStatic, domain.SourceOTLP} {
		for _, tc := range []struct {
			iface, key string
			want       bool
		}{
			{"public", route, true}, {"private", route, true}, {"", route, true},
			{"jobs", route, false}, {"public", "GET /orders/current", false},
			{"", "GET /retired", false}, {"missing", "*", false},
			{"public", "*", true}, {"", "*", true},
		} {
			dep := domain.ServiceDependency{Source: source, Status: domain.DepActive, InterfaceID: tc.iface, OperationKey: tc.key}
			if got := analyzeCoverage([]domain.ServiceDependency{dep}, nil, nil, active).hasDependencies; got != tc.want {
				t.Errorf("%s %q %q: verified coverage = %v", source, tc.iface, tc.key, got)
			}
		}
	}

	// A scoped trace can only use its own interface's templates, even if
	// another interface happens to own a more specific literal path.
	deps := reconcileDependencies([]domain.ServiceDependency{
		{Source: domain.SourceOTLP, InterfaceID: "public", OperationKey: "GET /orders/current"},
		{Source: domain.SourceOTLP, OperationKey: "GET /orders/current"},
		{Source: domain.SourceOTLP, OperationKey: "GET /orders/123"},
	}, active)
	if deps[0].OperationKey != route || deps[1].InterfaceID != "private" || deps[2].InterfaceID != "" || deps[2].OperationKey != route {
		t.Fatalf("wrong interface attribution: %+v", deps)
	}
	stale := domain.ServiceDependency{Source: domain.SourceOTLP, Status: domain.DepStale, OperationKey: route, CallCount: 1}
	if evidence := analyzeCoverage([]domain.ServiceDependency{stale}, nil, nil, active); evidence.hasDependencies || !evidence.hasTraffic {
		t.Fatalf("stale calls count as traffic but cannot prove current coverage: %+v", evidence)
	}
}

func TestProjectionMustResolveEachField(t *testing.T) {
	active := newActiveOperations()
	active.add("api", []domain.Operation{
		{Key: "list", ResponseFields: []string{"[].id", "[].orders[].name", "[].labels.*", "[].labels.*.currency"}},
		{Key: "legacy"},
	})
	scope := operationScope{"api", "list"}
	for _, field := range []string{"id", "[].id", "orders", "orders.name", "orders[].name", "labels", "labels.us", "labels.*.currency", "labels.us.currency", "*.name"} {
		if !active.recognizes(scope, []string{field}) {
			t.Errorf("missed field or parent %q", field)
		}
	}
	for _, field := range []string{"", "i", "orders.nmae", "orders..name", "id.amount", "labels.us.curreny", "labels.*.curreny", "labels.currency.extra"} {
		if active.recognizes(scope, []string{"id", field}) {
			t.Errorf("invalid field %q narrowed a valid projection", field)
		}
	}
	if active.recognizes(operationScope{"api", "legacy"}, []string{"id"}) {
		t.Fatal("missing field metadata cannot verify a projection")
	}
}

func TestInvalidProjectionKeepsBroaderEvidence(t *testing.T) {
	active := newActiveOperations()
	active.add("api", []domain.Operation{
		{Key: "GET /orders", ResponseFields: []string{"id", "currency"}},
		{Key: "GET /items", ResponseFields: []string{"id"}},
	})
	deps := reconcileDependencies([]domain.ServiceDependency{
		{ConsumerServiceID: "shop", Source: domain.SourceStatic, OperationKey: "*"},
		{ConsumerServiceID: "shop", Source: domain.SourceOTLP, OperationKey: "GET /orders"},
		{ConsumerServiceID: "shop", Source: domain.SourceDeclared, Status: domain.DepActive, OperationKey: "GET /orders", UsedFields: []string{"id", "curreny"}},
		{ConsumerServiceID: "shop", Source: domain.SourceDeclared, Status: domain.DepActive, OperationKey: "GET /items", UsedFields: []string{"id"}},
	}, active)
	if len(deps) != 4 || deps[0].Source != domain.SourceStatic || len(deps[1].UsedFields) > 0 {
		t.Fatalf("a typo erased broader evidence: %+v", deps)
	}
}

func TestSharedKeyDoesNotNarrowAmbiguousEvidence(t *testing.T) {
	const op = "GET /orders/{id}"
	active := newActiveOperations()
	for _, name := range []string{"public", "internal"} {
		active.add(name, []domain.Operation{{Key: op, ResponseFields: []string{"id", "currency"}}})
	}
	project := domain.ServiceDependency{
		ConsumerServiceID: "billing", Source: domain.SourceDeclared, Status: domain.DepActive,
		OperationKey: op, InterfaceID: "internal", UsedFields: []string{"id"},
	}
	trace := domain.ServiceDependency{ConsumerServiceID: "billing", Source: domain.SourceOTLP, OperationKey: "GET /orders/7"}
	broad := domain.ServiceDependency{ConsumerServiceID: "billing", Source: domain.SourceStatic, OperationKey: "*"}
	got := reconcileDependencies([]domain.ServiceDependency{project, trace, broad}, active)
	if len(got) != 3 || got[1].InterfaceID != "" || len(got[1].UsedFields) != 0 || got[2].OperationKey != "*" {
		t.Fatalf("internal projection erased ambiguous public evidence: %+v", got)
	}
	// An explicit declaration for both interfaces, where the projection
	// exists in both responses, can narrow the unscoped trace.
	project.InterfaceID = ""
	got = reconcileDependencies([]domain.ServiceDependency{project, trace, broad}, active)
	if len(got) != 2 || len(got[1].UsedFields) != 1 || got[1].UsedFields[0] != "id" {
		t.Fatalf("discarded a verified declaration: %+v", got)
	}
	active.add("third", []domain.Operation{{Key: op, ResponseFields: []string{"ref", "currency"}}})
	got = reconcileDependencies([]domain.ServiceDependency{project, trace, broad}, active)
	if len(got) != 3 || len(got[1].UsedFields) > 0 {
		t.Fatalf("transferred a projection missing from one response: %+v", got)
	}
}
