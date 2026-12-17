package localreview

import (
	"strings"
	"testing"

	"github.com/ashita-ai/tessera/internal/mcp"
)

func TestGinResponsePreflightHistoryAndWatch(t *testing.T) {
	p := newRangeFixture(t)
	p.write("compose.yaml", preflightBookshopCompose)
	const src = "services/catalog/main.go"
	const client = "services/storefront/api.ts"
	const router = `package main
import "github.com/gin-gonic/gin"
func router() *gin.Engine {
	r:=gin.New()
	v:=r.Group("/api")
	v.GET("/books/:id", func(c *gin.Context){c.JSON(200,gin.H{"title":"book"})})
	v.HEAD("/books/:id", func(c *gin.Context){c.JSON(200,gin.H{"title":"book"})})
	v.GET("/authors",func(c *gin.Context){c.JSON(200,gin.H{"names":[]string{}})})
	return r
}`
	p.write(src, router)
	p.write(client, `async function book(){
 const r=await fetch("/api/books/42")
 const b=await r.json()
 return b.title
}
fetch("/books/42")
fetch("/api/authors")`)
	base := p.save()
	p.write(src, strings.ReplaceAll(router, `"title"`, `"name"`))
	head := p.save()
	project, err := NewProject(t.Context(), p.dir, "HEAD", "", false, false)
	if err != nil {
		t.Fatal(err)
	}
	history := runPreflight(t, project, mcp.PreflightRequest{}).RecentHistory
	if history == nil || len(history.Entries) != 1 || history.Entries[0].Head != head || history.Entries[0].RemovedKeys != 1 {
		t.Fatalf("history %+v", history)
	}
	req := mcp.PreflightRequest{Commit: head, ExpectedBase: base, Freeze: true, Locations: []mcp.SourceLocation{
		{File: client, Line: 4}, {File: src, Line: 6}, {File: src, Line: 7}, {File: client, Line: 6}, {File: client, Line: 7},
	}}
	result := runPreflight(t, project, req)
	if result.Gate != "fail" || result.MatchedReview == nil || result.MatchedReview.MatchedTotal != 1 || result.MatchedReview.Coverage.ResponsesCompared != 2 {
		t.Fatalf("batch %+v", result.MatchedReview)
	}
	f := result.MatchedReview.Findings[0]
	if f.ID != history.Entries[0].Example.FindingID || f.Field != "title" || f.Operation != "GET /api/books/{id}" || f.Watch == nil {
		t.Fatalf("finding %+v", f)
	}
	for i, loc := range result.Locations {
		if (i < 2) != (loc.MatchedTotal == 1) || (i == 3) != (loc.Status == "unresolved") {
			t.Errorf("unexpected match at %d %+v", i, loc)
		}
	}
	raw, err := project.Watch(t.Context(), mcp.WatchRequest{Commit: head, ExpectedBase: base, Service: f.Watch.Service, Operation: f.Watch.Operation, ControlOperation: "HEAD /api/books/{id}", Mode: "any"})
	if err != nil {
		t.Fatal(err)
	}
	watch := raw.(AgentWatchReport)
	if watch.Target.Signal != "source_hint" || watch.Control == nil || watch.Control.Status != "unchanged" || watch.BaseCommit != base || watch.HeadCommit != head {
		t.Fatalf("watch %+v", watch)
	}
}
