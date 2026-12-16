package cli

import (
	"encoding/json"
	"slices"
	"strings"
	"testing"

	"github.com/ashita-ai/tessera/internal/localreview"
)

const missingPointer = `  /a:
    get:
      requestBody:
        content:
          application/json:
            schema: {$ref: '#/components/schemas/private-schema'}
`

func TestReviewMissingSchema(t *testing.T) {
	const path = "catalog/openapi.yaml"
	const header = "openapi: 3.0.3\npaths:\n"
	for _, side := range []string{"baseline", "candidate", "new file"} {
		t.Run(side, func(t *testing.T) {
			p := newRangeFixture(t)
			before, after := header, header
			if side == "baseline" {
				before += missingPointer
				after += "  /other: {get: {}}\n"
			} else {
				after += missingPointer
			}
			for _, route := range []string{"b", "c", "d", "e", "f", "g"} {
				before += "  /" + route + ": {post: {}}\n"
			}
			if side == "new file" {
				p.write("README.md", "first commit\n")
			} else {
				p.write(path, before)
			}
			p.save()
			p.write(path, after)
			head := p.save()
			got := localSession(t, p.dir, []string{`{"name":"tessera_review"}`, `{"name":"tessera_review","arguments":{"freeze":true}}`}, "--head", head)
			for i, reply := range got {
				var b localreview.Brief
				raw := reply.Result.Structured
				if json.Unmarshal(raw, &b) != nil || strings.Contains(string(raw), "private-schema") || b.Gate != "fail" || b.Status != "incomplete" || b.Freeze != (i == 1) || b.Coverage.Invalid != 1 || b.Coverage.Breaking != 0 || len(b.Findings) != 1 || b.Findings[0].Rule != "INVALID_CONTRACT" {
					t.Fatalf("unexpected gate or unsafe report: %s", raw)
				}
				f := b.Findings[0]
				want := side
				if want == "new file" {
					want = "candidate"
				}
				if f.Reference == nil || f.Reference.Side != want || !slices.Equal(f.Reference.Lines, []int{8}) || !strings.Contains(f.Summary, want) || !strings.Contains(f.Action, "line 8") {
					t.Fatalf("missing location: %s", raw)
				}
				if side == "new file" {
					if f.Partial != nil {
						t.Fatal("compared a missing baseline")
					}
					continue
				}
				if f.Partial == nil || f.Partial.Reason != "unresolved_schema" || f.Partial.Excluded != 1 || len(f.Partial.Hints) != 5 || f.Partial.Next != 5 {
					t.Fatalf("preview: %s", raw)
				}
				args := []string{"review", p.dir, "--head", head, "-f", "brief", "--finding", f.ID, "--offset", "5"}
				if b.Freeze {
					args = append(args, "--freeze")
				}
				last, err := runCLI(t, args...)
				var page localreview.Brief
				if err == nil || json.Unmarshal([]byte(last), &page) != nil || len(page.Findings) != 1 || page.Gate != "fail" || page.Findings[0].Reference == nil || page.Findings[0].Partial == nil || len(page.Findings[0].Partial.Hints) != 1 || page.Findings[0].Partial.Hints[0].Operation != "POST /g" || strings.Contains(last, "private-schema") {
					t.Fatalf("last page: %s", last)
				}
			}
			out, err := runCLI(t, "review", p.dir, "--head", head)
			if err == nil || !strings.Contains(out, "at line 8") || strings.Contains(out, "duplicate paths") {
				t.Fatalf("table: %s", out)
			}
		})
	}
}

func TestMissingSchemaSitesAreBounded(t *testing.T) {
	p := newRangeFixture(t)
	p.write("README.md", "base")
	p.save()
	body := "openapi: 3.0.3\npaths:\n"
	for _, route := range []string{"a", "b", "c", "d", "e", "f", "g"} {
		body += strings.Replace(missingPointer, "/a:", "/"+route+":", 1)
	}
	p.write("openapi.yaml", body)
	raw, err := runCLI(t, "review", p.dir, "--head", p.save(), "-f", "brief")
	var b localreview.Brief
	if err == nil || json.Unmarshal([]byte(raw), &b) != nil || len(b.Findings) != 1 || b.Findings[0].Reference == nil || b.Findings[0].Reference.Omitted != 2 || !slices.Equal(b.Findings[0].Reference.Lines, []int{8, 14, 20, 26, 32}) {
		t.Fatalf("reference sites: %s", raw)
	}
}

func TestBriefIdentifiesConflictingBoundsWithoutSchemaText(t *testing.T) {
	const path = "catalog/openapi.yaml"
	for _, side := range []string{"baseline", "candidate"} {
		t.Run(side, func(t *testing.T) {
			p := newRangeFixture(t)
			valid := strings.Replace(partialSpec, "name:", "internal-private-field:", 1)
			conflict := strings.Replace(valid, "minLength: 1", "minLength: 2007, maxLength: 1001", 1)
			before, after := valid, conflict
			if side == "baseline" {
				before, after = after, before
			}
			p.write(path, before)
			p.save()
			p.write(path, after)
			head := p.save()
			raw, err := runCLI(t, "review", p.dir, "--head", head, "-f", "brief")
			var b localreview.Brief
			if err == nil || json.Unmarshal([]byte(raw), &b) != nil || b.Gate != "fail" || b.Status != "incomplete" || b.Coverage.Breaking != 0 || b.Coverage.Invalid != 1 || len(b.Findings) != 1 || b.Findings[0].Rule != "INVALID_CONTRACT" {
				t.Fatalf("unexpected gate: %s", raw)
			}
			for _, key := range []string{"minLength", "maxLength", side} {
				if !strings.Contains(b.Findings[0].Summary, key) || !strings.Contains(b.NextAction, key) {
					t.Fatalf("missing %s in %s", key, raw)
				}
			}
			if strings.Contains(raw, "internal-private-field") || strings.Contains(b.Findings[0].Summary, "2007") || strings.Contains(b.NextAction, "1001") {
				t.Fatalf("raw schema leaked in %s", raw)
			}
		})
	}
}
