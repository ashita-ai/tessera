package engine_test

import (
	"fmt"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/ashita-ai/tessera/internal/domain"
	"github.com/ashita-ai/tessera/internal/engine"
	"github.com/ashita-ai/tessera/internal/engine/openapi"
)

func TestRepeatedResponseWarnings(t *testing.T) {
	const spec = `openapi: "3.0.3"
info: {title: Catalog, version: "1.0"}
components:
  schemas:
    Fault:
      type: object
      properties:
        category: {type: string, enum: [busy]}
paths:
`
	var endpoints strings.Builder
	for n := 0; n < 40; n++ {
		fmt.Fprintf(&endpoints, `  /items-%d:
    get:
      responses:
`, n)
		for _, code := range []int{400, 409, 500} {
			fmt.Fprintf(&endpoints, `        "%d":
          description: Problem
          content:
            application/json:
              schema: {$ref: "#/components/schemas/Fault"}
`, code)
		}
	}
	before := spec + endpoints.String()
	after := strings.Replace(before, "[busy]", "[busy, locked, expired]", 1)
	got, err := openapi.New().Diff(before, after, domain.CompatBackward)
	if err != nil {
		t.Fatal(err)
	}
	if got.IsBreaking || got.WarningCount != 2 || len(got.Changes) != 2 || got.ChangeType != domain.ChangeMinor {
		t.Fatalf("expected two non-blocking enum findings, got %s", got.Summary)
	}
	for _, ch := range got.Changes {
		if len(ch.Locations) != 120 || len(ch.AffectedOperations) != 40 || !slices.IsSorted(ch.AffectedOperations) || ch.Operation != "" || ch.Path != "category" {
			t.Fatalf("wrong scope: %+v", ch)
		}
		for i, loc := range ch.Locations {
			if ch.AffectedOperations[i/3] != loc.Operation || !strings.HasPrefix(loc.Path, loc.Operation+".response.") {
				t.Fatalf("lost location: %+v", loc)
			}
		}
	}
	again := engine.FinalizeDiff(got.Protocol, domain.CompatBackward, got.Changes)
	if !reflect.DeepEqual(got, again) {
		t.Fatal("adding SLO findings would lose or duplicate grouped locations")
	}
}

func TestWarningGroupingKeepsBreakingScopes(t *testing.T) {
	var input []domain.DiffChange
	for _, op := range []string{"GET /b", "GET /a"} {
		for _, field := range []string{"item.state", "parent.state"} {
			for _, severity := range []domain.ChangeSeverity{domain.SeverityWarning, domain.SeverityBreaking} {
				input = append(input, domain.DiffChange{Code: "RESPONSE_ENUM_VALUE_ADDED", Operation: op, Direction: "response", FieldPath: field, Path: op + "." + field, Severity: severity, NewValue: "active"})
			}
		}
	}
	copyOfInput := slices.Clone(input)
	got := engine.FinalizeDiff(domain.ProtocolOpenAPI, domain.CompatBackward, input)
	if got.WarningCount != 2 || got.BreakingCount != 4 || !reflect.DeepEqual(copyOfInput, input) {
		t.Fatalf("unexpected grouped diff: %+v", got)
	}
	for _, ch := range got.Changes {
		if ch.Severity == domain.SeverityBreaking && (ch.Operation == "" || len(ch.Locations) > 0) {
			t.Fatal("breaking scopes merged")
		}
	}
}
