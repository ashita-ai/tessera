package api

import (
	"encoding/json"
	"slices"
	"strings"
	"testing"

	"github.com/ashita-ai/tessera/internal/domain"
)

func TestDependencyImpactViews(t *testing.T) {
	testReleases(t, func(f *releaseFixture) {
		t, ctx := f.t, f.t.Context()
		dep := f.condition(f.declareOrder(), "interface_change")
		for _, key := range []string{"Query.id", "GET /private/identifier"} {
			f.must(f.store.UpsertDependency(ctx, &domain.ServiceDependency{
				ConsumerServiceID: f.services["other"], ProducerServiceID: dep.ProducerServiceID, Source: domain.SourceOTLP,
				CallCount: 7, OperationKey: key, CallSite: "private-marker",
			}))
		}
		id := dep.ProducerServiceID
		path := "dependencies?producer_service_id=" + id
		raw := f.send("producer", "GET", path, "", 200)
		if !strings.Contains(raw, "private-marker") || !strings.Contains(raw, "updated_at") || strings.Contains(raw, "active_interfaces") {
			t.Fatal("legacy dependency view changed")
		}
		for _, mode := range []string{"impact", "plan"} {
			f.send("producer", "GET", "dependencies?view="+mode, "", 400)
			f.send("producer", "GET", path+"&view="+mode+"&consumer_service_id=other", "", 400)
			raw := f.send("producer", "GET", path+"&view="+mode, "", 200)
			var v impactView
			f.must(json.Unmarshal([]byte(raw), &v))
			if v.Producer != id || len(v.Rows) != 3 || len(raw) > 1500 {
				t.Fatal(raw)
			}
			for _, forbidden := range []string{"private", "updated_at", "verification_key", "raw_spec", "latency_"} {
				if strings.Contains(raw, forbidden) {
					t.Fatal(raw)
				}
			}
			seen := map[string]bool{}
			for _, d := range v.Rows {
				seen[d.Operation] = true
				switch d.Operation {
				case "Query.order":
					if d.Condition == nil || d.Condition.ID != dep.ReleaseCondition.ID || d.Condition.Trigger != domain.ReviewInterface || d.Interface != dep.InterfaceID {
						t.Fatal(raw)
					}
				case "Query.id", "*":
					if d.Source != domain.SourceOTLP || d.Calls != 7 || d.Operation == "*" && d.ContractOp != "" || d.Operation == "Query.id" && d.ContractOp != "Query.id" {
						t.Fatal(raw)
					}
				default:
					t.Fatal(raw)
				}
			}
			if len(seen) != 3 || (mode == "plan") != (v.Active != nil) {
				t.Fatal(raw)
			}
			if v.Active != nil {
				c, err := f.store.GetActiveContract(ctx, dep.InterfaceID)
				f.must(err)
				a := *v.Active
				if len(a) != 1 || a[0].Contract != c.ID || a[0].Interface != dep.InterfaceID || !slices.Contains(a[0].Keys, "Query.order") {
					t.Fatal(raw)
				}
			}
		}
	})
}
