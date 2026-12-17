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
