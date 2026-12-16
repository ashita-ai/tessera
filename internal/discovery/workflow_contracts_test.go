package discovery_test

import (
	"path/filepath"
	"slices"
	"testing"

	"github.com/ashita-ai/tessera/internal/discovery"
	"github.com/ashita-ai/tessera/internal/domain"
	"github.com/ashita-ai/tessera/internal/localreview"
)

func TestWorkflowContractsTemporalCrossServiceGoTSPython(t *testing.T) {
	root := t.TempDir()

	// 1. Go Temporal worker + Go Temporal starter
	mustWriteFile(t, filepath.Join(root, "services/order-worker/go.mod"), "module example.org/order-worker\n\ngo 1.24\n")
	mustWriteFile(t, filepath.Join(root, "services/order-worker/main.go"), `package main

import (
	"go.temporal.io/sdk/client"
	"go.temporal.io/sdk/worker"
	"go.temporal.io/sdk/workflow"
)

const TaskQueue = "orders-queue"

func OrderWorkflow(ctx workflow.Context, id string) error {
	return workflow.ExecuteActivity(ctx, ChargeCard, id).Get(ctx, nil)
}

func ChargeCard(id string) error { return nil }

func main() {
	var c client.Client
	w := worker.New(c, TaskQueue, worker.Options{})
	w.RegisterWorkflow(OrderWorkflow)
	w.RegisterActivity(ChargeCard)
}
`)

	mustWriteFile(t, filepath.Join(root, "services/order-api/go.mod"), "module example.org/order-api\n\ngo 1.24\n")
	mustWriteFile(t, filepath.Join(root, "services/order-api/main.go"), `package main

import (
	"context"
	"go.temporal.io/sdk/client"
)

func main() {}

func startOrder(c client.Client) {
	_, _ = c.ExecuteWorkflow(context.Background(), client.StartWorkflowOptions{
		ID:        "order-1",
		TaskQueue: "orders-queue",
	}, "OrderWorkflow", "123")
}
`)

	// 2. TypeScript Temporal worker + starter
	mustWriteFile(t, filepath.Join(root, "services/billing-worker/package.json"), `{"name":"billing-worker","scripts":{"start":"node worker.ts"},"dependencies":{"@temporalio/worker":"^1.10.0","@temporalio/workflow":"^1.10.0","typescript":"^5.0.0"}}`)
	mustWriteFile(t, filepath.Join(root, "services/billing-worker/worker.ts"), `import { Worker } from "@temporalio/worker";
import { sendInvoice } from "./activities";

async function run() {
  const worker = await Worker.create({
    taskQueue: "billing-tq",
    workflowsPath: "./workflows",
    activities: { sendInvoice },
  });
  await worker.run();
}
`)
	mustWriteFile(t, filepath.Join(root, "services/billing-worker/workflows.ts"), `import { proxyActivities } from "@temporalio/workflow";

const { sendInvoice } = proxyActivities({ startToCloseTimeout: "1m" });

export async function invoiceWorkflow(orderId: string): Promise<void> {
  await sendInvoice(orderId);
}
`)

	mustWriteFile(t, filepath.Join(root, "services/billing-api/package.json"), `{"name":"billing-api","scripts":{"start":"node client.ts"},"dependencies":{"@temporalio/client":"^1.10.0","typescript":"^5.0.0"}}`)
	mustWriteFile(t, filepath.Join(root, "services/billing-api/client.ts"), `import { Client } from "@temporalio/client";

export async function trigger(client: Client) {
  await client.workflow.start("invoiceWorkflow", {
    taskQueue: "billing-tq",
    workflowId: "inv-1",
  });
}
`)

	// 3. Python Temporal worker + starter
	mustWriteFile(t, filepath.Join(root, "services/shipping-worker/requirements.txt"), "temporalio\n")
	mustWriteFile(t, filepath.Join(root, "services/shipping-worker/workflows.py"), `from temporalio import workflow, activity

@activity.defn
async def book_carrier(order_id: str) -> str:
    return order_id

@workflow.defn
class ShipmentWorkflow:
    @workflow.run
    async def run(self, order_id: str) -> str:
        return await workflow.execute_activity(book_carrier, order_id)
`)
	mustWriteFile(t, filepath.Join(root, "services/shipping-worker/worker.py"), `from temporalio.worker import Worker
from workflows import ShipmentWorkflow, book_carrier

if __name__ == "__main__":
    w = Worker(client, task_queue="shipping-tq", workflows=[ShipmentWorkflow], activities=[book_carrier])
`)

	mustWriteFile(t, filepath.Join(root, "services/shipping-api/requirements.txt"), "temporalio\n")
	mustWriteFile(t, filepath.Join(root, "services/shipping-api/starter.py"), `from temporalio.client import Client

if __name__ == "__main__":
    client.execute_workflow(ShipmentWorkflow.run, "ord-1", id="ship-1", task_queue="shipping-tq")
`)

	res, err := discovery.AutoDetect(root, nil)
	if err != nil {
		t.Fatal(err)
	}

	wantDeps := []struct{ consumer, producer, op string }{
		{"order-api", "order-worker", "WORKFLOW OrderWorkflow"},
		{"billing-api", "billing-worker", "WORKFLOW invoiceWorkflow"},
		{"shipping-api", "shipping-worker", "WORKFLOW ShipmentWorkflow"},
	}
	for _, w := range wantDeps {
		found := false
		for _, d := range res.Dependencies {
			if d.Source == "code:workflow" && d.Consumer == w.consumer && d.Producer == w.producer && d.OperationKey == w.op {
				found = true
			}
		}
		if !found {
			t.Fatalf("missing workflow dependency %+v in %+v", w, res.Dependencies)
		}
	}

	// Verify Python @workflow.defn registration points to workflows.py (for span & impact tracing).
	if loc := res.RouteLocations["shipping-worker"]["WORKFLOW ShipmentWorkflow"]; loc != "services/shipping-worker/workflows.py:7" {
		t.Fatalf("expected ShipmentWorkflow location services/shipping-worker/workflows.py:7, got %q", loc)
	}
}

func TestWorkflowContractsSingleRepoSplitEntrypointAndImpactResolution(t *testing.T) {
	root := t.TempDir()

	// Single Go service with split starter/main.go and worker/main.go + workflow.go
	mustWriteFile(t, filepath.Join(root, "go.mod"), "module example.org/payments-app\n\ngo 1.24\n")
	mustWriteFile(t, filepath.Join(root, "main.go"), "package main\nfunc main() {}\n")
	mustWriteFile(t, filepath.Join(root, "worker/workflow.go"), `package worker

import "go.temporal.io/sdk/workflow"

func RefundWorkflow(ctx workflow.Context, paymentID string) error {
	return nil
}
`)
	mustWriteFile(t, filepath.Join(root, "worker/main.go"), `package worker

import (
	"go.temporal.io/sdk/client"
	"go.temporal.io/sdk/worker"
)

func RunWorker(c client.Client) {
	w := worker.New(c, "refunds-tq", worker.Options{})
	w.RegisterWorkflow(RefundWorkflow)
}
`)
	mustWriteFile(t, filepath.Join(root, "starter/main.go"), `package starter

import (
	"context"
	"go.temporal.io/sdk/client"
)

func StartRefund(c client.Client, id string) {
	_, _ = c.ExecuteWorkflow(context.Background(), client.StartWorkflowOptions{
		ID:        "refund-1",
		TaskQueue: "refunds-tq",
	}, "RefundWorkflow", id)
}
`)

	res, err := discovery.AutoDetect(root, nil)
	if err != nil {
		t.Fatal(err)
	}

	// No self-loop edge in Dependencies!
	for _, d := range res.Dependencies {
		if d.Consumer == d.Producer {
			t.Fatalf("unexpected self-loop dependency in single-repo split-entrypoint: %+v", d)
		}
	}

	// Worker registration MUST be recorded in RouteLocations.
	if loc := res.RouteLocations["payments-app"]["WORKFLOW RefundWorkflow"]; loc != "worker/main.go:10" {
		t.Fatalf("expected worker/main.go:10 registration, got %+v", res.RouteLocations)
	}

	// Caller evidence MUST be preserved in SourceCalls().
	hasCaller := false
	for _, sc := range res.SourceCalls() {
		if sc.Source == "code:workflow" && sc.OperationKey == "WORKFLOW RefundWorkflow" && sc.Evidence == "starter/main.go:9" {
			hasCaller = true
		}
	}
	if !hasCaller {
		t.Fatalf("expected starter/main.go:9 in SourceCalls(), got %+v", res.SourceCalls())
	}

	// Verify tessera_impact resolves BOTH the workflow handler body AND the starter call line!
	proj, err := localreview.NewProject(t.Context(), root, "", "", false, false)
	if err != nil {
		t.Fatal(err)
	}

	// 1. Impact on handler body inside worker/workflow.go (line 6 inside RefundWorkflow)
	rawHandlerImpact, err := proj.Impact(t.Context(), "worker/workflow.go", 6, 5, 0)
	if err != nil {
		t.Fatal(err)
	}
	handlerImpact := rawHandlerImpact.(localreview.ImpactReport)
	if handlerImpact.Status != "located" || len(handlerImpact.Results) != 1 {
		t.Fatalf("expected located impact on worker/workflow.go:6, got %+v", handlerImpact)
	}
	hit := handlerImpact.Results[0]
	if hit.Operation != "WORKFLOW RefundWorkflow" || !slices.Contains(hit.MatchedBy, "handler") {
		t.Fatalf("expected handler match for WORKFLOW RefundWorkflow, got %+v", hit)
	}
	if len(hit.Calls) != 1 || hit.Calls[0].Location != "starter/main.go:9" {
		t.Fatalf("expected starter/main.go:9 in impact call_sites, got %+v", hit.Calls)
	}

	// 2. Impact on starter call line in starter/main.go:9
	rawStarterImpact, err := proj.Impact(t.Context(), "starter/main.go", 9, 5, 0)
	if err != nil {
		t.Fatal(err)
	}
	starterImpact := rawStarterImpact.(localreview.ImpactReport)
	if starterImpact.Status != "located" || len(starterImpact.Results) != 1 {
		t.Fatalf("expected located impact on starter/main.go:9, got %+v", starterImpact)
	}
	if !slices.Contains(starterImpact.Results[0].MatchedBy, "caller") || len(starterImpact.Results[0].Registrations) != 1 {
		t.Fatalf("expected caller match with registration for starter/main.go:9, got %+v", starterImpact.Results[0])
	}
}

func TestWorkflowContractsDBOSGoTSPythonJava(t *testing.T) {
	root := t.TempDir()

	// Go DBOS worker + starter
	mustWriteFile(t, filepath.Join(root, "services/go-worker/go.mod"), "module example.org/go-worker\n\ngo 1.24\n")
	mustWriteFile(t, filepath.Join(root, "services/go-worker/main.go"), `package main

import "github.com/dbos-inc/dbos-transact-golang/dbos"

func ProcessOrder(ctx dbos.DBOSContext, id string) (string, error) { return id, nil }

func main() {
	var ctx dbos.DBOSContext
	dbos.RegisterWorkflow(ctx, ProcessOrder, dbos.WithWorkflowName("process_order"))
}
`)
	mustWriteFile(t, filepath.Join(root, "services/go-api/go.mod"), "module example.org/go-api\n\ngo 1.24\n")
	mustWriteFile(t, filepath.Join(root, "services/go-api/main.go"), `package main

import "github.com/dbos-inc/dbos-transact-golang/dbos"

func main() {
	var ctx dbos.DBOSContext
	q := dbos.NewWorkflowQueue(ctx, "order-q")
	_, _ = dbos.Enqueue(ctx, q, "process_order", "ord-42")
}
`)

	// TypeScript DBOS worker + client
	mustWriteFile(t, filepath.Join(root, "services/ts-worker/package.json"), `{"name":"ts-worker","scripts":{"start":"node worker.ts"},"dependencies":{"@dbos-inc/dbos-sdk":"^2.0.0","typescript":"^5.0.0"}}`)
	mustWriteFile(t, filepath.Join(root, "services/ts-worker/worker.ts"), `import { DBOS, WorkflowQueue } from "@dbos-inc/dbos-sdk";

const q = new WorkflowQueue("emails-q");
async function sendReceipt(id: string) { return id; }
DBOS.registerWorkflow(sendReceipt, { name: "send_receipt" });
`)
	mustWriteFile(t, filepath.Join(root, "services/ts-api/package.json"), `{"name":"ts-api","scripts":{"start":"node api.ts"},"dependencies":{"@dbos-inc/dbos-client":"^2.0.0","typescript":"^5.0.0"}}`)
	mustWriteFile(t, filepath.Join(root, "services/ts-api/api.ts"), `import { DBOSClient } from "@dbos-inc/dbos-client";

export async function trigger(client: DBOSClient) {
  await client.enqueue({ queueName: "emails-q", workflowName: "send_receipt" });
}
`)

	// Python DBOS worker + client
	mustWriteFile(t, filepath.Join(root, "services/py-worker/requirements.txt"), "dbos\n")
	mustWriteFile(t, filepath.Join(root, "services/py-worker/worker.py"), `from dbos import DBOS

@DBOS.workflow(name="sync_inventory")
def sync_inventory(sku: str):
    return sku

if __name__ == "__main__":
    DBOS.launch()
`)
	mustWriteFile(t, filepath.Join(root, "services/py-api/requirements.txt"), "dbos\n")
	mustWriteFile(t, filepath.Join(root, "services/py-api/api.py"), `from dbos import DBOSClient

if __name__ == "__main__":
    client = DBOSClient("postgres://localhost/db")
    client.enqueue({"queue_name": "inv-q", "workflow_name": "sync_inventory"})
`)

	// Java DBOS worker + client
	mustWriteFile(t, filepath.Join(root, "services/java-worker/Dockerfile"), "FROM eclipse-temurin:21\n")
	mustWriteFile(t, filepath.Join(root, "services/java-worker/src/main/java/LedgerWorkflow.java"), `import dev.dbos.transact.workflow.Workflow;

public class LedgerWorkflow {
    @Workflow(name = "post_journal")
    public void postJournal(String id) {}
}
`)
	mustWriteFile(t, filepath.Join(root, "services/java-api/Dockerfile"), "FROM eclipse-temurin:21\n")
	mustWriteFile(t, filepath.Join(root, "services/java-api/src/main/java/LedgerStarter.java"), `import dev.dbos.transact.DBOSClient;
import dev.dbos.transact.DBOSClient.EnqueueOptions;

public class LedgerStarter {
    public void run(DBOSClient client) {
        client.enqueue(new EnqueueOptions("post_journal", "ledger-q"), new Object[]{"j-1"});
    }
}
`)

	res, err := discovery.AutoDetect(root, nil)
	if err != nil {
		t.Fatal(err)
	}

	want := []struct{ consumer, producer, op string }{
		{"go-api", "go-worker", "WORKFLOW process_order"},
		{"ts-api", "ts-worker", "WORKFLOW send_receipt"},
		{"py-api", "py-worker", "WORKFLOW sync_inventory"},
		{"java-api", "java-worker", "WORKFLOW post_journal"},
	}
	for _, w := range want {
		found := false
		for _, d := range res.Dependencies {
			if d.Source == "code:workflow" && d.Consumer == w.consumer && d.Producer == w.producer && d.OperationKey == w.op {
				found = true
			}
		}
		if !found {
			t.Fatalf("missing DBOS workflow dependency %+v in %+v", w, res.Dependencies)
		}
	}
}

func TestWorkflowContractsCrossRepoRelinkOrderIndependent(t *testing.T) {
	for _, tc := range []struct {
		name        string
		callerFirst bool
	}{
		{name: "caller first then worker", callerFirst: true},
		{name: "worker first then caller", callerFirst: false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := t.Context()
			st, _, syncer, _ := setupDiscoveryTest(t)

			root := t.TempDir()
			workerRepo := filepath.Join(root, "invoice-worker")
			callerRepo := filepath.Join(root, "invoice-api")

			mustWriteFile(t, filepath.Join(workerRepo, "go.mod"), "module example.org/invoice-worker\n\ngo 1.24\n")
			mustWriteFile(t, filepath.Join(workerRepo, "main.go"), `package main

import (
	"go.temporal.io/sdk/client"
	"go.temporal.io/sdk/worker"
	"go.temporal.io/sdk/workflow"
)

func GenerateInvoice(ctx workflow.Context, id string) error { return nil }

func main() {
	var c client.Client
	w := worker.New(c, "invoices-tq", worker.Options{})
	w.RegisterWorkflow(GenerateInvoice)
}
`)

			mustWriteFile(t, filepath.Join(callerRepo, "go.mod"), "module example.org/invoice-api\n\ngo 1.24\n")
			mustWriteFile(t, filepath.Join(callerRepo, "main.go"), `package main

import (
	"context"
	"go.temporal.io/sdk/client"
)

func main() {}

func Trigger(c client.Client) {
	_, _ = c.ExecuteWorkflow(context.Background(), client.StartWorkflowOptions{
		ID:        "inv-1",
		TaskQueue: "invoices-tq",
	}, "GenerateInvoice", "42")
}
`)

			dirs := []string{workerRepo, callerRepo}
			if tc.callerFirst {
				dirs = []string{callerRepo, workerRepo}
			}
			for _, dir := range dirs {
				if _, err := syncer.ScanAndImportDir(ctx, dir, "", true); err != nil {
					t.Fatalf("import %s: %v", dir, err)
				}
			}

			wSvc, err := st.GetServiceByName(ctx, "invoice-worker", "production")
			if err != nil {
				t.Fatal(err)
			}
			cSvc, err := st.GetServiceByName(ctx, "invoice-api", "production")
			if err != nil {
				t.Fatal(err)
			}
			deps, err := st.ListDependencies(ctx, cSvc.ID, wSvc.ID)
			if err != nil {
				t.Fatal(err)
			}
			found := false
			for _, d := range deps {
				if d.Source == domain.SourceStatic && d.OperationKey == "WORKFLOW GenerateInvoice" && d.CallSite == "main.go:11" {
					found = true
				}
			}
			if !found {
				t.Fatalf("expected relinked workflow edge invoice-api -> invoice-worker WORKFLOW GenerateInvoice, got %+v", deps)
			}
		})
	}
}

func TestWorkflowContractsCrossServiceFanOutSuppression(t *testing.T) {
	root := t.TempDir()

	// Service A defines AND calls generic unqueued ExampleWorkflow locally (split files).
	mustWriteFile(t, filepath.Join(root, "services/sample-a/go.mod"), "module example.org/sample-a\n\ngo 1.24\n")
	mustWriteFile(t, filepath.Join(root, "services/sample-a/worker.go"), `package main

import (
	"go.temporal.io/sdk/client"
	"go.temporal.io/sdk/worker"
	"go.temporal.io/sdk/workflow"
)

func ExampleWorkflow(ctx workflow.Context) error { return nil }

func runWorker(c client.Client) {
	w := worker.New(c, "sample-a-tq", worker.Options{})
	w.RegisterWorkflow(ExampleWorkflow)
}
`)
	mustWriteFile(t, filepath.Join(root, "services/sample-a/main.go"), `package main

import (
	"context"
	"go.temporal.io/sdk/client"
)

func main() {
	var c client.Client
	_, _ = c.ExecuteWorkflow(context.Background(), client.StartWorkflowOptions{ID: "a-1"}, "ExampleWorkflow")
}
`)

	// Service B also defines ExampleWorkflow on queue "sample-b-tq".
	mustWriteFile(t, filepath.Join(root, "services/sample-b/go.mod"), "module example.org/sample-b\n\ngo 1.24\n")
	mustWriteFile(t, filepath.Join(root, "services/sample-b/main.go"), `package main

import (
	"go.temporal.io/sdk/client"
	"go.temporal.io/sdk/worker"
	"go.temporal.io/sdk/workflow"
)

func ExampleWorkflow(ctx workflow.Context) error { return nil }

func main() {
	var c client.Client
	w := worker.New(c, "sample-b-tq", worker.Options{})
	w.RegisterWorkflow(ExampleWorkflow)
}
`)

	// Service C calls ExampleWorkflow with NO queue -> ambiguous across sample-a & sample-b -> must NOT emit cross-service edges!
	mustWriteFile(t, filepath.Join(root, "services/caller-ambig/go.mod"), "module example.org/caller-ambig\n\ngo 1.24\n")
	mustWriteFile(t, filepath.Join(root, "services/caller-ambig/main.go"), `package main

import (
	"context"
	"go.temporal.io/sdk/client"
)

func main() {
	var c client.Client
	_, _ = c.ExecuteWorkflow(context.Background(), client.StartWorkflowOptions{ID: "c-1"}, "ExampleWorkflow")
}
`)

	// Service D calls ExampleWorkflow WITH explicit matching queue "sample-b-tq" -> MUST bind to sample-b!
	mustWriteFile(t, filepath.Join(root, "services/caller-queued/go.mod"), "module example.org/caller-queued\n\ngo 1.24\n")
	mustWriteFile(t, filepath.Join(root, "services/caller-queued/main.go"), `package main

import (
	"context"
	"go.temporal.io/sdk/client"
)

func main() {
	var c client.Client
	_, _ = c.ExecuteWorkflow(context.Background(), client.StartWorkflowOptions{
		ID:        "d-1",
		TaskQueue: "sample-b-tq",
	}, "ExampleWorkflow")
}
`)

	res, err := discovery.AutoDetect(root, nil)
	if err != nil {
		t.Fatal(err)
	}

	var queuedBound bool
	for _, d := range res.Dependencies {
		if d.Source != "code:workflow" {
			continue
		}
		if d.Consumer == "sample-a" {
			t.Fatalf("service defining ExampleWorkflow locally must not fan out cross-service edge: %+v", d)
		}
		if d.Consumer == "caller-ambig" {
			t.Fatalf("ambiguous unqueued workflow call must not fan out to multiple producers: %+v", d)
		}
		if d.Consumer == "caller-queued" && d.Producer == "sample-b" && d.OperationKey == "WORKFLOW ExampleWorkflow" {
			queuedBound = true
		}
	}
	if !queuedBound {
		t.Fatalf("expected explicit queue match caller-queued -> sample-b WORKFLOW ExampleWorkflow, got %+v", res.Dependencies)
	}
}

func TestWorkflowContractsJavaDBOSIgnoresWorkflowClassName(t *testing.T) {
	root := t.TempDir()

	mustWriteFile(t, filepath.Join(root, "services/java-dbos/Dockerfile"), "FROM eclipse-temurin:21\n")
	mustWriteFile(t, filepath.Join(root, "services/java-dbos/src/main/java/InteropService.java"), `import dev.dbos.transact.workflow.Workflow;
import dev.dbos.transact.workflow.WorkflowClassName;

@WorkflowClassName("interop")
public class InteropService {
    @Workflow(name = "sync_ledger")
    public String syncLedger(String id) {
        return id;
    }

    @Workflow
    public void runCleanup() {}
}
`)

	res, err := discovery.AutoDetect(root, nil)
	if err != nil {
		t.Fatal(err)
	}

	routes := res.RouteLocations["java-dbos"]
	if _, bad := routes["WORKFLOW ClassName"]; bad {
		t.Fatalf("@WorkflowClassName must not emit bogus WORKFLOW ClassName, got %+v", routes)
	}
	if routes["WORKFLOW sync_ledger"] == "" {
		t.Fatalf("expected WORKFLOW sync_ledger, got %+v", routes)
	}
	if routes["WORKFLOW runCleanup"] == "" {
		t.Fatalf("expected WORKFLOW runCleanup, got %+v", routes)
	}
}

func TestWorkflowContractsGoDBOSWrapperAndSiblingConsts(t *testing.T) {
	root := t.TempDir()

	// Worker service with generic DBOS registration wrapper, sibling const file (no dbos import), and wrapper call.
	mustWriteFile(t, filepath.Join(root, "services/storage-worker/go.mod"), "module example.org/storage-worker\n\ngo 1.24\n")
	mustWriteFile(t, filepath.Join(root, "services/storage-worker/main.go"), "package main\nfunc main() {}\n")
	mustWriteFile(t, filepath.Join(root, "services/storage-worker/workflows/register.go"), `package workflows

import "github.com/dbos-inc/dbos-transact-golang/dbos"

func RegisterWorkflow[P, R any](ctx dbos.DBOSContext, name string, fn dbos.Workflow[P, R]) {
	dbos.RegisterWorkflow(ctx, fn, dbos.WithWorkflowName(name))
}
`)
	mustWriteFile(t, filepath.Join(root, "services/storage-worker/workflows/names.go"), `package workflows

const (
	StorageResizeWorkflowName = "resizeStorageVolumes"
	BackupWorkflowName        = "runSnapshotBackup"
)
`)
	mustWriteFile(t, filepath.Join(root, "services/storage-worker/workflows/storage.go"), `package workflows

import "github.com/dbos-inc/dbos-transact-golang/dbos"

func resizeVolumes(ctx dbos.DBOSContext, req string) (string, error) { return req, nil }
func runBackup(ctx dbos.DBOSContext, req string) (string, error)     { return req, nil }

func RegisterAll(ctx dbos.DBOSContext) {
	RegisterWorkflow(ctx, StorageResizeWorkflowName, resizeVolumes)
	dbos.RegisterWorkflow(ctx, runBackup, dbos.WithWorkflowName(BackupWorkflowName))
}
`)

	// Caller service using generic dbos.Enqueue[T](..., dbos.WithWorkflowName(ConstName)) and sibling const file.
	mustWriteFile(t, filepath.Join(root, "services/storage-api/go.mod"), "module example.org/storage-api\n\ngo 1.24\n")
	mustWriteFile(t, filepath.Join(root, "services/storage-api/consts.go"), `package main

const (
	StorageResizeWorkflowName = "resizeStorageVolumes"
	BackupWorkflowName        = "runSnapshotBackup"
)
`)
	mustWriteFile(t, filepath.Join(root, "services/storage-api/main.go"), `package main

import "github.com/dbos-inc/dbos-transact-golang/dbos"

func main() {
	var ctx dbos.DBOSContext
	q := dbos.NewWorkflowQueue(ctx, "storage-q")
	_, _ = dbos.Enqueue[string](ctx, q, nil, "vol-1", dbos.WithWorkflowName(StorageResizeWorkflowName))
	_, _ = dbos.Enqueue[string](ctx, q, BackupWorkflowName, "vol-1")
}
`)

	res, err := discovery.AutoDetect(root, nil)
	if err != nil {
		t.Fatal(err)
	}

	workerRoutes := res.RouteLocations["storage-worker"]
	if _, bogus := workerRoutes["WORKFLOW fn"]; bogus {
		t.Fatalf("generic wrapper declaration must not emit bogus WORKFLOW fn, got %+v", workerRoutes)
	}
	for _, wantOp := range []string{"WORKFLOW resizeStorageVolumes", "WORKFLOW runSnapshotBackup"} {
		if workerRoutes[wantOp] == "" {
			t.Fatalf("expected %s on storage-worker, got %+v", wantOp, workerRoutes)
		}
		foundDep := false
		for _, d := range res.Dependencies {
			if d.Source == "code:workflow" && d.Consumer == "storage-api" && d.Producer == "storage-worker" && d.OperationKey == wantOp {
				foundDep = true
			}
		}
		if !foundDep {
			t.Fatalf("expected dependency storage-api -> storage-worker %s, got %+v", wantOp, res.Dependencies)
		}
	}
}

func TestWorkflowContractsTemporalTSImportedActivities(t *testing.T) {
	root := t.TempDir()

	mustWriteFile(t, filepath.Join(root, "services/media-worker/package.json"), `{"name":"media-worker","scripts":{"start":"node worker.ts"},"dependencies":{"@temporalio/worker":"^1.10.0","typescript":"^5.0.0"}}`)
	mustWriteFile(t, filepath.Join(root, "services/media-worker/worker.ts"), `import { Worker } from "@temporalio/worker";
import * as activities from "./activities";

async function run() {
  const worker = await Worker.create({
    taskQueue: "media-tq",
    workflowsPath: require.resolve("./workflows"),
    activities,
  });
  await worker.run();
}
`)
	// Pure TS activities file with NO @temporalio/activity import.
	mustWriteFile(t, filepath.Join(root, "services/media-worker/activities.ts"), `export async function transcodeVideo(id: string): Promise<string> {
  return id;
}

export const uploadThumbnail = async (id: string): Promise<void> => {};
`)

	res, err := discovery.AutoDetect(root, nil)
	if err != nil {
		t.Fatal(err)
	}

	routes := res.RouteLocations["media-worker"]
	if routes["ACTIVITY transcodeVideo"] != "services/media-worker/activities.ts:1" {
		t.Fatalf("expected ACTIVITY transcodeVideo at activities.ts:1, got %+v", routes)
	}
	if routes["ACTIVITY uploadThumbnail"] != "services/media-worker/activities.ts:5" {
		t.Fatalf("expected ACTIVITY uploadThumbnail at activities.ts:5, got %+v", routes)
	}
}

func TestWorkflowBodySpansGoPythonTSImpactResolution(t *testing.T) {
	root := t.TempDir()

	// 1. Go DBOS worker: direct dbos.RegisterWorkflow + generic wrapper with sibling const & sibling handler files.
	mustWriteFile(t, filepath.Join(root, "services/storage-worker/go.mod"), "module example.org/storage-worker\n\ngo 1.24\n")
	mustWriteFile(t, filepath.Join(root, "services/storage-worker/main.go"), "package main\nfunc main() {}\n")
	mustWriteFile(t, filepath.Join(root, "services/storage-worker/workflows/wrapper.go"), `package workflows

import "github.com/dbos-inc/dbos-transact-golang/dbos"

func RegisterWorkflow[P, R any](ctx dbos.DBOSContext, name string, fn dbos.Workflow[P, R]) {
	dbos.RegisterWorkflow(ctx, fn, dbos.WithWorkflowName(name))
}
`)
	mustWriteFile(t, filepath.Join(root, "services/storage-worker/workflows/names.go"), `package workflows

const (
	ResizeWorkflowName  = "resize_volume"
	BackupWorkflowName  = "backup_volume"
	CleanupWorkflowName = "cleanup_volume"
)
`)
	mustWriteFile(t, filepath.Join(root, "services/storage-worker/workflows/handlers.go"), `package workflows

import "github.com/dbos-inc/dbos-transact-golang/dbos"

type ResizeInput struct {
	VolumeID string
}

type ResizeOutput struct {
	Status string
}

func resizeVolume(ctx dbos.DBOSContext, req ResizeInput) (ResizeOutput, error) {
	status := "resized:" + req.VolumeID
	return ResizeOutput{Status: status}, nil
}

func backupVolume(ctx dbos.DBOSContext, id string) (string, error) {
	tag := "snap-" + id
	return tag, nil
}

func cleanupVolume(ctx dbos.DBOSContext, id string) (string, error) {
	return "clean-" + id, nil
}
`)
	mustWriteFile(t, filepath.Join(root, "services/storage-worker/workflows/register.go"), `package workflows

import "github.com/dbos-inc/dbos-transact-golang/dbos"

func RegisterAll(ctx dbos.DBOSContext) {
	RegisterWorkflow[ResizeInput, ResizeOutput](ctx, ResizeWorkflowName, resizeVolume)
	dbos.RegisterWorkflow(ctx, backupVolume, dbos.WithWorkflowName(BackupWorkflowName))
	RegisterWorkflow(ctx, CleanupWorkflowName, cleanupVolume)
}
`)

	mustWriteFile(t, filepath.Join(root, "services/storage-api/go.mod"), "module example.org/storage-api\n\ngo 1.24\n")
	mustWriteFile(t, filepath.Join(root, "services/storage-api/main.go"), `package main

import "github.com/dbos-inc/dbos-transact-golang/dbos"

func main() {
	var ctx dbos.DBOSContext
	q := dbos.NewWorkflowQueue(ctx, "storage-q")
	_, _ = dbos.Enqueue[string](ctx, q, "resize_volume", "vol-1")
	_, _ = dbos.Enqueue[string](ctx, q, "backup_volume", "vol-1")
}
`)

	// 2. Python DBOS + Temporal workflow/activity body spans.
	mustWriteFile(t, filepath.Join(root, "services/py-workflows/requirements.txt"), "dbos\ntemporalio\n")
	mustWriteFile(t, filepath.Join(root, "services/py-workflows/app.py"), `from dbos import DBOS
from temporalio import workflow, activity

@DBOS.workflow(name="reconcile_ledger")
def reconcile_ledger(account_id: str) -> str:
    state = f"ok:{account_id}"
    return state

@activity.defn
async def verify_checksum(blob_id: str) -> bool:
    valid = len(blob_id) > 0
    return valid

@workflow.defn
class AuditWorkflow:
    @workflow.run
    async def run(self, blob_id: str) -> bool:
        return await workflow.execute_activity(verify_checksum, blob_id)
`)
	mustWriteFile(t, filepath.Join(root, "services/py-caller/requirements.txt"), "dbos\ntemporalio\n")
	mustWriteFile(t, filepath.Join(root, "services/py-caller/client.py"), `from dbos import DBOSClient
from temporalio.client import Client

def run_all(dbos_client: DBOSClient, temporal_client: Client):
    dbos_client.enqueue({"queue_name": "ledger-q", "workflow_name": "reconcile_ledger"})
    temporal_client.execute_workflow(AuditWorkflow.run, "b-1", id="a-1", task_queue="audit-tq")
`)

	// 3. TypeScript DBOS registerWorkflow + @DBOS.workflow + Temporal exported workflow body spans.
	mustWriteFile(t, filepath.Join(root, "services/ts-workflows/package.json"), `{"name":"ts-workflows","scripts":{"start":"node worker.ts"},"dependencies":{"@dbos-inc/dbos-sdk":"^2.0.0","@temporalio/workflow":"^1.10.0","typescript":"^5.0.0"}}`)
	mustWriteFile(t, filepath.Join(root, "services/ts-workflows/worker.ts"), `import { DBOS } from "@dbos-inc/dbos-sdk";

async function dispatchNotice(id: string): Promise<string> {
  const payload = "notice:" + id;
  return payload;
}

DBOS.registerWorkflow(dispatchNotice, { name: "dispatch_notice" });

class ExportJobs {
  @DBOS.workflow({ name: "export_csv" })
  static async exportCSV(reportId: string): Promise<string> {
    const out = reportId + ".csv";
    return out;
  }
}
`)
	mustWriteFile(t, filepath.Join(root, "services/ts-workflows/temporal.ts"), `import { proxyActivities } from "@temporalio/workflow";

export async function fulfillmentFlow(orderId: string): Promise<string> {
  const tag = "fulfilled:" + orderId;
  return tag;
}
`)
	mustWriteFile(t, filepath.Join(root, "services/ts-caller/package.json"), `{"name":"ts-caller","scripts":{"start":"node caller.ts"},"dependencies":{"@dbos-inc/dbos-client":"^2.0.0","@temporalio/client":"^1.10.0","typescript":"^5.0.0"}}`)
	mustWriteFile(t, filepath.Join(root, "services/ts-caller/caller.ts"), `import { DBOSClient } from "@dbos-inc/dbos-client";
import { Client } from "@temporalio/client";

export async function trigger(dc: DBOSClient, tc: Client) {
  await dc.enqueue({ queueName: "notice-q", workflowName: "dispatch_notice" });
  await dc.enqueue({ queueName: "export-q", workflowName: "export_csv" });
  await tc.workflow.start("fulfillmentFlow", { taskQueue: "fulfill-tq", workflowId: "f-1" });
}
`)

	proj, err := localreview.NewProject(t.Context(), root, "", "", false, false)
	if err != nil {
		t.Fatal(err)
	}

	cases := []struct {
		name         string
		file         string
		line         int
		wantService  string
		wantOp       string
		wantConsumer string
	}{
		{
			name:         "Go DBOS generic wrapper interior body line",
			file:         "services/storage-worker/workflows/handlers.go",
			line:         14,
			wantService:  "storage-worker",
			wantOp:       "WORKFLOW resize_volume",
			wantConsumer: "storage-api",
		},
		{
			name:         "Go DBOS direct RegisterWorkflow interior body line",
			file:         "services/storage-worker/workflows/handlers.go",
			line:         19,
			wantService:  "storage-worker",
			wantOp:       "WORKFLOW backup_volume",
			wantConsumer: "storage-api",
		},
		{
			name:         "Python @DBOS.workflow interior body line",
			file:         "services/py-workflows/app.py",
			line:         6,
			wantService:  "py-workflows",
			wantOp:       "WORKFLOW reconcile_ledger",
			wantConsumer: "py-caller",
		},
		{
			name:        "Python @activity.defn interior body line",
			file:        "services/py-workflows/app.py",
			line:        11,
			wantService: "py-workflows",
			wantOp:      "ACTIVITY verify_checksum",
		},
		{
			name:         "Python @workflow.defn class interior body line",
			file:         "services/py-workflows/app.py",
			line:         18,
			wantService:  "py-workflows",
			wantOp:       "WORKFLOW AuditWorkflow",
			wantConsumer: "py-caller",
		},
		{
			name:         "TS DBOS.registerWorkflow interior body line",
			file:         "services/ts-workflows/worker.ts",
			line:         4,
			wantService:  "ts-workflows",
			wantOp:       "WORKFLOW dispatch_notice",
			wantConsumer: "ts-caller",
		},
		{
			name:         "TS @DBOS.workflow decorator interior body line",
			file:         "services/ts-workflows/worker.ts",
			line:         13,
			wantService:  "ts-workflows",
			wantOp:       "WORKFLOW export_csv",
			wantConsumer: "ts-caller",
		},
		{
			name:         "TS Temporal exported workflow interior body line",
			file:         "services/ts-workflows/temporal.ts",
			line:         4,
			wantService:  "ts-workflows",
			wantOp:       "WORKFLOW fulfillmentFlow",
			wantConsumer: "ts-caller",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			raw, err := proj.Impact(t.Context(), tc.file, tc.line, 10, 0)
			if err != nil {
				t.Fatal(err)
			}
			rep := raw.(localreview.ImpactReport)
			if rep.Status != "located" || len(rep.Results) != 1 {
				t.Fatalf("%s (%s:%d): expected 1 located result, got status=%s results=%+v", tc.name, tc.file, tc.line, rep.Status, rep.Results)
			}
			hit := rep.Results[0]
			if hit.Service != tc.wantService || hit.Operation != tc.wantOp {
				t.Fatalf("%s: got %s %s, want %s %s", tc.name, hit.Service, hit.Operation, tc.wantService, tc.wantOp)
			}
			if !slices.Contains(hit.MatchedBy, "handler") {
				t.Errorf("%s: expected MatchedBy to include handler, got %v", tc.name, hit.MatchedBy)
			}
			if tc.wantConsumer != "" {
				hasCaller := slices.ContainsFunc(hit.Calls, func(c localreview.AgentCall) bool {
					return c.Consumer == tc.wantConsumer
				})
				if !hasCaller {
					t.Errorf("%s: expected cross-service caller %q, got %+v", tc.name, tc.wantConsumer, hit.Calls)
				}
			}
		})
	}

	// Verify unaffected sibling workflow cleanup_volume is isolated and does NOT report resize/backup callers.
	rawCleanup, err := proj.Impact(t.Context(), "services/storage-worker/workflows/handlers.go", 24, 10, 0)
	if err != nil {
		t.Fatal(err)
	}
	cleanupRep := rawCleanup.(localreview.ImpactReport)
	if cleanupRep.Status != "located" || len(cleanupRep.Results) != 1 || cleanupRep.Results[0].Operation != "WORKFLOW cleanup_volume" {
		t.Fatalf("expected isolated WORKFLOW cleanup_volume hit, got %+v", cleanupRep)
	}
	if len(cleanupRep.Results[0].Calls) != 0 {
		t.Fatalf("unaffected sibling workflow should have 0 callers, got %+v", cleanupRep.Results[0].Calls)
	}
}
