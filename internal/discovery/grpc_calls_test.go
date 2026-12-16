package discovery

import (
	"fmt"
	"slices"
	"testing"
)

func TestGRPCScopedCallers(t *testing.T) {
	for _, tc := range []struct {
		name, ext, src string
		want           []string
	}{
		{"Go declarations and closures", ".go", `package app
type Gateway struct { ledger pb.LedgerClient }
func (g *Gateway) read(c pb.LedgerClient, items []Cache) {
    for _, c := range items { c.List() }
    func(c Cache, g *Local) { c.List(); g.ledger.Archive() }(cache, local)
    if c := cache; ready { c.List() }
    func() { c.Read(ctx, req); g.ledger.Read(ctx, req) }()
    func(c pb.ReportClient) { c.List(ctx, req) }(report)
    c.Archive(ctx, req)
}`, []string{"Ledger/Read:7", "Ledger/Read:7", "Report/List:8", "Ledger/Archive:9"}},
		{"Go local clients", ".go", `package app
func run() {
    c := pb.NewLedgerClient(conn)
    { c := pb.NewReportClient(conn); c.List(ctx, req) }
    c.Read(ctx, req)
    c = other
    c.Archive(ctx, req)
}`, []string{"Report/List:4", "Ledger/Read:5"}},
		{"JS functions and blocks", ".js", `const c = new LedgerClient(conn);
function find(c) { c.list(); }
function outer() {
    function nested(c) { c.list(); }
    c.read();
}
{ const c = new ReportClient(conn); c.list(); }
{ let c; c.archive(); }
c.archive();`, []string{"Ledger/read:5", "Report/list:7", "Ledger/archive:9"}},
		{"TS callbacks", ".ts", `const c = new LedgerClient(conn);
const shadow = (c: Cache) => { c.list(); };
const byID = (c: Cache) => c.list()
c.read()
rows.map(c => c.list());
rows.map(c => log(c.archive(), "done"));
rows.map(row => c.list(row));
function run(c: Cache, ok: boolean): void { c.archive(); }
c.archive();`, []string{"Ledger/read:4", "Ledger/list:7", "Ledger/archive:9"}},
		{"JS module and function locals", ".js", `function one() {
    const c = new LedgerClient(conn);
    return c.read();
}
function other(c) { c.list(); }
function two() {
    const c = new ReportClient(conn);
    c.list();
}`, []string{"Ledger/read:3", "Report/list:8"}},
		{"JS reassignment and delayed initialization", ".js", `let c = new LedgerClient(conn);
if (flag) { c = localCache; }
c.list();
let reader;
reader = new LedgerClient(conn);
reader.read();`, []string{"Ledger/read:6"}},
		{"Python lambda and outer binding", ".py", `stub = pb.LedgerStub(conn)
rows = map(lambda stub: stub.List(), items)
stub.Read(req)`, []string{"Ledger/Read:3"}},
		{"Python functions, closures and module globals", ".py", `def outer():
    def local(stub): stub.List()
    stub.Read(req)
def handle(
    payload,
    stub: LocalCache,
):
    stub.List()
def another():
    stub = pb.ReportStub(conn)
    stub.List(req)
stub = pb.LedgerStub(conn)
stub.Archive(req)`, []string{"Ledger/Read:3", "Report/List:11", "Ledger/Archive:13"}},
		{"Python floor division and mixed tab indentation", ".py", "stub = pb.LedgerStub(conn)\n" +
			"def run(total, page_size):\n" +
			"    if total:\n" +
			"\tpages = total // page_size; stub.Read(req)\n" +
			"    stub.Archive(req)\n", []string{"Ledger/Read:4", "Ledger/Archive:5"}},
		{"Java text blocks ignore embedded stubs", ".java", `class Client {
    LedgerBlockingStub ledger;
    String sample = """
        ReportBlockingStub fake;
        fake.list(req);
        ledger.archive(req);
    """;
    void run() {
        ledger.read(req);
    }
}`, []string{"Ledger/read:9"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var got []string
			record := func(service, method string, line int) {
				got = append(got, fmt.Sprintf("%s/%s:%d", service, method, line))
			}
			if tc.ext == ".go" {
				grpcGoCalls("app.go", tc.src, record)
			} else {
				grpcStubCalls(tc.ext, tc.src, record)
			}
			if !slices.Equal(got, tc.want) {
				t.Fatalf("got %v, want %v", got, tc.want)
			}
		})
	}
}
