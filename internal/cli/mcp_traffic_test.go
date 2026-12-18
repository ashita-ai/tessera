package cli

import (
	"encoding/json"
	"reflect"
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

func TestTrafficWindowComparison(t *testing.T) {
	p := newRangeFixture(t)
	const file = "services/media/main.go"
	p.write(file, `package main
func register(){
 mux.HandleFunc("POST /old", legacy)
}
`)
	base := p.save()
	p.write(file, `package main
func register(){
 for _,item:=range []string{"one","two"}{
  mux.HandleFunc("POST /upload/"+item, receive)
 }
 mux.HandleFunc("GET /health", check)
}
`)
	head := p.save()
	const before = `[{"route":"POST /upload/two","status":503,"count":9},{"route":"GET /health","status":200,"count":20},{"route":"POST /old","status":200,"count":2}]`
	const after = `[{"route":"POST /upload/one","status":502,"count":2},{"route":"GET /health","status":200,"count":21},{"route":"POST /old","status":404,"count":3}]`
	request := func(s string) string { return `{"name":"tessera_context","arguments":{` + s + `}}` }
	compare := `"previous_traffic":` + before + `,"traffic":` + after + `,"compare_base":true`
	replies := localSession(t, p.dir, []string{
		request(compare),
		request(compare + `,"query":"GET /health"`),
		request(compare + `,"query":"POST /old"`),
		request(compare + `,"limit":1`),
		request(compare + `,"offset":1`),
		request(`"previous_traffic":` + before),
		request(`"traffic_id":"unknown"`),
		request(compare + `,"traffic_id":"unknown"`),
		request(strings.Replace(compare, "POST /upload/two", "POST /upload/two?token=private-value", 1)),
		request(strings.Replace(compare, "GET /health", "GET /health#private-value", 1)),
		request(strings.Replace(compare, "POST /upload/one", "POST /upload/one?token=private-value", 1)),
		request(strings.Replace(compare, `"count":9`, `"count":0`, 1)),
		request(strings.Replace(compare, `"count":9`, `"count":9,"payload":"private-value"`, 1)),
	}, "--head", head)
	for i, r := range replies {
		if r.Result.Failed != (i >= 4) || strings.Contains(r.Result.Content[0].Text, "private-value") {
			t.Fatalf("call %d failed=%t", i, r.Result.Failed)
		}
	}
	read := func(i int) localreview.TrafficComparison {
		t.Helper()
		var out localreview.TrafficComparison
		if err := json.Unmarshal(replies[i].Result.Structured, &out); err != nil {
			t.Fatal(err)
		}
		return out
	}
	r := read(0)
	if r.Commit != head || r.Base != base || r.Total != 4 || r.Paired != 2 || r.Previous.BaselineOnly != 2 || r.Current.BaselineOnly != 3 || r.Current.Unmatched != 3 || r.Preflight == nil || r.Preflight.ExpectedBase != base || r.Preflight.Limit != 2 || len(r.Preflight.Locations) != 1 || r.Preflight.Locations[0].Line != 4 {
		t.Fatal(r)
	}
	control := read(1)
	if control.Matched != 1 || !reflect.DeepEqual(control.Current, r.Current) || control.Preflight == nil || control.Preflight.Limit != 1 || control.Preflight.Locations[0].Line != 6 {
		t.Fatal(control)
	}
	removed := read(2)
	if removed.Matched != 1 || removed.Preflight != nil || removed.Results[0].Watch == nil || removed.Results[0].Watch.ExpectedHead != head || removed.Results[0].ClientDelta == nil || *removed.Results[0].ClientDelta != 3 {
		t.Fatal(removed)
	}
	page := read(3)
	if page.Total != 4 || page.Matched != 4 || len(page.Results) != 1 || page.Next["traffic_id"] != page.ID || page.Next["previous_traffic"] != nil || page.ID == "" {
		t.Fatal(page)
	}
	args, err := json.Marshal(r.Preflight)
	if err != nil {
		t.Fatal(err)
	}
	check := `{"name":"tessera_preflight","arguments":` + string(args) + "}"
	out := localSession(t, p.dir, []string{request(compare), check}, "--head", head)[1].Result
	var pf localreview.PreflightReport
	if out.Failed || json.Unmarshal(out.Structured, &pf) != nil || pf.Base != base || pf.Head != head || len(pf.Locations) != 1 || len(pf.Locations[0].Impact.Results) != 2 {
		t.Fatal(out)
	}
}

func TestTrafficWindowStatusEvidence(t *testing.T) {
	p := newRangeFixture(t)
	p.write("services/media/main.go", `package main
import "net/http"
func register() {
 http.HandleFunc("POST /upload", receive)
 http.HandleFunc("GET /health", health)
}
func receive(w http.ResponseWriter, r *http.Request) {
 if err := put(r); err != nil {
  deny(w, http.StatusServiceUnavailable, "private-message")
  return
 }
 if r.Body == nil { http.Error(w, "private-message", 400) }
}
func deny(w http.ResponseWriter, code int, message string) {
 w.WriteHeader(code)
}
func health(w http.ResponseWriter, r *http.Request) { w.WriteHeader(502) }
`)
	p.save()
	p.write("readme", "revision")
	head := p.save()
	const params = `{"name":"tessera_context","arguments":{"previous_traffic":[{"route":"POST /upload","status":503,"count":8}],"traffic":[{"route":"POST /upload","status":200,"count":1},{"route":"GET /health","status":200,"count":5}]`
	replies := localSession(t, p.dir, []string{params + `}}`, params + `,"query":"POST /upload"}}`, params + `,"query":"GET /health"}}`}, "--head", head)
	for i, reply := range replies {
		var out localreview.TrafficComparison
		if reply.Result.Failed || json.Unmarshal(reply.Result.Structured, &out) != nil || len(out.Results) == 0 || strings.Contains(reply.Result.Content[0].Text, "private-message") {
			t.Fatalf("reply %d: unexpected evidence", i)
		}
		hit := out.Results[0]
		if i == 2 {
			if hit.WriteCount != 0 || len(hit.PossibleWrites) != 0 {
				t.Fatal("control", hit)
			}
			continue
		}
		if hit.WriteCount != 1 || len(hit.PossibleWrites) != i {
			t.Fatal(hit)
		}
		if i == 1 {
			w := hit.PossibleWrites[0]
			if w.Status != 503 || w.Line != 9 || w.ForwardedAt != 15 || w.Writer != "deny" || w.ErrorFrom != "put" || w.CallLine != 8 {
				t.Fatal(w)
			}
		}
	}
}

func TestTrafficResponseDeclarations(t *testing.T) {
	p := newRangeFixture(t)
	p.write("services/catalog/main.go", `package main
import "net/http"
func main(){
 http.HandleFunc("GET /books/{id}", func(w http.ResponseWriter, r *http.Request){ w.WriteHeader(503) })
 http.HandleFunc("GET /control", health)
 http.HandleFunc("GET /local", local)
}
`)
	const file = "services/catalog/openapi.yaml"
	const doc = `openapi: 3.0.3
info: {title: Books, version: "1"}
paths:
  /books/{isbn}:
    get:
      responses:
        '200': {description: Book}
        '404': {description: Gone}
        '4XX': {description: Other}
  /control:
    get:
      responses:
        default: {description: Example}
`
	p.write(file, doc)
	p.save()
	p.write("revision", "v2")
	head := p.save()
	p.write(file, strings.Replace(doc, "'200'", "'503'", 1))
	const before = `[{"route":"GET /books/{id}","status":404,"count":3},{"route":"GET /control","status":503,"count":4},{"route":"GET /local","status":503,"count":5}]`
	const after = `[{"route":"GET /books/{id}","status":403,"count":6},{"route":"GET /books/{id}","status":503,"count":7},{"status":500,"count":8}]`
	const params = `{"name":"tessera_context","arguments":{"traffic":` + after + `,"previous_traffic":` + before
	replies := localSession(t, p.dir, []string{
		params + `}}`, params + `,"query":"GET /books"}}`,
		`{"name":"tessera_context","arguments":{"traffic":` + before + `}}`,
		params + `,"caller_check":"missing","response_check":"unverified"}}`,
		params + `,"caller_check":"present"}}`,
		`{"name":"tessera_context","arguments":{"traffic":` + before + `,"caller_check":"missing"}}`,
	}, "--head", head)
	var summary, drill localreview.TrafficComparison
	var single localreview.TrafficReport
	for i, dst := range []any{&summary, &drill, &single} {
		if result := replies[i].Result; result.Failed || json.Unmarshal(result.Structured, dst) != nil {
			t.Fatal(result)
		}
	}
	var gaps, present localreview.TrafficComparison
	if json.Unmarshal(replies[3].Result.Structured, &gaps) != nil || json.Unmarshal(replies[4].Result.Structured, &present) != nil || !replies[5].Result.Failed {
		t.Fatal(replies[3:])
	}
	if summary.MissingCallerArguments["caller_check"] != "missing" || gaps.Matched != 1 || gaps.Results[0].Operation != "GET /local" || present.Matched != 0 || single.WithoutStaticCaller != 12 || single.ServerErrorsWithoutCaller != 9 || gaps.Current.WithoutStaticCaller != 13 || gaps.Current.ServerErrorsWithoutCaller != 7 {
		t.Fatal(summary, gaps, present, single)
	}
	if summary.Previous.Checked != 7 || summary.Previous.Unlisted != 0 || summary.Current.Checked != 13 || summary.Current.Unlisted != 7 || summary.Current.WithoutRoute != 8 {
		t.Fatalf("%+v", summary)
	}
	for _, h := range summary.Results {
		if len(h.StatusMatches) != 0 {
			t.Fatal(h)
		}
	}
	if len(drill.Results) != 1 || !reflect.DeepEqual(drill.Current, summary.Current) || !reflect.DeepEqual(drill.Previous, summary.Previous) {
		t.Fatal(drill)
	}
	h := drill.Results[0]
	if h.SpecPath != file || h.ResponseCheck != "unlisted" || h.StatusMatches[404] != "404" || h.StatusMatches[403] != "4XX" || h.StatusMatches[503] != "unlisted" || len(h.PossibleWrites) != 1 || h.PossibleWrites[0].Line != 4 {
		t.Fatal(h)
	}
	if len(single.Results) != 3 || single.Results[0].ResponseCheck != "listed" || single.Results[1].StatusMatches[503] != "default" || single.Results[2].ResponseCheck != "unverified" {
		t.Fatal(single)
	}
}

func TestTrafficPythonWrites(t *testing.T) {
	p := newRangeFixture(t)
	p.write("shop/app.py", `from fastapi import FastAPI, HTTPException, status
app = FastAPI()

@app.get("/items")
def items():
    if blocked():
        raise HTTPException(status.HTTP_429_TOO_MANY_REQUESTS, "sensitive")
    raise HTTPException(400)
`)
	p.save()
	p.write("revision", "next")
	head := p.save()
	const request = `{"name":"tessera_context","arguments":{"traffic":[{"route":"GET /items","status":429,"count":6}],"previous_traffic":[{"route":"GET /items","status":200,"count":2}],"query":"items"`
	replies := localSession(t, p.dir, []string{
		request + `}}`,
		request + `,"write_group":1}}`,
		`{"name":"tessera_context","arguments":{"traffic_id":"expired","write_group":1,"offset":8}}`,
		`{"name":"tessera_context","arguments":{"write_group":1,"offset":8}}`,
	}, "--head", head)
	var r localreview.TrafficComparison
	reply := replies[0].Result
	if reply.Failed || json.Unmarshal(reply.Structured, &r) != nil || len(r.Results) != 1 || strings.Contains(string(reply.Structured), "sensitive") {
		t.Fatal(reply)
	}
	h := r.Results[0]
	if h.WriteCount != 1 || len(h.PossibleWrites) != 1 || h.PossibleWrites[0].Status != 429 || h.PossibleWrites[0].Line != 7 || h.PossibleWrites[0].Writer != "HTTPException" || h.NextWrites != nil {
		t.Fatal(h)
	}
	for _, bad := range replies[1:] {
		if !bad.Result.Failed {
			t.Fatal("accepted invalid write cursor")
		}
	}
}
