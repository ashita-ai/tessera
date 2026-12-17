package localreview

import (
	"strings"
	"testing"

	"github.com/ashita-ai/tessera/internal/mcp"
)

func TestNewRouteCall(t *testing.T) {
	p := newRangeFixture(t)
	const src = "services/catalog/routes.ts"
	const client = "services/storefront/client.ts"
	const routes = "router.get('/search', search)\nrouter.get('/items', list)\n"
	const added = "router.get('/search/page', page)\n"
	const calls = "fetch('/search')\nfetch('/items')\n"
	const updated = "fetch('/search/page')\nfetch('/items')\n"
	p.write("compose.yaml", preflightBookshopCompose)
	p.write(src, routes)
	p.write(client, calls)
	base := p.save()
	project, err := NewProject(t.Context(), p.dir, "HEAD", "", false, false)
	if err != nil {
		t.Fatal(err)
	}
	p.write(src, routes+added)
	if out := runPreflight(t, project, mcp.PreflightRequest{Freeze: true}); out.Review.Coverage.NewCalls != 0 || out.Gate != "pass" {
		t.Fatalf("server-only %+v", out.Review)
	}
	p.write(client, updated)
	var id string
	for _, freeze := range []bool{false, true} {
		out := runPreflight(t, project, mcp.PreflightRequest{File: client, Line: 1, ExpectedBase: base, Freeze: freeze})
		m := out.MatchedReview
		if out.Gate != "pass" || m == nil || m.MatchedTotal != 1 || m.Coverage.NewCalls != 1 || m.Coverage.Breaking != 0 {
			t.Fatalf("caller %+v %+v", out, m)
		}
		f := m.Findings[0]
		id = f.ID
		if f.Rule != "NEW_ROUTE_CALL" || f.Watch == nil || f.Operation != "GET /search/page" || f.Path != client+":1" || len(f.Evidence) != 1 {
			t.Fatalf("finding %+v", f)
		}
		c := f.Evidence[0].CandidateCall
		if c == nil || c.Registration != src+":3" || c.Call != client+":1" || c.Producer != "catalog" || c.Consumer != "storefront" {
			t.Fatalf("candidate %+v", c)
		}
		other := runPreflight(t, project, mcp.PreflightRequest{File: client, Line: 2, Freeze: freeze})
		if other.MatchedReview.MatchedTotal != 0 {
			t.Fatalf("control %+v", other.MatchedReview)
		}
	}
	for _, mode := range []string{"any", "breaking"} {
		raw, err := project.Watch(t.Context(), mcp.WatchRequest{Mode: mode, Service: "catalog", Operation: "GET /search/page", ControlOperation: "GET /items", ExpectedBase: base})
		if err != nil {
			t.Fatal(err)
		}
		w := raw.(AgentWatchReport)
		if w.Control.Status != "unchanged" || w.Target.EvidenceFrom != "candidate" || mode == "breaking" && w.Target.Signal != "none" || mode == "any" && (w.Target.Signal != "new_registration" || !strings.Contains(strings.Join(w.Target.Reasons, " "), "NEW_ROUTE_CALL") || !strings.Contains(w.NextAction, "previous server")) {
			t.Fatalf("%s %+v", mode, w)
		}
	}
	head := p.save()
	clean, err := NewProject(t.Context(), p.dir, "HEAD", "", false, false)
	if err != nil {
		t.Fatal(err)
	}
	history := runPreflight(t, clean, mcp.PreflightRequest{}).RecentHistory
	if history == nil || len(history.Entries) != 1 || history.Entries[0].NewCalls != 1 || history.Entries[0].Example.FindingID != id {
		t.Fatalf("history %+v", history)
	}
	replay := runPreflight(t, clean, mcp.PreflightRequest{Commit: head, Freeze: true, ExpectedBase: base})
	if replay.Gate != "pass" || replay.Review.Coverage.NewCalls != 1 || replay.Review.Findings[0].ID != id || !strings.Contains(replay.Review.Markdown(), src+":3") {
		t.Fatalf("replay %+v", replay.Review)
	}
}

func TestNewRouteNeedsEditedCallerLine(t *testing.T) {
	p := newRangeFixture(t)
	const src = "services/catalog/routes.ts"
	const client = "services/storefront/client.ts"
	const routes = "router.get('/items/:id', detail)\n"
	const calls = "fetch('/items/1')\nfetch('/new')\n"
	p.write("compose.yaml", preflightBookshopCompose)
	p.write(src, routes)
	p.write(client, calls)
	p.save()
	p.write(src, "router.get('/items/:isbn', detail)\nrouter.get('/new', list)\n")
	p.write(client, "// shifted\nfetch('/items/2')\nfetch('/new')\n")
	r, err := Review(t.Context(), p.dir, Options{Routes: true})
	if err != nil || r.RouteScan.Error != "" || r.RouteScan.skippedNewCalls || len(r.RouteScan.NewCalls) != 0 {
		t.Fatalf("%+v %v", r, err)
	}
}
