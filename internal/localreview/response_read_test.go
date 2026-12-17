package localreview

import (
	"fmt"
	"strings"
	"testing"

	"github.com/ashita-ai/tessera/internal/discovery"
	"github.com/ashita-ai/tessera/internal/domain"
)

func TestPossibleReadRequiresExactSuccessProperty(t *testing.T) {
	const op = "GET /items/{id}"
	d := domain.InferredDepInfo{OperationKey: op, Evidence: "client.ts:1", Source: "code:http"}
	f := File{reads: map[string][]discovery.ResponseRead{d.Evidence: {{Location: "client.ts:3", Field: "sku"}}}}
	ch := domain.DiffChange{Code: "RESPONSE_FIELD_REMOVED", FieldPath: "sku", Operation: op, Direction: "response"}
	for _, suffix := range []string{"200.body.sku", "2XX.body.sku", "201.body.sku", "204.body.sku", "205.body.sku", "400.body.sku", "2zz.body.sku", "default.body.sku", "200.body[].sku", "200.body.product.sku", "200.body.skus", "200.headers.sku"} {
		ch.Path = op + ".response." + suffix
		want := suffix == "200.body.sku" || suffix == "2XX.body.sku" || suffix == "201.body.sku"
		if got := f.possibleRead(d, ch).Location; (got != "") != want {
			t.Errorf("%s: %q", suffix, got)
		}
	}
	ch.Path = op + ".response.200.body.sku"
	for _, change := range []func(*domain.DiffChange){
		func(c *domain.DiffChange) { c.Direction = "request" },
		func(c *domain.DiffChange) { c.Operation = "GET /other" },
		func(c *domain.DiffChange) { c.Code = "RESPONSE_FIELD_ADDED" },
		func(c *domain.DiffChange) { c.FieldPath = "item.sku" },
	} {
		copy := ch
		change(&copy)
		if f.possibleRead(d, copy).Location != "" {
			t.Errorf("unexpected read: %+v", copy)
		}
	}
}

func TestResponseReadRequiresUniqueBaseJSONContract(t *testing.T) {
	const path = "a/openapi.yaml"
	const op = "GET /items/{id}"
	call := domain.InferredDepInfo{Source: "code:http", Producer: "a", Consumer: "b", Evidence: "client.js:1", OperationKey: op}
	for _, tc := range []struct {
		content string
		copies  int
		want    bool
	}{
		{readSpec, 1, true}, {readSpec, 2, false},
		{strings.Replace(readSpec, "application/json", "application/xml", 1), 1, false},
		{strings.Replace(readSpec, "sku:", "other:", 1), 1, false},
		{strings.Replace(readSpec, "200", "400", 1), 1, false},
	} {
		res := &discovery.AutoDetectResult{CallSites: []domain.InferredDepInfo{call}, ResponseReads: map[string][]discovery.ResponseRead{call.Evidence: {{Field: "sku", Location: "client.js:3"}}}}
		for n := range tc.copies {
			res.Specs = append(res.Specs, discovery.AutoDetectSpec{Content: tc.content, Protocol: domain.ProtocolOpenAPI, ServiceName: "a", RelPath: fmt.Sprint(n) + path})
		}
		idx := indexReviewCallers(res)
		if _, ok := idx.reads[call.Evidence]; ok != tc.want {
			t.Errorf("unexpected read coverage %v for %+v", ok, tc)
		}
	}
}
