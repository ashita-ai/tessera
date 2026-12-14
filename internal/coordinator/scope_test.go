package coordinator

import (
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
