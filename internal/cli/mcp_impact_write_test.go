package cli

import (
	"strings"
	"testing"

	"github.com/ashita-ai/tessera/internal/localreview"
)

func TestHandlerWriteImpact(t *testing.T) {
	p := newRangeFixture(t)
	p.write("services/catalog/main.py", `from fastapi import FastAPI
app=FastAPI()
@app.get("/progress")
async def progress():
    row = {}
    row["percent"] = (
        calculate("private-value")
    )
    row["status"] = "private-value"
    return row
`)
	const spec = `openapi: 3.1.0
info: {title: Progress, version: "1"}
paths:
  /progress:
    get:
      responses:
        '200':
          description: OK
          content:
            application/json:
              schema:
                type: object
                properties:
                  status: {type: string}
                additionalProperties: true
`
	const path = "services/catalog/openapi.yaml"
	p.write(path, spec)
	head := p.save()
	p.write(path, strings.Replace(spec, "additionalProperties: true", "additionalProperties: false", 1))
	calls := []string{
		`{"name":"tessera_impact","arguments":{"file":"services/catalog/main.py","line":6}}`,
		`{"name":"tessera_impact","arguments":{"file":"services/catalog/main.py","line":9}}`,
		`{"name":"tessera_impact","arguments":{"file":"services/catalog/main.py","line":7}}`,
		`{"name":"tessera_impact","arguments":{"file":"services/catalog/main.py"}}`,
	}
	got := localSession(t, p.dir, calls, "--base", head, "--head", head)
	for i, reply := range got {
		r := impactReply(t, reply)
		if r.Total != 1 || r.Status != "located" || r.Results[0].Contract != "matched" || r.Results[0].Watch == nil || strings.Contains(string(reply.Result.Structured), "private-") {
			t.Fatalf("call %d: %s", i, reply.Result.Structured)
		}
		write := r.Results[0].Write
		switch i {
		case 0:
			if write == nil || *write != (localreview.HandlerWrite{Line: 6, Key: "percent", Open: true}) || !strings.Contains(r.NextAction, "absent and null") {
				t.Fatalf("missing key: %s", reply.Result.Structured)
			}
		case 1:
			if write == nil || *write != (localreview.HandlerWrite{Line: 9, Key: "status", Named: true, Open: true}) || strings.Contains(r.NextAction, "unnamed key") {
				t.Fatalf("declared key: %s", reply.Result.Structured)
			}
		default:
			if write != nil {
				t.Fatalf("leaked adjacent key: %s", reply.Result.Structured)
			}
		}
	}
	r := impactReply(t, localSession(t, p.dir, calls[:1])[0])
	if w := r.Results[0].Write; w == nil || w.Open || w.Named {
		t.Fatalf("closed response: %+v", w)
	}
	p.write(path, spec+"  /progress: {}\n")
	r = impactReply(t, localSession(t, p.dir, calls[:1])[0])
	if r.Results[0].Write != nil {
		t.Fatalf("trusting invalid schema: %+v", r)
	}
}
