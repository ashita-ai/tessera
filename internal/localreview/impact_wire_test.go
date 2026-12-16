package localreview

import (
	"fmt"
	"slices"
	"strings"
	"testing"
	"testing/fstest"

	"github.com/ashita-ai/tessera/internal/mcp"
)

func TestImpactWireStructAndPathConstant(t *testing.T) {
	p := newRangeFixture(t)
	p.write("go.mod", "module example.test/shop\ngo 1.24\n")
	p.write("compose.yaml", `services:
  orders:
    build: ./services/orders
  checkout:
    build: ./services/checkout
`)
	p.write("wire/spec.go", `package wire

type OrderSpec struct {
	ID     string `+"`json:\"id\"`"+`
	Amount int64  `+"`json:\"amount\"`"+`
}

type UnusedSpec struct {
	Note string `+"`json:\"note\"`"+`
}

type internalOnly struct {
	Flag bool `+"`json:\"flag\"`"+`
}
`)
	p.write("wire/endpoints.go", `package wire

const (
	OrdersPath = "/internal/orders"
	HealthPath = "/internal/health"
	UnusedPath = "/internal/unused"
)
`)
	p.write("services/orders/types.go", `package orders

type LocalReceipt struct {
	OrderID string `+"`json:\"order_id\"`"+`
}
`)
	p.write("services/orders/server.go", `package orders

import (
	"encoding/json"
	"net/http"

	"example.test/shop/wire"
)

func RegisterRoutes(mux *http.ServeMux) {
	mux.HandleFunc("POST "+wire.OrdersPath, createOrder)
	mux.HandleFunc("GET "+wire.HealthPath, getHealth)
}

func createOrder(w http.ResponseWriter, r *http.Request) {
	var spec wire.OrderSpec
	_ = json.NewDecoder(r.Body).Decode(&spec)
	_ = json.NewEncoder(w).Encode(LocalReceipt{OrderID: spec.ID})
}

func getHealth(w http.ResponseWriter, r *http.Request) {
	w.WriteHeader(http.StatusOK)
}
`)
	p.write("services/checkout/client.go", `package checkout

import (
	"bytes"
	"encoding/json"
	"net/http"

	"example.test/shop/wire"
)

func SubmitOrder(base string, spec wire.OrderSpec) error {
	body, _ := json.Marshal(spec)
	_, err := http.Post("http://orders"+wire.OrdersPath, "application/json", bytes.NewReader(body))
	return err
}

func Ping(base string) error {
	_, err := http.Get("http://orders/internal/health")
	return err
}
`)
	p.save()

	project, err := NewProject(t.Context(), p.dir, "HEAD", "", false, false)
	if err != nil {
		t.Fatal(err)
	}

	// 1. Cursor inside exported struct OrderSpec (wire/spec.go:4) -> resolves ONLY POST /internal/orders + checkout caller!
	rawStruct, err := project.Impact(t.Context(), "wire/spec.go", 4, 10, 0)
	if err != nil {
		t.Fatal(err)
	}
	structRep := rawStruct.(ImpactReport)
	if structRep.Status != "located" || structRep.Total != 1 {
		t.Fatalf("OrderSpec impact: status=%s total=%d results=%+v", structRep.Status, structRep.Total, structRep.Results)
	}
	hit := structRep.Results[0]
	if hit.Service != "orders" || hit.Operation != "POST /internal/orders" {
		t.Fatalf("unexpected operation for OrderSpec: %+v", hit)
	}
	if !slices.Equal(hit.MatchedBy, []string{"wire_type"}) {
		t.Errorf("expected MatchedBy=[wire_type], got %v", hit.MatchedBy)
	}
	if len(hit.Calls) != 1 || hit.Calls[0].Consumer != "checkout" {
		t.Errorf("expected checkout caller, got %+v", hit.Calls)
	}
	if !slices.Contains(structRep.Unknowns, wireTypeUnknownNote) {
		t.Errorf("missing static-scope caveat in Unknowns: %v", structRep.Unknowns)
	}

	// 2. Cursor on exported path constant OrdersPath (wire/endpoints.go:4) -> resolves ONLY POST /internal/orders, NOT GET /internal/health!
	rawConst, err := project.Impact(t.Context(), "wire/endpoints.go", 4, 10, 0)
	if err != nil {
		t.Fatal(err)
	}
	constRep := rawConst.(ImpactReport)
	if constRep.Status != "located" || constRep.Total != 1 || constRep.Results[0].Operation != "POST /internal/orders" {
		t.Fatalf("OrdersPath impact: status=%s total=%d results=%+v", constRep.Status, constRep.Total, constRep.Results)
	}
	if !slices.Equal(constRep.Results[0].MatchedBy, []string{"wire_const"}) {
		t.Errorf("expected MatchedBy=[wire_const], got %v", constRep.Results[0].MatchedBy)
	}
	if !slices.Contains(constRep.Unknowns, wireConstUnknownNote) {
		t.Errorf("missing wire_const caveat in Unknowns: %v", constRep.Unknowns)
	}

	// 3. Cursor on HealthPath (wire/endpoints.go:5) -> resolves ONLY GET /internal/health!
	rawHealth, err := project.Impact(t.Context(), "wire/endpoints.go", 5, 10, 0)
	if err != nil {
		t.Fatal(err)
	}
	healthRep := rawHealth.(ImpactReport)
	if healthRep.Status != "located" || healthRep.Total != 1 || healthRep.Results[0].Operation != "GET /internal/health" {
		t.Fatalf("HealthPath impact: %+v", healthRep)
	}

	// 4. Same-package struct LocalReceipt (services/orders/types.go:4) -> resolves ONLY POST /internal/orders!
	rawLocal, err := project.Impact(t.Context(), "services/orders/types.go", 4, 10, 0)
	if err != nil {
		t.Fatal(err)
	}
	localRep := rawLocal.(ImpactReport)
	if localRep.Status != "located" || localRep.Total != 1 || localRep.Results[0].Operation != "POST /internal/orders" {
		t.Fatalf("LocalReceipt impact: %+v", localRep)
	}

	// 5. Unused exported struct, unexported struct, and unused const remain unresolved (zero false positives).
	for _, tc := range []struct {
		name string
		file string
		line int
	}{
		{"unused exported struct", "wire/spec.go", 9},
		{"unexported struct", "wire/spec.go", 13},
		{"unused const", "wire/endpoints.go", 6},
	} {
		raw, err := project.Impact(t.Context(), tc.file, tc.line, 10, 0)
		if err != nil {
			t.Fatal(err)
		}
		rep := raw.(ImpactReport)
		if rep.Status != "unresolved" || rep.Total != 0 {
			t.Errorf("%s (%s:%d): expected unresolved, got %+v", tc.name, tc.file, tc.line, rep)
		}
	}

	// 6. Preflight on wire/spec.go:4 after renaming JSON key correlates the Go wire diff finding.
	p.write("wire/spec.go", strings.Replace(`package wire

type OrderSpec struct {
	ID     string `+"`json:\"id\"`"+`
	Amount int64  `+"`json:\"amount\"`"+`
}

type UnusedSpec struct {
	Note string `+"`json:\"note\"`"+`
}

type internalOnly struct {
	Flag bool `+"`json:\"flag\"`"+`
}
`, `json:"amount"`, `json:"total_cents"`, 1))

	pre := runPreflight(t, project, mcp.PreflightRequest{File: "wire/spec.go", Line: 5})
	if pre.Impact == nil || pre.Impact.Status != "located" || pre.Impact.Total != 1 {
		t.Fatalf("preflight impact on wire/spec.go: %+v", pre.Impact)
	}
	if pre.MatchedReview == nil || pre.MatchedReview.MatchedTotal == 0 {
		t.Fatalf("expected preflight to correlate Go wire finding on OrderSpec, got %+v", pre.MatchedReview)
	}
}

func TestImpactWirePackageStarvationTransitiveStructsAndRouteConst(t *testing.T) {
	p := newRangeFixture(t)
	p.write("go.mod", "module example.test/mono\ngo 1.24\n")
	p.write("compose.yaml", `services:
  aaa:
    build: ./aaa
  server:
    build: ./zzz/server
  client:
    build: ./zzz/client
`)
	// >300 dummy .go files in alphabetically earlier package aaa/ to prove wireImpactMaxFiles starvation is fixed.
	p.write("aaa/handler.go", `package aaa

import "net/http"

func RegisterAAA(mux *http.ServeMux) {
	mux.HandleFunc("GET /aaa/ping", handlePing)
}

func handlePing(w http.ResponseWriter, r *http.Request) {
	var _ Dummy001
	w.WriteHeader(http.StatusOK)
}
`)
	for i := 1; i <= 310; i++ {
		p.write(fmt.Sprintf("aaa/d%03d.go", i), fmt.Sprintf("package aaa\n\ntype Dummy%03d struct {\n\tValue string\n}\n", i))
	}

	// Target wire package sorted AFTER aaa/ with transitive struct fields (embedded + slice + nested pointer) and route const.
	p.write("zzz/wire/inner.go", `package wire

type EmbeddedHeader struct {
	TraceID string `+"`json:\"trace_id\"`"+`
}

type LeafMeta struct {
	Tag string `+"`json:\"tag\"`"+`
}

type LineItem struct {
	SKU  string    `+"`json:\"sku\"`"+`
	Meta *LeafMeta `+"`json:\"meta\"`"+`
}

type UnrelatedWireType struct {
	Note string `+"`json:\"note\"`"+`
}
`)
	p.write("zzz/wire/envelope.go", `package wire

type BatchEnvelope struct {
	EmbeddedHeader
	Items []LineItem `+"`json:\"items\"`"+`
}
`)
	p.write("zzz/wire/paths.go", `package wire

const (
	SpecPath   = "/v1/batches"
	UnusedPath = "/v1/unused"
)
`)
	p.write("zzz/server/handler.go", `package server

import (
	"encoding/json"
	"net/http"

	"example.test/mono/zzz/wire"
)

func RegisterRoutes(mux *http.ServeMux) {
	mux.HandleFunc("POST "+wire.SpecPath, handleBatch)
}

func handleBatch(w http.ResponseWriter, r *http.Request) {
	var env wire.BatchEnvelope
	_ = json.NewDecoder(r.Body).Decode(&env)
	w.WriteHeader(http.StatusAccepted)
}
`)
	p.write("zzz/client/client.go", `package client

import (
	"bytes"
	"encoding/json"
	"net/http"

	"example.test/mono/zzz/wire"
)

func SendBatch(env wire.BatchEnvelope) error {
	body, _ := json.Marshal(env)
	_, err := http.Post("http://server"+wire.SpecPath, "application/json", bytes.NewReader(body))
	return err
}
`)
	p.save()

	project, err := NewProject(t.Context(), p.dir, "HEAD", "", false, false)
	if err != nil {
		t.Fatal(err)
	}

	cases := []struct {
		name     string
		file     string
		line     int
		wantKind string
	}{
		{"direct outer struct", "zzz/wire/envelope.go", 5, "wire_type"},
		{"embedded struct (depth 1)", "zzz/wire/inner.go", 4, "wire_type"},
		{"slice field struct (depth 1)", "zzz/wire/inner.go", 12, "wire_type"},
		{"nested pointer struct (depth 2)", "zzz/wire/inner.go", 8, "wire_type"},
		{"route path constant", "zzz/wire/paths.go", 4, "wire_const"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			raw, err := project.Impact(t.Context(), tc.file, tc.line, 10, 0)
			if err != nil {
				t.Fatal(err)
			}
			rep := raw.(ImpactReport)
			if rep.Status != "located" || rep.Total != 1 {
				t.Fatalf("%s (%s:%d): status=%s total=%d results=%+v", tc.name, tc.file, tc.line, rep.Status, rep.Total, rep.Results)
			}
			hit := rep.Results[0]
			if hit.Service != "server" || hit.Operation != "POST /v1/batches" {
				t.Fatalf("%s: unexpected op %+v", tc.name, hit)
			}
			if !slices.Equal(hit.MatchedBy, []string{tc.wantKind}) {
				t.Errorf("%s: MatchedBy=%v want [%s]", tc.name, hit.MatchedBy, tc.wantKind)
			}
			if len(hit.Calls) != 1 || hit.Calls[0].Consumer != "client" {
				t.Errorf("%s: expected client caller, got %+v", tc.name, hit.Calls)
			}
		})
	}

	// Unrelated struct & unused const stay unresolved.
	for _, tc := range []struct {
		file string
		line int
	}{
		{"zzz/wire/inner.go", 17},
		{"zzz/wire/paths.go", 5},
	} {
		raw, err := project.Impact(t.Context(), tc.file, tc.line, 10, 0)
		if err != nil {
			t.Fatal(err)
		}
		rep := raw.(ImpactReport)
		if rep.Status != "unresolved" || rep.Total != 0 {
			t.Fatalf("expected unresolved for %s:%d, got %+v", tc.file, tc.line, rep)
		}
	}

	// Direct test of indexGoWireDefsForFile with >300 unrelated route files in aaa/ proves
	// target-dir-first + ImportsOnly fast-path finds zzz/wire without alphabetical starvation.
	memFS := fstest.MapFS{
		"go.mod": {Data: []byte("module example.test/big\ngo 1.24\n")},
		"zzz/wire/types.go": {Data: []byte("package wire\n\ntype Inner struct {\n\tFoo string\n}\n\ntype Outer struct {\n\tInner Inner\n}\n")},
		"zzz/wire/paths.go": {Data: []byte("package wire\n\nconst SpecPath = \"/v1/spec\"\n")},
		"zzz/server/handler.go": {Data: []byte(`package server

import (
	"net/http"
	"example.test/big/zzz/wire"
)

func Register(mux *http.ServeMux) {
	mux.HandleFunc("GET "+wire.SpecPath, handleSpec)
}

func handleSpec(w http.ResponseWriter, r *http.Request) {
	var _ wire.Outer
}
`)},
	}
	hits := map[reviewOperation]*ImpactHit{
		{service: "server", key: "GET /v1/spec"}: {
			Service:   "server",
			Operation: "GET /v1/spec",
			Registrations: []ImpactRegistration{
				{Location: "zzz/server/handler.go:9"},
			},
		},
	}
	for i := 1; i <= 320; i++ {
		f := fmt.Sprintf("aaa/h%03d.go", i)
		memFS[f] = &fstest.MapFile{Data: []byte(fmt.Sprintf("package aaa\nimport \"net/http\"\nfunc R%03d(m *http.ServeMux) { m.HandleFunc(\"GET /a/%d\", nil) }\n", i, i))}
		op := reviewOperation{service: "aaa", key: fmt.Sprintf("GET /a/%d", i)}
		hits[op] = &ImpactHit{
			Service:       "aaa",
			Operation:     op.key,
			Registrations: []ImpactRegistration{{Location: f + ":3"}},
		}
	}
	defs := indexGoWireDefsForFile(memFS, hits, "zzz/wire/paths.go")
	if len(defs["zzz/wire/paths.go"]) == 0 || defs["zzz/wire/paths.go"][0].Kind != "wire_const" {
		t.Fatalf("expected wire_const hit for zzz/wire/paths.go via targeted ImportsOnly scan, got %+v", defs)
	}
}

func TestImpactWireGoWorkflowInputOutputAndHandlerBody(t *testing.T) {
	p := newRangeFixture(t)
	p.write("go.mod", "module example.test/workflows\ngo 1.24\n")
	p.write("compose.yaml", `services:
  storage-worker:
    build: ./services/storage-worker
  storage-api:
    build: ./services/storage-api
`)
	// Generic DBOS wrapper in a sibling package (registration file does NOT import dbos directly).
	p.write("pkg/wfreg/register.go", `package wfreg

import "github.com/dbos-inc/dbos-transact-golang/dbos"

type Context = dbos.DBOSContext

func RegisterWorkflow[P, R any](ctx Context, name string, fn dbos.Workflow[P, R]) {
	dbos.RegisterWorkflow(ctx, fn, dbos.WithWorkflowName(name))
}
`)
	// Sibling constants file
	p.write("services/storage-worker/names.go", `package worker

const (
	WorkflowResize = "resize_storage"
	WorkflowBackup = "backup_storage"
	WorkflowUnused = "prune_storage"
)
`)
	// Workflow input/output structs + transitive nested struct + unrelated sibling workflow structs + worker receiver struct.
	p.write("services/storage-worker/types.go", `package worker

type ResizeQuota struct {
	MaxIOPS int `+"`json:\"max_iops\"`"+`
}

type ResizeInput struct {
	ClusterID string      `+"`json:\"cluster_id\"`"+`
	SizeGB    int         `+"`json:\"size_gb\"`"+`
	Quota     ResizeQuota `+"`json:\"quota\"`"+`
}

type ResizeOutput struct {
	OperationID string `+"`json:\"operation_id\"`"+`
}

type BackupInput struct {
	ClusterID string `+"`json:\"cluster_id\"`"+`
}

type BackupOutput struct {
	SnapshotID string `+"`json:\"snapshot_id\"`"+`
}

type PruneInput struct {
	ClusterID string `+"`json:\"cluster_id\"`"+`
}

type PruneOutput struct {
	Deleted int `+"`json:\"deleted\"`"+`
}

type Worker struct {
	DefaultPrune PruneInput
}
`)
	// Workflow handler implementations in a sibling file (package function + receiver method).
	p.write("services/storage-worker/handlers.go", `package worker

import "example.test/workflows/pkg/wfreg"

func resizeStorage(ctx wfreg.Context, req ResizeInput) (ResizeOutput, error) {
	_ = req.Quota.MaxIOPS
	return ResizeOutput{OperationID: req.ClusterID}, nil
}

func (w *Worker) backupStorage(ctx wfreg.Context, req BackupInput) (BackupOutput, error) {
	return BackupOutput{SnapshotID: req.ClusterID}, nil
}

func pruneStorage(ctx wfreg.Context, req PruneInput) (PruneOutput, error) {
	return PruneOutput{Deleted: 1}, nil
}
`)
	// Workflow registrations using both generic wrapper (no direct dbos import) and direct dbos.RegisterWorkflow.
	p.write("services/storage-worker/register.go", `package worker

import (
	"github.com/dbos-inc/dbos-transact-golang/dbos"

	"example.test/workflows/pkg/wfreg"
)

func Register(ctx wfreg.Context, w *Worker) {
	wfreg.RegisterWorkflow[ResizeInput, ResizeOutput](ctx, WorkflowResize, resizeStorage)
	dbos.RegisterWorkflow(ctx, w.backupStorage, dbos.WithWorkflowName(WorkflowBackup))
	wfreg.RegisterWorkflow(ctx, WorkflowUnused, pruneStorage)
}
`)
	// Cross-service caller enqueuing resize_storage and backup_storage (NOT prune_storage).
	p.write("services/storage-api/client.go", `package api

import "github.com/dbos-inc/dbos-transact-golang/dbos"

func EnqueueAll(ctx dbos.DBOSContext) {
	q := dbos.NewWorkflowQueue(ctx, "storage-q")
	_, _ = dbos.Enqueue[string](ctx, q, "resize_storage", "c-1")
	_, _ = dbos.Enqueue[string](ctx, q, "backup_storage", "c-1")
}
`)
	p.save()

	project, err := NewProject(t.Context(), p.dir, "HEAD", "", false, false)
	if err != nil {
		t.Fatal(err)
	}

	// (a) Interior body lines of Go DBOS workflow functions (generic wrapper + direct dbos.RegisterWorkflow method).
	bodyCases := []struct {
		name   string
		line   int
		wantOp string
	}{
		{"generic wrapper func body", 6, "WORKFLOW resize_storage"},
		{"direct dbos method body", 11, "WORKFLOW backup_storage"},
	}
	for _, tc := range bodyCases {
		t.Run(tc.name, func(t *testing.T) {
			raw, err := project.Impact(t.Context(), "services/storage-worker/handlers.go", tc.line, 10, 0)
			if err != nil {
				t.Fatal(err)
			}
			rep := raw.(ImpactReport)
			if rep.Status != "located" || rep.Total != 1 {
				t.Fatalf("%s: status=%s total=%d results=%+v", tc.name, rep.Status, rep.Total, rep.Results)
			}
			hit := rep.Results[0]
			if hit.Service != "storage-worker" || hit.Operation != tc.wantOp {
				t.Fatalf("%s: unexpected hit %+v", tc.name, hit)
			}
			if !slices.Contains(hit.MatchedBy, "handler") {
				t.Errorf("%s: expected MatchedBy=[handler], got %v", tc.name, hit.MatchedBy)
			}
			if len(hit.Calls) != 1 || hit.Calls[0].Consumer != "storage-api" {
				t.Errorf("%s: expected storage-api caller, got %+v", tc.name, hit.Calls)
			}
		})
	}

	// (b) Editing fields inside workflow input/output Go structs (including transitive nested struct).
	structCases := []struct {
		name   string
		line   int
		wantOp string
	}{
		{"ResizeInput field", 9, "WORKFLOW resize_storage"},
		{"ResizeQuota transitive field", 4, "WORKFLOW resize_storage"},
		{"ResizeOutput field", 14, "WORKFLOW resize_storage"},
		{"BackupInput field", 18, "WORKFLOW backup_storage"},
		{"BackupOutput field", 22, "WORKFLOW backup_storage"},
	}
	for _, tc := range structCases {
		t.Run(tc.name, func(t *testing.T) {
			raw, err := project.Impact(t.Context(), "services/storage-worker/types.go", tc.line, 10, 0)
			if err != nil {
				t.Fatal(err)
			}
			rep := raw.(ImpactReport)
			if rep.Status != "located" || rep.Total != 1 {
				t.Fatalf("%s (line %d): status=%s total=%d results=%+v", tc.name, tc.line, rep.Status, rep.Total, rep.Results)
			}
			hit := rep.Results[0]
			if hit.Service != "storage-worker" || hit.Operation != tc.wantOp {
				t.Fatalf("%s: unexpected hit %+v", tc.name, hit)
			}
			if !slices.Equal(hit.MatchedBy, []string{"wire_type"}) {
				t.Errorf("%s: expected MatchedBy=[wire_type], got %v", tc.name, hit.MatchedBy)
			}
			if len(hit.Calls) != 1 || hit.Calls[0].Consumer != "storage-api" {
				t.Errorf("%s: expected storage-api caller, got %+v", tc.name, hit.Calls)
			}
		})
	}

	// (c) Unaffected sibling workflow PruneInput MUST ONLY match WORKFLOW prune_storage (NOT backup_storage via Worker receiver!) and have 0 callers.
	rawPrune, err := project.Impact(t.Context(), "services/storage-worker/types.go", 26, 10, 0)
	if err != nil {
		t.Fatal(err)
	}
	pruneRep := rawPrune.(ImpactReport)
	if pruneRep.Status != "located" || pruneRep.Total != 1 || pruneRep.Results[0].Operation != "WORKFLOW prune_storage" {
		t.Fatalf("expected PruneInput to match ONLY WORKFLOW prune_storage, got %+v", pruneRep)
	}
	if len(pruneRep.Results[0].Calls) != 0 {
		t.Fatalf("unaffected workflow prune_storage should have 0 callers, got %+v", pruneRep.Results[0].Calls)
	}

	// Editing the method receiver struct Worker must NOT falsely trigger backup_storage.
	rawWorker, err := project.Impact(t.Context(), "services/storage-worker/types.go", 34, 10, 0)
	if err != nil {
		t.Fatal(err)
	}
	workerRep := rawWorker.(ImpactReport)
	if workerRep.Status != "unresolved" || workerRep.Total != 0 {
		t.Fatalf("expected Worker receiver struct to stay unresolved, got %+v", workerRep)
	}
}
