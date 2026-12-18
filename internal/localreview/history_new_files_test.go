package localreview

import (
	"strings"
	"testing"
)

func TestHistoryNewRouteAcrossFiles(t *testing.T) {
	for _, tc := range []struct {
		name, source, client, registration, call string
		create                                   bool
	}{
		{"new-files", "routes.ts", "read.ts", "router.get('/items/details', details)\n", "fetch('/items/details')\n", true},
		{"go-python", "routes.go", "read.py", "package api\nfunc Register(mux *http.ServeMux){mux.HandleFunc(\"GET /items/details\", details)}\n", "import requests\nrequests.get(\"http://catalog/items/details\")\n", false},
		{"python-go", "routes.py", "read.go", "from fastapi import FastAPI\napp=FastAPI()\n@app.get('/items/details')\ndef details():\n return []\n", "package shop\nfunc get(){http.Get(\"http://catalog/items/details\")}\n", true},
		{"rust-ts", "routes.rs", "read.ts", "use axum::Router;\nfn router() -> Router {Router::new().route(\"/items/details\", get(details))}\n", "fetch('/items/details')\n", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			p := newRangeFixture(t)
			p.write("compose.yaml", preflightBookshopCompose)
			p.write("services/catalog/stable.ts", "router.get('/items', items)\n")
			p.write("services/storefront/stable.ts", "fetch('/items')\n")
			src := "services/catalog/" + tc.source
			call := "services/storefront/" + tc.client
			if !tc.create {
				if strings.HasSuffix(src, ".go") {
					p.write(src, "package api\n")
				} else {
					p.write(src, "\n")
				}
				p.write(call, "\n")
			}
			base := p.save()
			p.write(src, tc.registration)
			p.write(call, tc.call)
			head := p.save()
			report, err := Review(t.Context(), p.dir, Options{Head: head, Callers: true, Routes: true})
			if err != nil || report.RouteScan == nil || len(report.RouteScan.NewCalls) != 1 {
				t.Fatalf("full review %v %v", report, err)
			}
			b, err := report.Brief(BriefPage{Limit: 5}, false)
			if err != nil || len(b.Findings) != 1 || b.Findings[0].Rule != "NEW_ROUTE_CALL" || b.Gate != "pass" {
				t.Fatalf("unexpected advisory %v %v", b, err)
			}
			h, err := RecentHistory(t.Context(), p.dir, head)
			if err != nil || h.Routes.Checked != 1 || len(h.Entries) != 1 || h.Entries[0].Head != head || h.Entries[0].Base != base || h.Entries[0].NewCalls != 1 || h.Entries[0].Example.FindingID != b.Findings[0].ID {
				t.Fatalf("history %+v %v", h, err)
			}
		})
	}
}

func TestHistoryNewRouteControls(t *testing.T) {
	p := newRangeFixture(t)
	p.write("compose.yaml", preflightBookshopCompose)
	p.write("services/catalog/stable.ts", "router.get('/items', items)\n")
	p.write("services/storefront/stable.ts", "fetch('/items')\n")
	p.save()
	// A solitary registration has no edited caller.
	p.write("services/catalog/one.ts", "router.get('/one', getOne)\n")
	p.save()
	// Both files changed, but the new client still calls the existing route.
	const handler = "services/catalog/details.rs"
	p.write(handler, `use actix_web::get;
#[get("/items/details")]
async fn details() {}`)
	p.write("services/storefront/more.ts", "fetch('/items')\n")
	head := p.save()
	h, err := RecentHistory(t.Context(), p.dir, head)
	if err != nil || h.Routes.Candidates != 1 || h.Routes.Checked != 1 || len(h.Entries) != 0 {
		t.Fatalf("controls %+v %v", h, err)
	}
	p.write(handler, "// route retired\n")
	h, err = RecentHistory(t.Context(), p.dir, p.save())
	if err != nil || len(h.Entries) != 1 || h.Entries[0].Missing != 1 || h.Entries[0].Example.Operation != "GET /items/details" {
		t.Fatalf("retired %+v %v", h, err)
	}
}
