package localreview

import (
	"encoding/json"
	"slices"
	"strings"
	"testing"

	"github.com/ashita-ai/tessera/internal/discovery"
	"github.com/ashita-ai/tessera/internal/domain"
	"github.com/ashita-ai/tessera/internal/mcp"
)

func TestDynamicPathDoesNotAssertCaller(t *testing.T) {
	p := newRangeFixture(t)
	p.write("compose.yaml", preflightBookshopCompose)
	const client = "services/storefront/api.js"
	const page = "services/storefront/page.js"
	const server = "services/catalog/main.go"
	const handlers = `package main
import "net/http"
func register(){
 http.HandleFunc("PUT /orders/{id}/assign/user", assignUser)
 http.HandleFunc("PUT /orders/{id}/assign/team", assignTeam)
 http.HandleFunc("GET /orders/{id}/assign/team", getTeam)
 http.HandleFunc("PUT /orders/{id}/assign/user/remove",remove)
}
`
	const src = "import axios from 'axios'\nconst assign = (id, kind) => axios.put(`/orders/${id}/assign/${kind}?secret=do-not-print`)\nexport default { assign }"
	p.write(server, handlers)
	p.write(client, src)
	p.write(page, "import api from './api'\nasync function set(id, kind) {\n await api.assign(id, kind)\n}")
	base := p.save()
	project, err := NewProject(t.Context(), p.dir, "HEAD", "", false, false)
	if err != nil {
		t.Fatal(err)
	}
	request := mcp.PreflightRequest{Locations: []mcp.SourceLocation{{File: page, Line: 3}, {File: client, Line: 2}, {File: server, Line: 4}, {File: server, Line: 6}}, ExpectedBase: base, Freeze: true}
	check := func(r PreflightReport) {
		t.Helper()
		if r.Gate != "pass" || len(r.Locations) != 4 {
			t.Fatalf("scope %+v", r)
		}
		for i, l := range r.Locations {
			d := l.Impact.DynamicPath
			if i >= 2 {
				if d != nil || l.Impact.Total != 1 || len(l.Impact.Results[0].Calls) > 0 {
					t.Fatalf("invented caller %d %+v", i, l.Impact)
				}
				continue
			}
			if l.Status != "unresolved" || l.Impact.Total != 0 || d == nil || d.Call != client+":2" || d.Consumer != "storefront" || d.Service != "catalog" || d.Segment != 4 || !slices.Equal(d.Candidates, []PathCandidate{
				{"PUT /orders/{id}/assign/team", server + ":5"}, {"PUT /orders/{id}/assign/user", server + ":4"},
			}) || !strings.Contains(l.Impact.NextAction, "segment 4") {
				t.Fatalf("gap %d %+v route candidates %+v", i, l.Impact, d)
			}
		}
		b, _ := json.Marshal(r)
		if strings.Contains(string(b), "do-not-print") {
			t.Fatal("request value leaked")
		}
	}
	check(runPreflight(t, project, request))
	single := runPreflight(t, project, mcp.PreflightRequest{File: page, Line: 3})
	if single.Impact.DynamicPath == nil || len(single.WatchTargets) != 0 || single.Impact.QueryTracked == nil || !*single.Impact.QueryTracked || !strings.Contains(single.NextAction, "segment 4") {
		t.Fatalf("single %+v", single)
	}
	// A literal route is authoritative. Never leave stale alternatives behind.
	p.write(client, strings.Replace(src, "${kind}", "team", 1))
	actual := runPreflight(t, project, mcp.PreflightRequest{File: page, Line: 3})
	if actual.Impact.DynamicPath != nil || actual.Impact.Total != 1 || actual.Impact.Results[0].Operation != "PUT /orders/{id}/assign/team" {
		t.Fatalf("literal %+v", actual.Impact)
	}
	p.write(server, strings.Replace(handlers, " http.HandleFunc(\"PUT /orders/{id}/assign/team\", assignTeam)\n", "", 1))
	p.write(client, src)
	removed := runPreflight(t, project, mcp.PreflightRequest{File: page, Line: 3, Freeze: true})
	if removed.Gate != "fail" || removed.Impact.DynamicPath != nil || removed.MatchedReview.MatchedTotal != 0 || removed.MatchedReview.OtherFindings == 0 || len(removed.WatchTargets) > 0 {
		t.Fatalf("attributed missing route %+v", removed)
	}
}

func TestDynamicPathNeedsOneUnambiguousChoiceOfSegmentAndOwner(t *testing.T) {
	const key = "GET /books/{}/sort/{}"
	const first = "GET /books/{id}/sort/by-title"
	const second = "GET /books/{id}/sort/by-year"
	const call = "web/request.js:4"
	for name, edit := range map[string]func(*discovery.AutoDetectResult){
		"one choice": func(r *discovery.AutoDetectResult) { delete(r.RouteLocations["catalog"], second) },
		"ambiguous owner": func(r *discovery.AutoDetectResult) {
			r.RouteLocations["other"] = map[string]string{first: "other.go:1"}
		},
		"two varying slots": func(r *discovery.AutoDetectResult) {
			r.RouteLocations["catalog"]["GET /books/latest/sort/{field}"] = "route.go:3"
		},
		"registered wildcard": func(r *discovery.AutoDetectResult) {
			r.RouteLocations["catalog"]["GET /books/{id}/sort/{field}"] = "route.go:3"
		},
		"duplicate shape": func(r *discovery.AutoDetectResult) {
			r.RouteLocations["catalog"]["GET /books/{isbn}/sort/by-title"] = "route.go:3"
		},
		"explicit host":     func(r *discovery.AutoDetectResult) { r.OutboundCalls[0].TargetHost = "other.example" },
		"explicit variable": func(r *discovery.AutoDetectResult) { r.OutboundCalls[0].TargetEnv = "OTHER_SERVICE" },
		"self":              func(r *discovery.AutoDetectResult) { r.OutboundCalls[0].Consumer = "catalog" },
		"multiple requests": func(r *discovery.AutoDetectResult) {
			r.OutboundCalls = append(r.OutboundCalls, discovery.DiscoveredOutboundCall{Protocol: "http", CallSite: call, OperationKey: "GET /unrelated"})
		},
		"resolved":            func(r *discovery.AutoDetectResult) { r.CallSites = []domain.InferredDepInfo{{Evidence: call}} },
		"unsafe registration": func(r *discovery.AutoDetectResult) { r.RouteLocations["catalog"][second] = "route.go\n:1" },
		"too many": func(r *discovery.AutoDetectResult) {
			for _, name := range []string{"a", "b", "c", "d"} {
				r.RouteLocations["catalog"]["GET /books/{id}/sort/"+name] = "extra.go:4"
			}
		},
	} {
		t.Run(name, func(t *testing.T) {
			r := &discovery.AutoDetectResult{OutboundCalls: []discovery.DiscoveredOutboundCall{{Consumer: "web", Protocol: "http", CallSite: call, OperationKey: key}}, RouteLocations: map[string]map[string]string{"catalog": {first: "route.go:1", second: "route.go:2"}}}
			if d := dynamicPaths(r)[call]; d == nil || len(d.Candidates) != 2 {
				t.Fatal("missing control")
			}
			edit(r)
			if got := dynamicPaths(r)[call]; got != nil {
				t.Fatalf("unexpected %+v", got)
			}
		})
	}
}
