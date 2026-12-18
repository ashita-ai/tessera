package discovery

import (
	"slices"
	"testing"
)

func TestPythonInfrastructureImportLines(t *testing.T) {
	sig := newCodeSignals()
	analyzePythonSource(sig, "app.py", `import os
import redis as cache
from pymongo.client import MongoClient
import unrelated, confluent_kafka as queue
# import psycopg2
"""
import boto3
import pika
"""
from . import nats
`)
	if got := sortedKeys(sig.databases); !slices.Equal(got, []string{"mongodb", "redis"}) {
		t.Errorf("databases %v", got)
	}
	if got := sortedKeys(sig.queues); !slices.Equal(got, []string{"kafka"}) {
		t.Errorf("queues %v", got)
	}
}

func TestPythonQueueAndWorkflowUseFileImports(t *testing.T) {
	const body = `
from . import dbos
# from confluent_kafka import Consumer
"""
from dbos import DBOS
"""
c = Consumer({})
c.subscribe(["orders.created"])

@DBOS.workflow(name="sync_inventory")
def sync_inventory(sku: str):
    return sku
`
	for _, tt := range []struct {
		name, imports     string
		queues, workflows int
	}{
		{"unrelated", "import store as dbos, kafka_helpers", 0, 0},
		{"queue", "from confluent_kafka import Consumer", 1, 0},
		{"workflow", "from dbos import DBOS", 0, 1},
		{"both", "import os\r\nfrom confluent_kafka import Consumer\r\nfrom dbos import DBOS", 1, 1},
	} {
		t.Run(tt.name, func(t *testing.T) {
			py := analyzePythonSource(newCodeSignals(), "worker.py", tt.imports+body)
			q, w := newQueueContractIndex(nil), newWorkflowContractIndex(nil)
			q.observePython("shop", "worker.py", py)
			w.observePython("shop", "worker.py", py)
			if len(q.events) != tt.queues || len(w.events) != tt.workflows {
				t.Fatalf("imports=%v queues=%v workflows=%v", py.imports, q.events, w.events)
			}
		})
	}
}
