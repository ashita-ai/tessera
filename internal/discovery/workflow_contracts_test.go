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
