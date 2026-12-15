package cli

import (
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/ashita-ai/tessera/internal/discovery"
	"github.com/ashita-ai/tessera/internal/domain"
	"github.com/ashita-ai/tessera/internal/wire"
)

// These unit fixtures supply pre-scoped baseline evidence. Git integration
// tests below also exercise ownership validation in previewWatches.
func evaluateWatches(report *reviewReport, rules []operationWatch) []watchResult {
	results := make([]watchResult, len(rules))
	for i, rule := range rules {
		results[i] = evaluateWatch(report, rule, true, nil)
	}
	return results
}

func checkWatch(t *testing.T, got watchResult, status string, reasons ...string) {
	t.Helper()
	if got.Status != status || len(got.Reasons) == 0 && status != "unchanged" ||
		status == "unchanged" && len(got.Reasons)+len(got.Callers) > 0 {
		t.Fatalf("expected %s: %+v", status, got)
	}
	text := strings.Join(got.Reasons, " ")
	for _, want := range reasons {
		if !strings.Contains(text, want) {
			t.Fatalf("missing %q: %+v", want, got)
		}
	}
	if strings.Contains(text, "sensitive") {
		t.Fatalf("watch exposed raw values: %+v", got)
	}
}

func TestWatchEvalContractScope(t *testing.T) {
	const read, list = "GET /books/{id}", "GET /books"
	const old, next = "catalog/api.yaml", "catalog/v2.yaml"
	report := &reviewReport{
		Invalid: 1, Breaking: 1,
		Files: []reviewFile{
			{Path: "other/api.yaml", Error: "sensitive"},
			{
				beforeName: old, Path: next, Diff: &domain.DiffResult{Changes: []domain.DiffChange{
					{Code: "RESPONSE_FIELD_REMOVED", Severity: domain.SeverityBreaking, Operation: read, FieldPath: "price", Message: "sensitive", OldValue: "sensitive", NewValue: "sensitive"},
					{Code: "RESPONSE_FIELD_ADDED", Severity: domain.SeverityInfo, Operation: list, FieldPath: "name"},
					{Code: "RESPONSE_ENUM_VALUE_ADDED", Severity: domain.SeverityWarning, Locations: []domain.DiffLocation{{Operation: list}}, FieldPath: "status"},
				}},
				Callers: []domain.InferredDepInfo{
					{Producer: "catalog", Consumer: "reader", OperationKey: read},
					{Producer: "catalog", Consumer: "reader", OperationKey: read},
					{Producer: "catalog", Consumer: "desk", OperationKey: read},
					{Producer: "other", Consumer: "unrelated", OperationKey: read},
					{Producer: "catalog", Consumer: "unrelated", OperationKey: "GET /health"},
				},
			},
		},
	}
	rules := []operationWatch{
		{Service: "catalog", Operation: read, SpecPath: old, Mode: "breaking", Destination: "desk"},
		{Service: "catalog", Operation: list, SpecPath: next, Mode: "any", Destination: "sales"},
		{Service: "catalog", Operation: list, SpecPath: old, Mode: "breaking"},
		{Service: "other", Operation: read, SpecPath: "other/api.yaml", Mode: "any"},
		{Service: "catalog", Operation: "GET /health", SpecPath: old, Mode: "any"},
		{Service: "unrelated", Operation: read, SpecPath: "unrelated/api.yaml", Mode: "any"},
	}
	results := evaluateWatches(report, rules)
	if len(results) != len(rules) || results[0].Watch.Destination != "desk" || results[1].Watch.Destination != "sales" {
		t.Fatalf("result ordering: %+v", results)
	}
	checkWatch(t, results[0], "changed", "RESPONSE_FIELD_REMOVED", "price", next)
	if !slices.Equal(results[0].Callers, []string{"desk", "reader"}) {
		t.Fatalf("incorrectly scoped callers: %+v", results[0])
	}
	checkWatch(t, results[1], "changed", "RESPONSE_FIELD_ADDED", "RESPONSE_ENUM_VALUE_ADDED")
	checkWatch(t, results[2], "unchanged")
	checkWatch(t, results[3], "incomplete")
	checkWatch(t, results[4], "unchanged")
	checkWatch(t, results[5], "unchanged")
}

func TestWatchEvalSharedTypeAndGlobalScope(t *testing.T) {
	const method = "library.Books/Read"
	rule := operationWatch{Service: "library", Operation: method, SpecPath: "books.proto", Mode: "breaking"}
	diff := &domain.DiffResult{}
	report := &reviewReport{Files: []reviewFile{{Path: rule.SpecPath, Diff: diff}}}
	run := func(change domain.DiffChange) watchResult {
		diff.Changes = []domain.DiffChange{change}
		return evaluateWatches(report, []operationWatch{rule})[0]
	}
	shared := domain.DiffChange{Code: "GRPC_FIELD_REMOVED", Severity: domain.SeverityBreaking, AffectedOperations: []string{"library.Books/Write", method}}
	checkWatch(t, run(shared), "changed", shared.Code)
	shared.AffectedOperations = shared.AffectedOperations[:1]
	checkWatch(t, run(shared), "unchanged")
	shared.AffectedOperations = nil
	checkWatch(t, run(shared), "incomplete", shared.Code)
	for _, code := range []string{"GRPC_PACKAGE_CHANGED", "CONTRACT_REMOVED"} {
		checkWatch(t, run(domain.DiffChange{Code: code, Severity: domain.SeverityBreaking}), "changed", code)
	}
	added := domain.DiffChange{Code: "CONTRACT_ADDED", Severity: domain.SeverityInfo}
	checkWatch(t, run(added), "unchanged")
	rule.Mode = "any"
	checkWatch(t, run(added), "changed", added.Code)
	checkWatch(t, run(domain.DiffChange{Code: "GRPC_MESSAGE_ADDED", Severity: domain.SeverityInfo}), "unchanged")
	report.Files = nil
	report.edits = gitEdits{{oldName: rule.SpecPath, name: "next.proto"}}
	checkWatch(t, evaluateWatches(report, []operationWatch{rule})[0], "incomplete")
}

func TestWatchEvalRegistrations(t *testing.T) {
	const op, route = "GET /books/{id}", "GET /v1/books/{book}"
	rule := operationWatch{Service: "library", Operation: op, RegistrationFile: "routes.go", SpecPath: "api.yaml", registrationOperation: route}
	scan := newReviewRouteScan("base")
	r := &reviewReport{RouteScan: scan, edits: gitEdits{{oldName: "server.go", name: rule.RegistrationFile}}}
	run := func(mode string) watchResult {
		rule.Mode = mode
		return evaluateWatches(r, []operationWatch{rule})[0]
	}
	checkWatch(t, run("source"), "changed", "REGISTRATION_FILE_EDITED")
	checkWatch(t, run("any"), "unchanged")
	d := domain.InferredDepInfo{Producer: "library", Consumer: "reader", OperationKey: op, Evidence: "client.go:22"}
	removal := discovery.RouteRemoval{ServiceName: "library", SpecPath: rule.SpecPath, Route: route, Operation: op, Location: "server.go:19", Callers: []domain.InferredDepInfo{d}}
	scan.Removed = []discovery.RouteRemoval{removal}
	for _, mode := range []string{"breaking", "any", "source"} {
		got := run(mode)
		checkWatch(t, got, "changed", "REGISTRATION_MISSING", "server.go:19")
		if !slices.Equal(got.Callers, []string{"reader"}) {
			t.Fatalf("missing registered caller: %+v", got)
		}
	}
	for _, variant := range []func(*discovery.RouteRemoval){
		func(r *discovery.RouteRemoval) { r.SpecPath = "other.yaml" },
		func(r *discovery.RouteRemoval) { r.Operation = "POST /books" },
		func(r *discovery.RouteRemoval) { r.ServiceName = "other" },
		func(r *discovery.RouteRemoval) { r.Location = "other.go:19" },
		func(r *discovery.RouteRemoval) { r.Route = "GET /other" },
	} {
		scan.Removed[0] = removal
		variant(&scan.Removed[0])
		checkWatch(t, run("any"), "unchanged")
	}
	rule.SpecPath, rule.Operation = "", route
	scan.Removed[0] = removal
	checkWatch(t, run("breaking"), "changed", "REGISTRATION_MISSING")
	scan.Removed = nil
	scan.editedCallers = []discovery.RouteCallers{{ServiceName: "library", Route: route, Location: "server.go:19", Callers: []domain.InferredDepInfo{d}}}
	checkWatch(t, run("any"), "changed", "CALLER_AND_ROUTE_FILE_EDITED", "client.go:22")
	checkWatch(t, run("breaking"), "unchanged")
	scan.editedCallers, scan.skippedCallers = nil, true
	checkWatch(t, run("any"), "incomplete")
	checkWatch(t, run("breaking"), "unchanged")
	scan.skippedCallers, rule.registrationAdded = false, true
	checkWatch(t, run("any"), "changed", "REGISTRATION_ADDED")
	checkWatch(t, run("breaking"), "unchanged")
	rule.registrationAdded = false
	scan.Error = "sensitive"
	checkWatch(t, run("breaking"), "incomplete")
	checkWatch(t, run("source"), "changed", "REGISTRATION_FILE_EDITED", "Cannot compare")
}

func TestWatchEvalLinkedWireEvidence(t *testing.T) {
	rule := operationWatch{Service: "library", Operation: "GET /books", RegistrationFile: "lib/server.go", registrationOperation: "GET /v1/books"}
	calls := []wireCall{
		{Producer: "library", Consumer: "reader", Operation: rule.Operation, Role: "response", Decode: "client.go:17"},
		{Producer: "library", Operation: rule.registrationOperation, Role: "handler", Registration: "lib/server.go:2", Decode: "lib/server.go:21"},
		{Producer: "library", Operation: "", Consumer: "unknown"},
		{Producer: "other", Operation: rule.Operation, Consumer: "unrelated"},
		{Producer: "library", Operation: "GET /other", Consumer: "unrelated"},
		{Producer: "library", Operation: rule.Operation, Registration: "other.go:12", Consumer: "unrelated"},
	}
	scan := &reviewWireScan{Groups: []wireGroup{{Kind: "renamed", Before: "cost", After: "sensitive", Changes: []wireSite{{Calls: calls}}}}}
	r := &reviewReport{RouteScan: newReviewRouteScan("base"), WireScan: scan}
	run := func(mode string) watchResult {
		rule.Mode = mode
		return evaluateWatches(r, []operationWatch{rule})[0]
	}
	got := run("any")
	checkWatch(t, got, "changed", "JSON_RENAMED", "cost", "client.go:17", "lib/server.go:21")
	if len(got.Reasons) != 2 || !slices.Equal(got.Callers, []string{"reader"}) {
		t.Fatalf("incorrect JSON evidence: %+v", got)
	}
	checkWatch(t, run("breaking"), "unchanged")
	rule.SpecPath, rule.ambiguousWire = "v1.yaml", true
	got = run("any")
	checkWatch(t, got, "changed", "handler decoder", "several contracts")
	if len(got.Callers) != 0 || strings.Contains(strings.Join(got.Reasons, " "), "client.go") {
		t.Fatalf("shared call associated with a specific version: %+v", got)
	}
	rule.SpecPath, rule.ambiguousWire = "", false
	scan.Groups[0].Changes[0].Calls = calls[2:]
	scan.Issues = []wire.Issue{{Location: "other/model.go:32", Message: "sensitive"}}
	checkWatch(t, run("any"), "unchanged")
	scan.Issues[0].Location = "lib/model.go:32"
	checkWatch(t, run("any"), "incomplete")
	checkWatch(t, run("breaking"), "unchanged")
	scan.Issues, scan.Error = nil, "sensitive"
	checkWatch(t, run("any"), "incomplete")
	checkWatch(t, run("breaking"), "unchanged")
}

func TestWatchEvalBounds(t *testing.T) {
	rule := operationWatch{Service: "library", Operation: "Query.books", SpecPath: "api.gql", Mode: "any"}
	f := reviewFile{Path: rule.SpecPath, Diff: &domain.DiffResult{}}
	for i := 20; i > 0; i-- {
		name := fmt.Sprintf("item%02d", i)
		f.Diff.Changes = append(f.Diff.Changes, domain.DiffChange{Code: "GQL_FIELD_REMOVED", FieldPath: name, AffectedOperations: []string{rule.Operation}})
		f.Callers = append(f.Callers, domain.InferredDepInfo{Producer: rule.Service, OperationKey: rule.Operation, Consumer: name})
	}
	got := evaluateWatches(&reviewReport{Files: []reviewFile{f}}, []operationWatch{rule})[0]
	checkWatch(t, got, "changed", "item01", "11 additional reasons", "10 additional callers")
	if len(got.Reasons) != 10 || len(got.Callers) != 10 || got.Callers[0] != "item01" {
		t.Fatalf("watch bounds: %+v", got)
	}
}

func TestWatchEvalNativeSharedFields(t *testing.T) {
	p := newRangeFixture(t)
	const schema = "type Query { order: Order, status: String } type Order { id: ID, currency: String }"
	p.write("schema.graphql", schema)
	p.write("orders.proto", strings.Replace(protoOrders, "rpc Find", "rpc ReadKey(Key) returns (Key); rpc Find", 1))
	p.write("messages.proto", protoMessages)
	p.save()
	p.write("schema.graphql", strings.Replace(schema, "currency: String", "label: String", 1))
	p.write("messages.proto", strings.Replace(protoMessages, "string currency=1;", "", 1))

	report, err := reviewRange(t.Context(), p.dir, "HEAD", "")
	if err != nil || report.Invalid != 0 {
		t.Fatalf("could not compare services: %+v %v", report, err)
	}
	got := evaluateWatches(report, []operationWatch{
		{Service: "orders", Operation: "shop.Orders/Find", SpecPath: "orders.proto", Mode: "breaking"},
		{Service: "orders", Operation: "shop.Orders/ReadKey", SpecPath: "orders.proto", Mode: "any"},
		{Service: "orders", Operation: "Query.order", SpecPath: "schema.graphql", Mode: "any"},
		{Service: "orders", Operation: "Query.status", SpecPath: "schema.graphql", Mode: "any"},
	})
	checkWatch(t, got[0], "changed", "GRPC_FIELD_REMOVED", "currency")
	checkWatch(t, got[1], "unchanged")
	checkWatch(t, got[2], "changed", "GQL_FIELD_REMOVED", "currency", "GQL_FIELD_ADDED", "label")
	if !strings.HasPrefix(got[2].Reasons[0], "GQL_FIELD_REMOVED") {
		t.Fatalf("first reason hid a break: %+v", got[2])
	}
	checkWatch(t, got[3], "unchanged")
}

func TestWatchEvalRegistrationAdditionsRespectShape(t *testing.T) {
	p := newRangeFixture(t)
	p.write(freezeRoutes, freezeGet)
	p.write("services/reader/client.ts", "fetch('http://catalog/books/1')")
	base := p.save()
	p.write(freezeRoutes, "router.get('/books/:isbn', read)\nrouter.post('/books/:isbn', save)\n")
	head := p.save()
	var index reviewCallerIndex
	preview, err := index.previewWatches(t.Context(), p.dir, base, head, []operationWatch{
		{Service: "catalog", Operation: "GET /books/{isbn}", RegistrationFile: freezeRoutes, Mode: "any"},
		{Service: "catalog", Operation: "GET /books/{id}", RegistrationFile: freezeRoutes, Mode: "breaking"},
		{Service: "catalog", Operation: "GET /books/{isbn}", RegistrationFile: freezeRoutes, Mode: "source"},
		{Service: "catalog", Operation: "POST /books/{isbn}", RegistrationFile: freezeRoutes, Mode: "any"},
	})
	if err != nil {
		t.Fatal(err)
	}
	checkWatch(t, preview.Results[0], "unchanged")
	checkWatch(t, preview.Results[1], "unchanged")
	checkWatch(t, preview.Results[2], "changed", "REGISTRATION_FILE_EDITED")
	checkWatch(t, preview.Results[3], "changed", "REGISTRATION_ADDED")
}

const watchBookModel = "package model\ntype Book struct { Cost int `json:\"cost\"` }"
const watchBookAPI = "services/catalog/api.yaml"

func writeWatchDecoder(p rangeFixture) {
	p.write("go.mod", "module example.test/books\n")
	p.write("model/book.go", watchBookModel)
	p.write(watchBookAPI, callerSpec)
	p.write("services/reader/client.go", `package reader
import "net/http"
import "encoding/json"
import "example.test/books/model"
func get(c *http.Client) {
 req, err := http.NewRequest("GET", "http://catalog/bookmarks", nil)
 if err!=nil{return}
 resp,err:=c.Do(req)
 if err!=nil{return}
 defer resp.Body.Close()
 var book model.Book
 json.NewDecoder(resp.Body).Decode(&book)
}`)
}

func TestWatchEvalAmbiguousWireScope(t *testing.T) {
	p := newRangeFixture(t)
	writeWatchDecoder(p)
	const api = watchBookAPI
	p.write("services/catalog/other.yaml", strings.Replace(callerSpec, "1.0.0", "2.0.0", 1))
	base := p.save()
	p.write("model/book.go", strings.Replace(watchBookModel, "cost", "price", 1))
	head := p.save()
	var index reviewCallerIndex
	preview, err := index.previewWatches(t.Context(), p.dir, base, head, []operationWatch{
		{Service: "catalog", Operation: "GET /bookmarks", SpecPath: api, Mode: "any", Destination: "sales"},
		{Service: "catalog", Operation: "GET /bookmarks", SpecPath: api, Mode: "breaking", Destination: "operator"},
		{Service: "catalog", Operation: "DELETE /books/{id}", SpecPath: api, Mode: "any", Destination: "support"},
	})
	if err != nil {
		t.Fatal(err)
	}
	checkWatch(t, preview.Results[0], "incomplete", "several contracts")
	checkWatch(t, preview.Results[1], "unchanged")
	checkWatch(t, preview.Results[2], "unchanged")
	if len(preview.Notifications) != 0 {
		t.Fatal("ambiguous operation would send an alert")
	}
}

func TestWatchEvalBaselineContractOwnership(t *testing.T) {
	const next = "services/catalog/next.yaml"
	for _, scenario := range []string{"added", "added with unrelated decoder edit", "renamed with decoder edit"} {
		t.Run(scenario, func(t *testing.T) {
			p := newRangeFixture(t)
			writeWatchDecoder(p)
			base := p.save()
			renamed := strings.HasPrefix(scenario, "renamed")
			if renamed {
				p.git("mv", watchBookAPI, next)
			} else {
				p.write(next, strings.Replace(callerSpec, "1.0.0", "2.0.0", 1))
			}
			if scenario != "added" {
				p.write("model/book.go", strings.Replace(watchBookModel, "cost", "price", 1))
			}
			head := p.save()
			var index reviewCallerIndex
			preview, err := index.previewWatches(t.Context(), p.dir, base, head, []operationWatch{
				{Service: "catalog", Operation: "GET /bookmarks", SpecPath: next, Mode: "any", Destination: "sales"},
			})
			if err != nil {
				t.Fatal(err)
			}
			got := preview.Results[0]
			if renamed {
				checkWatch(t, got, "changed", "JSON_RENAMED")
				if !slices.Equal(got.Callers, []string{"reader"}) {
					t.Fatalf("rename lost baseline caller: %+v", got)
				}
				return
			}
			checkWatch(t, got, "changed", "CONTRACT_ADDED")
			if len(got.Reasons) != 1 || len(got.Callers) != 0 || len(preview.Notifications) != 1 || strings.Contains(preview.Notifications[0].Text, "reader") {
				t.Fatalf("new contract inherited evidence from another version: %+v", preview)
			}
		})
	}
}
