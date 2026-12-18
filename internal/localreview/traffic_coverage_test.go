package localreview

import (
	"encoding/json"
	"maps"
	"slices"
	"strings"
	"testing"

	"github.com/ashita-ai/tessera/internal/mcp"
)

func TestResponseCoverageByClass(t *testing.T) {
	source := CheckoutContext{Scope: "commit", Commit: "head", responseCodes: map[routeIdentity][]string{}}
	for _, op := range []string{"GET /orders", "GET /fallback", "GET /private"} {
		source.Results = append(source.Results, ContextHit{Producer: "orders", Operation: op, Registration: "routes.go:7"})
	}
	source.responseCodes[routeIdentity{"orders", "GET /orders", "routes.go:7"}] = []string{"200", "404", "4XX"}
	source.responseCodes[routeIdentity{"orders", "GET /fallback", "routes.go:7"}] = []string{"default"}
	before := []mcp.TrafficRow{
		{Route: "GET /orders", Status: 200, Count: 50},
		{Route: "GET /private", Status: 503, Count: 1800},
		{Status: 503, Count: 900},
	}
	after := []mcp.TrafficRow{
		{Route: "GET /orders", Status: 404, Count: 3},
		{Route: "GET /orders", Status: 401, Count: 10},
		{Route: "GET /orders", Status: 502, Count: 2},
		{Route: "GET /fallback", Status: 503, Count: 4},
		{Route: "GET /unknown/secret", Status: 503, Count: 20},
	}
	rows := slices.Concat(before, after)
	full := matchTraffic(source, rows)
	if full.ResponseCoverage["5xx"] != (ResponseClass{Records: 2726, Checked: 6, Default: 4, Unlisted: 2}) {
		t.Fatal(full.ResponseCoverage)
	}
	report := compareTraffic(full, rows, len(before))
	first := report.page(mcp.TrafficComparisonRequest{Limit: 1})
	if first.Previous.ResponseCoverage["5xx"] != (ResponseClass{Records: 2700}) || first.Current.ResponseCoverage["4xx"] != (ResponseClass{Records: 13, Checked: 13, Range: 10}) || first.Current.ResponseCoverage["5xx"] != (ResponseClass{Records: 26, Checked: 6, Default: 4, Unlisted: 2}) {
		t.Fatal(first)
	}
	if first.UncheckedArguments["traffic_id"] != report.ID || first.UncheckedArguments["response_check"] != "unchecked" || first.UnlistedArguments == nil {
		t.Fatal(first)
	}
	for filter, n := range map[string]int{"unverified": 1, "unchecked": 3, "unlisted": 1, "fallback": 2, "listed": 1} {
		for i := range n {
			part := report.page(mcp.TrafficComparisonRequest{Limit: 1, Offset: i, ResponseCheck: filter})
			if !maps.Equal(part.Current.ResponseCoverage, first.Current.ResponseCoverage) || part.UncheckedArguments != nil || part.UnlistedArguments != nil || part.Matched != n || len(part.Results) != 1 || i+1 < n && part.Next["response_check"] != filter {
				t.Fatal(filter, part)
			}
			raw, _ := json.Marshal(part)
			if strings.Contains(string(raw), "secret") {
				t.Fatal("unmatched route leaked")
			}
		}
	}
	query := report.page(mcp.TrafficComparisonRequest{Query: "/private", Limit: 2})
	if query.UncheckedArguments["query"] != "/private" || query.UnlistedArguments != nil {
		t.Fatal(query)
	}
}

func TestTrafficSpecificCallers(t *testing.T) {
	const op = "GET /invoices/{id}"
	hit := ContextHit{Producer: "billing", Operation: op, Registration: "billing/main.go:15", Source: "code:http", Consumer: "checkout", Call: "checkout/api.ts:10"}
	second := hit
	second.Consumer = "report"
	duplicate := hit
	duplicate.Call = "checkout/checkout.go:32"
	source := CheckoutContext{Scope: "commit", Results: []ContextHit{hit, second, duplicate,
		{Producer: "other", Operation: op, Registration: "other/main.go:12"},
		{Producer: "billing", Operation: "GET /invoices", Registration: "billing/main.go:8", Source: "registration", SDKRequests: &SDKRequests{}},
		{Producer: "billing", Operation: "GET /invoices", Source: "tessera.yaml", Consumer: "monitor", Declaration: "catalog.yaml"},
	}}
	rows := []mcp.TrafficRow{
		{Service: "billing", Route: "GET /invoices/{key}", Status: 200, Count: 17},
		{Service: "other", Route: op, Status: 503, Count: 2},
		{Service: "billing", Route: "GET /invoices", Status: 503, Count: 3},
		{Route: op, Status: 503, Count: 8},
		{Status: 503, Count: 9},
	}
	single := matchTraffic(source, rows)
	if single.WithoutStaticCaller != 5 || single.ServerErrorsWithoutCaller != 5 || single.Ambiguous != 8 || single.WithoutRoute != 9 || single.Results[3].StaticCallers != nil || single.Results[4].StaticCallers != nil {
		t.Fatal(single)
	}
	report := compareTraffic(single, rows, 2)
	present := report.page(mcp.TrafficComparisonRequest{Limit: 1, CallerCheck: "present"})
	if present.Matched != 1 || *present.Results[0].StaticCallers != 2 || present.Results[0].Match != "parameter_shape" || present.Preflight == nil || present.MissingCallerArguments != nil || present.UncheckedArguments["caller_check"] != "present" {
		t.Fatal(present)
	}
	gaps := report.page(mcp.TrafficComparisonRequest{Limit: 1, Query: "invoices", ResponseCheck: "unchecked", CallerCheck: "missing"})
	if gaps.Matched != 2 || gaps.Next["query"] != "invoices" || gaps.Next["response_check"] != "unchecked" || gaps.Next["caller_check"] != "missing" || gaps.Previous.WithoutStaticCaller != 2 || gaps.Current.WithoutStaticCaller != 3 {
		t.Fatal(gaps)
	}
	sample := report.page(mcp.TrafficComparisonRequest{Query: "invoices", ResponseCheck: "unchecked", Limit: 1})
	if sample.MissingCallerArguments["query"] != "invoices" || sample.MissingCallerArguments["response_check"] != "unchecked" || sample.MissingCallerArguments["caller_check"] != "missing" {
		t.Fatal(sample)
	}
}
