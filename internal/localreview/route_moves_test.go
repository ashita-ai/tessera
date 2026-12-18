package localreview

import (
	"strings"
	"testing"

	"github.com/ashita-ai/tessera/internal/mcp"
)

const moveFile = "services/catalog/routes.go"
const moveBase = `package catalog
import "net/http"
func routes(){
 http.HandleFunc("GET /orders", list)
 http.HandleFunc("GET /other", other)
}
func list(w http.ResponseWriter,r *http.Request){
 w.WriteHeader(200)
}
func other(w http.ResponseWriter,r *http.Request){}
`

func TestHandlerMoveKeepsOriginalVerdictAndWatch(t *testing.T) {
	p := newRangeFixture(t)
	p.write("compose.yaml", preflightBookshopCompose)
	const oldClient = "services/storefront/old.ts"
	const newClient = "services/storefront/new.ts"
	p.write(moveFile, moveBase)
	p.write(oldClient, `fetch("/orders")`)
	p.write(newClient, "export const version = 1")
	p.write("services/storefront/control.ts", `fetch("/other")`)
	base := p.save()
	pr, err := NewProject(t.Context(), p.dir, "HEAD", "", false, false)
	if err != nil {
		t.Fatal(err)
	}
	next := strings.Replace(moveBase, "GET /orders", "POST /search", 1)
	p.write(moveFile, "\n"+next)
	p.write(newClient, `fetch("/search",{method:"POST"})`)
	req := mcp.PreflightRequest{ExpectedBase: base, Locations: []mcp.SourceLocation{
		{File: moveFile, Line: 5}, {File: moveFile, Line: 9}, {File: newClient, Line: 1}, {File: moveFile, Line: 6},
	}}
	check := func(r PreflightReport, gate string) string {
		t.Helper()
		mr := r.MatchedReview
		if r.Gate != gate || mr.MatchedTotal != 1 || mr.Coverage.Missing != 1 || mr.Coverage.Breaking != 0 {
			t.Fatalf("verdict %+v", mr)
		}
		for i, loc := range r.Locations {
			if (i < 2) != (loc.MatchedTotal == 1) || loc.Impact.Total != 1 {
				t.Fatalf("location %d %+v", i, loc)
			}
		}
		f := mr.Findings[0]
		if f.Rule != "REGISTRATION_MISSING" || f.Operation != "GET /orders" || f.Path != moveFile+":4" || f.Watch == nil || f.Watch.Operation != "GET /orders" || !strings.Contains(f.Action, "POST /search") || len(f.Evidence) != 1 || f.Evidence[0].Call != oldClient+":1" {
			t.Fatalf("lost base %+v", f)
		}
		if m := f.PossibleMove; m == nil || m.Route != "POST /search" || m.Registration != moveFile+":5" || m.BaseHandler.Start != 7 || m.TargetHandler.Start != 8 || m.TargetHandler.Name != "list" || m.TargetHandler.File != moveFile {
			t.Fatalf("link %+v", m)
		}
		return f.ID
	}
	id := check(runPreflight(t, pr, req), "pass")
	req.Freeze = true
	if check(runPreflight(t, pr, req), "fail") != id {
		t.Fatal("freeze changed finding id")
	}
	raw, err := pr.Watch(t.Context(), mcp.WatchRequest{Service: "catalog", Operation: "GET /orders", ControlOperation: "GET /other", ExpectedBase: base})
	if err != nil {
		t.Fatal(err)
	}
	w := raw.(AgentWatchReport)
	if w.Target.Signal != "missing_registration" || w.Target.PossibleMove == nil || w.Target.PossibleMove.Route != "POST /search" || !strings.Contains(w.NextAction, "POST /search") || w.Target.Calls[0].Location != oldClient+":1" || w.Control.Status != "unchanged" || w.Control.PossibleMove != nil || w.WatchFile.Watches[0].Operation != "GET /orders" {
		t.Fatalf("watch %+v", w)
	}
	head := p.save()
	pinned, err := NewProject(t.Context(), p.dir, "HEAD", "", false, false)
	if err != nil {
		t.Fatal(err)
	}
	history := runPreflight(t, pinned, mcp.PreflightRequest{}).RecentHistory
	if history == nil || len(history.Entries) != 1 || history.Entries[0].Example.FindingID != id {
		t.Fatalf("history %+v", history)
	}
	p.write(moveFile, moveBase)
	req.Commit = head
	if check(runPreflight(t, pinned, req), "fail") != id {
		t.Fatal("different replay")
	}
}

func TestSkipSpeculativeMoves(t *testing.T) {
	const old = "GET /orders"
	const updated = "POST /search"
	next := strings.Replace(moveBase, old, updated, 1)
	for _, tc := range []struct{ name, before, after string }{
		{"shared base", strings.Replace(moveBase, "other)", "list)", 1), next},
		{"shared target", moveBase, strings.Replace(next, "other)", "list)", 1)},
		{"different symbol", moveBase, strings.ReplaceAll(next, "list", "query")},
		{"unchanged alias", strings.Replace(moveBase, "GET /other", updated, 1), next},
		{"inline", strings.Replace(moveBase, ", list)", ", func(w http.ResponseWriter,r *http.Request){})", 1), strings.Replace(next, ", list)", ", func(w http.ResponseWriter,r *http.Request){})", 1)},
		{"renamed file", moveBase, next},
	} {
		t.Run(tc.name, func(t *testing.T) {
			p := newRangeFixture(t)
			p.write(moveFile, tc.before)
			p.write("services/catalog/new.go", "package catalog\n")
			p.save()
			if tc.name == "renamed file" {
				p.write(moveFile, "package catalog\n")
				p.write("services/catalog/new.go", tc.after)
			} else {
				p.write(moveFile, tc.after)
			}
			pr, err := NewProject(t.Context(), p.dir, "HEAD", "", false, false)
			if err != nil {
				t.Fatal(err)
			}
			r := runPreflight(t, pr, mcp.PreflightRequest{Freeze: true})
			if r.Gate != "fail" || r.Review.Coverage.Missing == 0 {
				t.Fatalf("missing removal %+v", r)
			}
			for _, f := range r.Review.Findings {
				if f.PossibleMove != nil {
					t.Fatalf("false move %+v", f.PossibleMove)
				}
			}
		})
	}
}

func TestNamedHandlerInOtherLanguages(t *testing.T) {
	for _, tc := range []struct{ file, src string }{
		{"server.ts", "router.get('/books', list)\nfunction list(req, res) { return res.json({}) }\n"},
		{"server.py", "from fastapi import FastAPI\napp=FastAPI()\n@app.get('/books')\ndef list():\n    return []\n"},
		{"Books.java", "import org.springframework.web.bind.annotation.*;\n@RestController\npublic class Books {\n @GetMapping(\"/books\")\n public String list() {return \"\";}\n}\n"},
	} {
		t.Run(tc.file, func(t *testing.T) {
			p := newRangeFixture(t)
			p.write("compose.yaml", preflightBookshopCompose)
			file := "services/catalog/" + tc.file
			p.write(file, tc.src)
			p.save()
			p.write(file, strings.Replace(tc.src, "/books", "/archive", 1))
			project, err := NewProject(t.Context(), p.dir, "HEAD", "", false, false)
			if err != nil {
				t.Fatal(err)
			}
			r := runPreflight(t, project, mcp.PreflightRequest{Freeze: true})
			if r.Gate != "fail" || len(r.Review.Findings) != 1 {
				t.Fatalf("missing review %+v", r.Review)
			}
			if m := r.Review.Findings[0].PossibleMove; m == nil || m.Route != "GET /archive" || m.TargetHandler.Name != "list" || m.BaseHandler.File != file {
				t.Fatalf("missing move %+v", m)
			}
		})
	}
}
