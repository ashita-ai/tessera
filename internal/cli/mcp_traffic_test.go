package cli

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/ashita-ai/tessera/internal/localreview"
)

func TestTrafficSession(t *testing.T) {
	p := newRangeFixture(t)
	p.write("services/inventory/main.go", `package main
func main(){
 mux.HandleFunc("GET /books", list)
}`)
	base := p.save()
	p.write("services/inventory/main.go", `package main
func main(){
 mux.HandleFunc("GET /books/{id}", book)
 mux.HandleFunc("POST /books", create)
}`)
	head := p.save()
	p.write("services/inventory/main.go", "package main")
	const start = `{"name":"tessera_context","arguments":`
	replies := localSession(t, p.dir, []string{
		start + `{"query":"GET /books","limit":1}}`,
		start + `{"compare_base":true,"traffic":[{"route":"GET /books/{id}","status":404,"count":3},{"status":200,"count":8},{"route":"GET /books","status":200,"count":11}]}}`,
		start + `{"query":"POST /books"}}`,
		start + `{"traffic":[]}}`,
		start + `{"traffic":[{"route":"GET /books?token=private-value","status":200,"count":2}]}}`,
		start + `{"traffic":[{"route":"GET /books","status":200,"count":0}]}}`,
		start + `{"traffic":[{"route":"GET /books","status":999,"count":1}]}}`,
		start + `{"traffic":[{"route":"GET /books","status":200,"count":1}],"query":"svc"}}`,
		start + `{"traffic":[{"route":"GET /books","status":200,"count":1,"raw":"private-value"}]}}`,
	}, "--head", head)
	for i, r := range replies {
		if r.Result.Failed != (i >= 3) || strings.Contains(r.Result.Content[0].Text, "private-value") {
			t.Fatalf("call %d failed=%t", i, r.Result.Failed)
		}
	}
	var traffic localreview.TrafficReport
	if err := json.Unmarshal(replies[1].Result.Structured, &traffic); err != nil || traffic.Base != base || traffic.BaselineOnly != 11 || traffic.Records != 22 || traffic.Matched != 3 || traffic.Unmatched != 11 || traffic.WithoutRoute != 8 || traffic.Commit != head || traffic.Results[0].Registration != "services/inventory/main.go:3" {
		t.Fatal(err, traffic)
	}
	if prior := traffic.Results[2]; prior.BaseRegistration != "services/inventory/main.go:3" || prior.Watch == nil || prior.Watch.ExpectedHead != head || prior.Watch.ExpectedBase != base || prior.Watch.Operation != "GET /books" {
		t.Fatal(prior)
	}
	var later localreview.CheckoutContext
	if err := json.Unmarshal(replies[2].Result.Structured, &later); err != nil || later.TotalMatches != 1 || later.Results[0].Operation != "POST /books" {
		t.Fatal(err, later)
	}
}

func TestTrafficErrorPreflight(t *testing.T) {
	p := newRangeFixture(t)
	p.write(freezeRoutes, freezeGet)
	base := p.save()
	p.write(freezeRoutes, freezeGet+freezePost)
	head := p.save()
	p.write(freezeRoutes, freezeGet)
	const request = `{"name":"tessera_context","arguments":{"traffic":[{"route":"GET /books","status":200,"count":70},{"route":"POST /books","status":500,"count":3},{"status":503,"count":2}]}}`
	result := localSession(t, p.dir, []string{request}, "--head", head)[0].Result
	var log localreview.TrafficReport
	if result.Failed || json.Unmarshal(result.Structured, &log) != nil || log.ServerErrors == nil || log.ServerErrors.Records != 5 || log.ServerErrors.Unlocated != 2 || log.ServerErrors.Preflight == nil {
		t.Fatal(result)
	}
	args, err := json.Marshal(log.ServerErrors.Preflight)
	if err != nil || !strings.Contains(string(args), base) {
		t.Fatal(err, string(args))
	}
	check := `{"name":"tessera_preflight","arguments":` + string(args) + "}"
	reply := localSession(t, p.dir, []string{request, check}, "--head", head)[1].Result
	var report localreview.PreflightReport
	if reply.Failed || json.Unmarshal(reply.Structured, &report) != nil || report.Base != base || report.Head != head || len(report.Locations) != 1 || report.Locations[0].Impact.Total != 1 || report.Locations[0].Impact.Results[0].Operation != "POST /books" {
		t.Fatal(reply)
	}
}

func TestTrafficSharedRegistration(t *testing.T) {
	p := newRangeFixture(t)
	const file = "services/media/main.go"
	p.write(file, `package main
func install(){
 for _,kind:=range []string{"audio","books","video"} {
  mux.HandleFunc("POST /upload/"+kind,upload)
 }
 mux.HandleFunc("GET /health",health)
}
`)
	p.save()
	p.write("notes.md", "update")
	head := p.save()
	// The alphabetically first route shares the line but had no failures.
	const traffic = `{"name":"tessera_context","arguments":{"traffic":[{"route":"POST /upload/video","status":503,"count":3},{"route":"POST /upload/books","status":500,"count":1},{"route":"POST /upload/audio","status":200,"count":100}]}}`
	var data localreview.TrafficReport
	reply := localSession(t, p.dir, []string{traffic}, "--head", head)[0].Result
	if reply.Failed || json.Unmarshal(reply.Structured, &data) != nil || data.ServerErrors == nil || data.ServerErrors.Records != 4 || data.ServerErrors.Unlocated != 0 {
		t.Fatal(string(reply.Structured))
	}
	q := data.ServerErrors.Preflight
	if q == nil || len(q.Locations) != 1 || q.Locations[0].File != file || q.Locations[0].Line != 4 || q.Limit != 3 {
		t.Fatalf("wrong preflight %+v", q)
	}
	args, err := json.Marshal(q)
	if err != nil {
		t.Fatal(err)
	}
	calls := []string{traffic, `{"name":"tessera_preflight","arguments":` + string(args) + "}"}
	checked := preflightReply(t, localSession(t, p.dir, calls, "--head", head)[1])
	if len(checked.Locations) != 1 || checked.Head != head || checked.Gate != "pass" {
		t.Fatal(checked)
	}
	impact := checked.Locations[0].Impact
	if impact.NextOffset != 0 || len(impact.Results) != 3 {
		t.Fatal(impact)
	}
	for i, op := range []string{"POST /upload/audio", "POST /upload/books", "POST /upload/video"} {
		if impact.Results[i].Operation != op {
			t.Fatal(impact.Results[i])
		}
	}
}
