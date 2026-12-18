package localreview

import (
	"strings"
	"testing"

	"github.com/ashita-ai/tessera/internal/mcp"
)

func TestRepairUsesBaseEnumModel(t *testing.T) {
	const schema = `openapi: 3.1.0
info: {title: Orders, version: "1"}
paths:
  /orders:
    get:
      responses:
        "200":
          description: ok
          content:
            application/json:
              schema: {$ref: '#/components/schemas/Order'}
  /health:
    get:
      responses:
        "200":
          description: ok
components:
  schemas:
    Order:
      type: object
      properties:
        status: {$ref: '#/components/schemas/Status', description: "Order state"}
    Status:
      type: string
      enum: [pending, sent]
`
	const old = `from enum import Enum
from pydantic import BaseModel
class Status(str, Enum):
    PENDING = "pending"
    SENT = "sent"
class Order(BaseModel):
    status: Status
`
	g := newRangeFixture(t)
	g.write("api.yaml", schema)
	for _, dir := range []string{"cli", "app", "sdk", "ui"} {
		g.write(dir+"/models.py", old)
	}
	g.write("client/models.py", strings.Replace(old, "sent", "different", 1))
	g.write("test_fake.py", old)
	base := g.save()
	g.write("api.yaml", strings.Replace(schema, "pending, sent", "pending, sent, void", 1))
	g.write("app/models.py", strings.Replace(old, "class Order", "    VOID = 'void'\nclass Order", 1))
	head := g.save()
	g.write("client/new.py", old)
	for _, rev := range []string{head, ""} {
		p, err := NewProject(t.Context(), g.dir, base, rev, true, rev != "")
		if err != nil {
			t.Fatal(err)
		}
		first, err := p.Plan(t.Context(), mcp.RepairRequest{}, nil)
		if err != nil || first.Gate != "pass" || first.Decoders != nil || len(first.Tasks) != 1 || len(first.Tasks[0].Decoders) != 0 {
			t.Fatal(err, first)
		}
		r, err := p.Plan(t.Context(), mcp.RepairRequest{Tests: true, ExpectedReview: first.Review}, nil)
		if err != nil || r.Decoders == nil || r.Decoders.Unavailable || r.Decoders.Screened != 5 || r.Decoders.Skipped != 0 ||
			r.Base != base || r.Gate != first.Gate || len(r.Tasks) != 1 || r.Review != first.Review {
			t.Fatal(err, r, r.Decoders)
		}
		task := r.Tasks[0]
		if task.OperationKey() != "GET /orders" || task.Caller != "" || task.Consumer != "" || task.Reader != nil || task.MoreDecoders != 1 || len(task.Decoders) != 3 {
			t.Fatalf("%+v", task)
		}
		for i, d := range task.Decoders {
			if d.File != []string{"app", "cli", "sdk"}[i]+"/models.py" || d.Field != "status" || d.FieldLine != 7 || d.ModelLine != 6 || d.EnumLine != 3 {
				t.Fatalf("%+v", d)
			}
		}
	}
}
