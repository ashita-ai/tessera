package localreview

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/ashita-ai/tessera/internal/discovery"
	"github.com/ashita-ai/tessera/internal/wire"
)

func parseMetaLine(t *testing.T, md string) markdownMeta {
	t.Helper()
	lines := strings.Split(md, "\n")
	if len(lines) < 2 {
		t.Fatalf("markdown too short: %q", md)
	}
	const prefix = "<!-- tessera-meta "
	const suffix = " -->"
	if !strings.HasPrefix(lines[1], prefix) || !strings.HasSuffix(lines[1], suffix) {
		t.Fatalf("unexpected meta line: %q", lines[1])
	}
	raw := strings.TrimSuffix(strings.TrimPrefix(lines[1], prefix), suffix)
	var meta markdownMeta
	if err := json.Unmarshal([]byte(raw), &meta); err != nil {
		t.Fatalf("invalid meta JSON %q: %v", raw, err)
	}
	return meta
}

func TestMarkdownVerdictHeadings(t *testing.T) {
	cases := []struct {
		gate, status string
		freeze       bool
		want         string
	}{
		{"pass", "no_findings", false, "## Tessera Review: PASS — No findings"},
		{"pass", "needs_review", false, "## Tessera Review: PASS — Needs review"},
		{"pass", "incomplete", false, "## Tessera Review: PASS — Incomplete checks"},
		{"fail", "breaking", false, "## Tessera Review: FAIL — Breaking changes detected"},
		{"fail", "incomplete", false, "## Tessera Review: FAIL — Incomplete checks"},
		{"fail", "needs_review", false, "## Tessera Review: FAIL — Review required"},
		{"fail", "needs_review", true, "## Tessera Review: FAIL — Review required (Freeze)"},
		{"pass", "no_findings", true, "## Tessera Review: PASS — No findings (Freeze)"},
		{"pass", "custom", false, "## Tessera Review: PASS"},
		{"fail", "custom", false, "## Tessera Review: FAIL"},
	}
	for _, tc := range cases {
		b := Brief{Gate: tc.gate, Status: tc.status, Freeze: tc.freeze}
		md := b.Markdown()
		if !strings.Contains(md, "\n"+tc.want+"\n") {
			t.Errorf("gate=%q status=%q freeze=%v: missing heading %q in:\n%s", tc.gate, tc.status, tc.freeze, tc.want, md)
		}
	}
}

func TestMarkdownCleanReview(t *testing.T) {
	b := Brief{
		Version: 1,
		Gate:    "pass",
		Status:  "no_findings",
		Base:    "0123456789abcdef0123456789abcdef01234567",
		Scope:   "tracked working tree (excludes untracked files)",
		Coverage: BriefCoverage{
			Contracts: 2,
			Routes:    "compared",
			Callers:   "not_applicable",
		},
		Unknowns:   []string{"Static evidence only. External callers, deployed versions and live usage are unknown."},
		NextAction: "Run the affected integration tests.",
	}

	md := b.Markdown()
	lines := strings.Split(md, "\n")
	if lines[0] != DefaultMarkdownMarker {
		t.Fatalf("line 1 = %q, want %q", lines[0], DefaultMarkdownMarker)
	}
	meta := parseMetaLine(t, md)
	if meta.Gate != "pass" || meta.Status != "no_findings" || meta.BreakingChanges != 0 {
		t.Fatalf("unexpected meta: %+v", meta)
	}
	for _, want := range []string{
		"## Tessera Review: PASS — No findings",
		"Comparing `0123456789ab` → working tree · Scope: tracked working tree (excludes untracked files)",
		"| Contracts | Breaking | Invalid | Missing routes | Go JSON groups (gaps) | Route check | Caller check |",
		"| 2 | 0 | 0 | 0 | 0 (0) | `compared` | `not_applicable` |",
		"<details>\n<summary>Coverage &amp; unknowns (1)</summary>",
		"</details>",
		"**Next action:** Run the affected integration tests.",
	} {
		if !strings.Contains(md, want) {
			t.Errorf("missing %q in:\n%s", want, md)
		}
	}
	for _, forbid := range []string{"**Gate:**", "### Findings", "### Breaking Rules Summary", "<details open>"} {
		if strings.Contains(md, forbid) {
			t.Errorf("unexpected %q in:\n%s", forbid, md)
		}
	}

	b.Head = "fedcba9876543210fedcba9876543210fedcba98"
	b.Scope = "committed files only"
	mdCommitted := b.Markdown()
	if !strings.Contains(mdCommitted, "Comparing `0123456789ab` → `fedcba987654` · Scope: committed files only") {
		t.Fatalf("missing committed subtitle:\n%s", mdCommitted)
	}
}

func TestMarkdownBreakingWithCallerAndPossibleRead(t *testing.T) {
	b := Brief{
		Version:    1,
		Gate:       "fail",
		Status:     "breaking",
		GateReason: "breaking changes detected",
		Base:       "1111222233334444555566667777888899990000",
		Head:       "aaaabbbbccccddddeeeeffff0000111122223333",
		Scope:      "committed files only",
		Coverage: BriefCoverage{
			Contracts: 1,
			Breaking:  2,
			Routes:    "compared",
			Callers:   "base_revision",
		},
		Total:   2,
		Omitted: 1,
		Findings: []BriefFinding{{
			ID:        "abc123456789",
			Kind:      "breaking",
			Rule:      "RESPONSE_FIELD_REMOVED",
			Operation: "GET /orders/{id}",
			Path:      "services/orders/openapi.yaml",
			Field:     "currency",
			Summary:   "Response field \"currency\" was removed from GET /orders/{id}",
			Action:    "Omit \"currency\" from an otherwise complete response and verify billing.",
			More:      2,
			Evidence: []BriefEvidence{
				{
					Kind:        "caller",
					Consumer:    "billing",
					Producer:    "orders",
					Operation:   "GET /orders/{id}",
					Call:        "services/billing/client.ts:14",
					Declaration: "services/billing/tessera.yaml",
					FieldUsage:  "declared",
				},
				{
					Kind:       "caller",
					Consumer:   "checkout",
					Producer:   "orders",
					Operation:  "GET /orders/{id}",
					Call:       "services/checkout/api.ts:8",
					FieldUsage: "unverified",
					PossibleRead: discovery.ResponseRead{
						Field:    "currency",
						Body:     "services/checkout/api.ts:10",
						Location: "services/checkout/api.ts:11",
					},
				},
				{
					Kind:      "operation",
					Operation: "GET /orders/recent",
				},
			},
		}},
		Unknowns:   []string{"Static evidence only."},
		NextAction: "Omit \"currency\" from an otherwise complete response and verify billing.",
	}

	md := b.Markdown()
	meta := parseMetaLine(t, md)
	if meta.Gate != "fail" || meta.Status != "breaking" || meta.BreakingChanges != 2 {
		t.Fatalf("unexpected meta: %+v", meta)
	}
	for _, want := range []string{
		"## Tessera Review: FAIL — Breaking changes detected",
		"**Gate:** breaking changes detected",
		"### Findings (showing 1 of 2)",
		"- **[BREAKING]** `RESPONSE_FIELD_REMOVED` · `GET /orders/{id}` · `services/orders/openapi.yaml` · field `currency`",
		"Caller `billing` → `orders` (`GET /orders/{id}`) at `services/billing/client.ts:14` · declared in `services/billing/tessera.yaml` · field usage: `declared`",
		"Caller `checkout` → `orders` (`GET /orders/{id}`) at `services/checkout/api.ts:8` · field usage: `unverified` · possible read (unverified): `currency` at `services/checkout/api.ts:11` (body `services/checkout/api.ts:10`)",
		"Affected operation: `GET /orders/recent`",
		"_+2 more evidence item(s) omitted._",
		"**Next step:** Omit \"currency\" from an otherwise complete response and verify billing.",
		"_+1 additional finding(s) omitted._",
	} {
		if !strings.Contains(md, want) {
			t.Errorf("missing %q in:\n%s", want, md)
		}
	}
}

func TestMarkdownFreezeAndGoJSONFieldTest(t *testing.T) {
	b := Brief{
		Version:    1,
		Gate:       "fail",
		Status:     "needs_review",
		Freeze:     true,
		GateReason: "Go JSON changes require review",
		Base:       "deadbeefcafebabe",
		Scope:      "tracked working tree (excludes untracked files)",
		Coverage: BriefCoverage{
			GoPackages: 3,
			Groups:     2,
			WireGaps:   0,
			Missing:    1,
			Routes:     "compared",
			Callers:    "base_revision",
		},
		Total: 3,
		Findings: []BriefFinding{
			{
				ID:      "wire1",
				Kind:    "go_json",
				Rule:    "JSON_RENAMED",
				Summary: `JSON key renamed "currency" → "currency_code"`,
				Action:  "Test a complete old payload with the new reader and the reverse.",
				FieldTest: &wire.Witness{
					Direction: "old_to_new",
					Payload:   `{"currency":"demo"}`,
					Outcome:   "unknown_key_ignored",
				},
				Evidence: []BriefEvidence{
					{
						Kind:      "response",
						Symbol:    "orders.Invoice.Currency",
						Base:      "orders/model.go:12",
						Target:    "orders/model.go:14",
						Consumer:  "billing",
						Producer:  "orders",
						Operation: "GET /invoice",
						Call:      "billing/client.go:22",
						Decode:    "billing/client.go:30",
					},
					{
						Kind:   "encode",
						Symbol: "orders.Invoice.Currency",
						Base:   "orders/model.go:12",
						Target: "orders/model.go:14",
						Encode: "orders/handler.go:44",
					},
				},
			},
			{
				ID:      "wire2",
				Kind:    "go_json",
				Rule:    "JSON_SHAPE_CHANGED",
				Summary: `JSON type for "raw" changed from array[4] to bytes`,
				Action:  "Test a complete message from the new writer against an old reader before switching writers.",
				FieldTest: &wire.Witness{
					Direction: "new_to_old",
					Payload:   `{"raw":"AQID"}`,
					Outcome:   "incompatible_type",
				},
				Evidence: []BriefEvidence{
					{
						Kind:   "field",
						Symbol: "orders.Packet.Raw",
						Base:   "orders/packet.go:8",
						Target: "orders/packet.go:9",
					},
				},
			},
			{
				ID:        "route1",
				Kind:      "http_route",
				Rule:      "REGISTRATION_MISSING",
				Operation: "GET /healthz",
				Path:      "cmd/server/routes.go:40",
				Summary:   "Registration missing from tracked source for orders · GET /healthz",
				Action:    "Check Kubernetes probes before removing /healthz.",
				Evidence: []BriefEvidence{
					{Kind: "livenessProbe", Symbol: "orders-deployment", Target: "deploy/k8s.yaml:55"},
					{Kind: "test_reference", Target: "cmd/server/routes_test.go:18"},
				},
			},
		},
		Unknowns:   []string{"Static evidence only."},
		NextAction: "Test a complete old payload with the new reader and the reverse.",
	}

	md := b.Markdown()
	for _, want := range []string{
		"## Tessera Review: FAIL — Review required (Freeze)",
		"**Gate:** Go JSON changes require review",
		"| 0 | 0 | 0 | 1 | 2 (0) | `compared` | `base_revision` |",
		"- **[GO_JSON]** `JSON_RENAMED`",
		"Response decode `orders.Invoice.Currency` (`orders/model.go:12` → `orders/model.go:14`) `billing` → `orders` (`GET /invoice`) · call `billing/client.go:22` · decode `billing/client.go:30`",
		"JSON encode `orders.Invoice.Currency` (`orders/model.go:12` → `orders/model.go:14`) · encode `orders/handler.go:44`",
		`Synthetic field test (old → new): ` + "`{\"currency\":\"demo\"}`" + " → `unknown_key_ignored` _(single-field check; verify with complete messages)_",
		`Synthetic field test (new → old): ` + "`{\"raw\":\"AQID\"}`" + " → `incompatible_type` _(single-field check; verify with complete messages)_",
		"- **[HTTP_ROUTE]** `REGISTRATION_MISSING` · `GET /healthz` · `cmd/server/routes.go:40`",
		"livenessProbe `orders-deployment` at `deploy/k8s.yaml:55`",
		"Changed test reference: `cmd/server/routes_test.go:18`",
	} {
		if !strings.Contains(md, want) {
			t.Errorf("missing %q in:\n%s", want, md)
		}
	}
}

func TestMarkdownInvalidWithReferenceAndPartialReview(t *testing.T) {
	b := Brief{
		Version:    1,
		Gate:       "fail",
		Status:     "incomplete",
		GateReason: "could not check 2 contract(s)",
		Base:       "abcdef1234567890",
		Scope:      "committed files only",
		Coverage: BriefCoverage{
			Contracts: 2,
			Invalid:   2,
			Routes:    "compared",
			Callers:   "partial",
		},
		Total: 2,
		Findings: []BriefFinding{
			{
				ID:      "inv1",
				Kind:    "incomplete",
				Rule:    "INVALID_CONTRACT",
				Path:    "api/orders.yaml",
				Summary: "Cannot compare candidate · unresolved schema reference at line 18 · api/orders.yaml",
				Action:  "Check the $ref at line 18 of the candidate against components.schemas.",
				Reference: &ReferenceSites{
					Side:    "candidate",
					Lines:   []int{18, 42},
					Omitted: 2,
				},
				Partial: &PartialReview{
					Reason:   "unresolved_schema",
					Excluded: 3,
					Hints: []PartialHint{{
						Rule:      "REQUEST_CONSTRAINT_TIGHTENED",
						Operation: "POST /orders",
						Field:     "label",
						Summary:   "maxLength 64 → 16",
						Test:      "Compare both versions locally with 16 and 17 characters in label.",
					}},
					Omitted: 4,
				},
			},
			{
				ID:      "inv2",
				Kind:    "incomplete",
				Rule:    "INVALID_CONTRACT",
				Path:    "api/catalog.yaml",
				Summary: "Cannot compare candidate · duplicate key on lines 10 and 20 · api/catalog.yaml",
				Action:  "Resolve the duplicate paths and rerun the full comparison.",
				Partial: &PartialReview{
					Excluded: 1,
					Hints: []PartialHint{{
						Rule:      "OPERATION_REMOVED",
						Operation: "DELETE /books/{id}",
						Summary:   "operation removed",
					}},
				},
			},
		},
		Unknowns: []string{
			"Static evidence only.",
			"Cannot compare candidate · unresolved schema reference at line 18 · api/orders.yaml",
		},
		NextAction: "Check the $ref at line 18 of the candidate against components.schemas.",
	}

	md := b.Markdown()
	for _, want := range []string{
		"## Tessera Review: FAIL — Incomplete checks",
		"Unresolved `$ref` in candidate at lines 18, 42 (+2 more)",
		"Provisional partial review (3 excluded paths with unresolved references; repair contract and rerun):",
		"`REQUEST_CONSTRAINT_TIGHTENED` · `POST /orders` · field `label` — maxLength 64 → 16 · _Suggested test:_ Compare both versions locally with 16 and 17 characters in label.",
		"_+4 additional partial hint(s) omitted._",
		"Provisional partial review (1 excluded duplicate paths; repair contract and rerun):",
		"<details open>\n<summary>Coverage &amp; unknowns (2)</summary>",
		"</details>",
	} {
		if !strings.Contains(md, want) {
			t.Errorf("missing %q in:\n%s", want, md)
		}
	}
}

func TestMarkdownLargeBreakingRulesSummary(t *testing.T) {
	b := Brief{
		Version: 1,
		Gate:    "fail",
		Status:  "breaking",
		Base:    "1234567890abcdef",
		Coverage: BriefCoverage{
			Contracts: 1,
			Breaking:  12,
			Routes:    "compared",
			Callers:   "base_revision",
		},
		BreakingRules: []BriefRule{
			{Rule: "OPERATION_REMOVED", Count: 5, FindingID: "id0001"},
			{Rule: "RESPONSE_FIELD_REMOVED", Count: 4, FindingID: "id0002"},
		},
		OtherRules: 3,
		Total:      12,
		Omitted:    11,
		Findings: []BriefFinding{{
			ID:      "id0001",
			Kind:    "breaking",
			Rule:    "OPERATION_REMOVED",
			Summary: "Operation removed",
			Action:  "Restore operation.",
		}},
	}

	md := b.Markdown()
	for _, want := range []string{
		"### Breaking Rules Summary",
		"| Rule | Count | First finding |",
		"| `OPERATION_REMOVED` | 5 | `id0001` |",
		"| `RESPONSE_FIELD_REMOVED` | 4 | `id0002` |",
		"_+3 other breaking rule(s)._",
	} {
		if !strings.Contains(md, want) {
			t.Errorf("missing %q in:\n%s", want, md)
		}
	}
}

func TestMarkdownSanitizationAndMarkerValidation(t *testing.T) {
	// Malicious or malformed markers must fall back to DefaultMarkdownMarker.
	for _, bad := range []string{
		"",
		"not-a-comment",
		"<!-- line1\nline2 -->",
		"<!-- break --> <script>alert(1)</script> <!-- end -->",
		"<!-- nested <!-- comment -->",
		"<!-- ctrl\x00char -->",
		"<!-- " + strings.Repeat("a", 300) + " -->",
	} {
		md := (Brief{Gate: "pass", Status: "no_findings"}).MarkdownWithMarker(bad)
		first := strings.SplitN(md, "\n", 2)[0]
		if first != DefaultMarkdownMarker {
			t.Errorf("bad marker %q produced line 1 %q, want %q", bad, first, DefaultMarkdownMarker)
		}
	}

	// Valid custom marker is preserved.
	const custom = "<!-- tessera-review:payments -->"
	if got := strings.SplitN((Brief{Gate: "pass", Status: "no_findings"}).MarkdownWithMarker(custom), "\n", 2)[0]; got != custom {
		t.Fatalf("custom marker lost: %q", got)
	}

	// Untrusted text injection in every field, plus invalid Gate/Status values.
	evil := "<script>alert(1)</script>\r\n<!-- evil --> [click](https://evil.example) | `code` ``two`` *bold* _it_ ~del~ \x00\x07&"
	b := Brief{
		Gate:       "fail --> <script>",
		Status:     "breaking --> <img>",
		GateReason: evil,
		Base:       "abc\ndef\x00",
		Head:       "123\t456",
		Scope:      evil,
		Coverage: BriefCoverage{
			Breaking: 1,
			Routes:   "bad|cell\nbreak",
			Callers:  "`tick`|pipe",
		},
		BreakingRules: []BriefRule{{
			Rule:      "RULE|PIPE\nNEWLINE",
			Count:     1,
			FindingID: "id`with`ticks|pipe",
		}},
		Total: 1,
		Findings: []BriefFinding{{
			ID:        "f1",
			Kind:      "breaking<script>",
			Rule:      "BAD`RULE",
			Operation: "GET /evil/`path`\nnext",
			Path:      "api/spec|1.yaml",
			Field:     "`field`",
			Summary:   evil,
			Action:    evil,
		}},
		Unknowns:   []string{evil},
		NextAction: evil,
	}

	md := b.Markdown()
	meta := parseMetaLine(t, md)
	if meta.Gate != "unknown" || meta.Status != "unknown" || meta.BreakingChanges != 1 {
		t.Fatalf("meta leaked untrusted values: %+v", meta)
	}
	if strings.Contains(md, "<script>") || strings.Contains(md, "<!-- evil -->") || strings.Contains(md, "\x00") || strings.Contains(md, "\x07") {
		t.Fatalf("unsanitized HTML/control chars leaked:\n%s", md)
	}
	if !strings.Contains(md, "&lt;script&gt;alert(1)&lt;/script&gt;") {
		t.Fatalf("expected HTML-escaped script tag:\n%s", md)
	}
	if !strings.Contains(md, `\[click\](https://evil.example)`) {
		t.Fatalf("expected escaped markdown link:\n%s", md)
	}
	// Verify backtick wrapping handles embedded backticks and leading/trailing backticks.
	if !strings.Contains(md, "`` `field` ``") {
		t.Fatalf("expected space-padded double-backtick fence for `field`:\n%s", md)
	}
	// Verify table rows stay single-line and pipe-escaped.
	if !strings.Contains(md, `| `+"`bad\\|cell break`"+` | `+"`` `tick`\\|pipe ``"+` |`) {
		t.Fatalf("table cells not safely escaped:\n%s", md)
	}
	if !strings.Contains(md, `| `+"`RULE\\|PIPE NEWLINE`"+` | 1 | `+"``id`with`ticks\\|pipe``"+` |`) {
		t.Fatalf("breaking rules table cells not safely escaped:\n%s", md)
	}
}

func TestMarkdownTruncatesAt24KiBUTF8Safe(t *testing.T) {
	// Scenario A: many findings with multibyte UTF-8 characters.
	b := Brief{
		Version: 1,
		Gate:    "fail",
		Status:  "breaking",
		Base:    "0123456789abcdef",
		Head:    "fedcba9876543210",
		Scope:   "committed files only",
		Coverage: BriefCoverage{
			Contracts: 10,
			Breaking:  60,
			Routes:    "compared",
			Callers:   "base_revision",
		},
		Total:      60,
		Unknowns:   []string{"Static evidence only.", "Check deployed consumers."},
		NextAction: "Coordinate migration with all downstream teams.",
	}
	for i := range 60 {
		b.Findings = append(b.Findings, BriefFinding{
			ID:        fmt.Sprintf("finding-%03d", i),
			Kind:      "breaking",
			Rule:      "RESPONSE_FIELD_REMOVED",
			Operation: fmt.Sprintf("GET /v1/orders/%03d/日本語", i),
			Path:      fmt.Sprintf("services/orders/api-%03d.yaml", i),
			Field:     fmt.Sprintf("currency_code_%03d", i),
			Summary:   fmt.Sprintf("Response field %d removed — 互換性のない変更 🚀 %s", i, strings.Repeat("説明文→", 40)),
			Action:    fmt.Sprintf("Verify consumer %d with a complete payload before shipping. %s", i, strings.Repeat("手順 ", 20)),
			Evidence: []BriefEvidence{{
				Kind:      "caller",
				Consumer:  fmt.Sprintf("billing-%03d", i),
				Producer:  "orders",
				Operation: fmt.Sprintf("GET /v1/orders/%03d/日本語", i),
				Call:      fmt.Sprintf("services/billing/client_%03d.ts:%d", i, i+10),
			}},
		})
	}

	md := b.Markdown()
	if len(md) > maxMarkdownBytes {
		t.Fatalf("markdown exceeded 24 KiB cap: got %d bytes, max %d", len(md), maxMarkdownBytes)
	}
	if !utf8.ValidString(md) {
		t.Fatal("truncated markdown is not valid UTF-8")
	}
	if strings.Count(md, "<details") != 1 || strings.Count(md, "</details>") != 1 {
		t.Fatalf("unbalanced details tags: open=%d close=%d", strings.Count(md, "<details"), strings.Count(md, "</details>"))
	}
	if !strings.Contains(md, "report truncated to stay within the 24 KiB PR comment limit") {
		t.Fatalf("missing truncation notice in:\n%s", md[max(0, len(md)-400):])
	}
	if !strings.Contains(md, "**Next action:** Coordinate migration with all downstream teams.") {
		t.Fatalf("next action missing after structural truncation")
	}
	shownCount := strings.Count(md, "\n- **[BREAKING]** ")
	wantHeader := fmt.Sprintf("### Findings (showing %d of 60)", shownCount)
	if shownCount == 0 || shownCount >= 60 || !strings.Contains(md, wantHeader) {
		t.Fatalf("header count mismatch: shown=%d, expected %q", shownCount, wantHeader)
	}

	// Scenario B: adversarial giant single field triggering the final UTF-8 guard.
	huge := Brief{
		Gate:       "fail",
		Status:     "incomplete",
		GateReason: strings.Repeat("日本語テスト→", 5000),
		Unknowns:   []string{"Static evidence only."},
		NextAction: strings.Repeat("🚀", 2000),
	}
	mdHuge := huge.Markdown()
	if len(mdHuge) > maxMarkdownBytes {
		t.Fatalf("adversarial markdown exceeded cap: %d > %d", len(mdHuge), maxMarkdownBytes)
	}
	if !utf8.ValidString(mdHuge) {
		t.Fatal("adversarial truncated markdown is not valid UTF-8")
	}
	if strings.Count(mdHuge, "<details") != strings.Count(mdHuge, "</details>") {
		t.Fatalf("unbalanced details tags in adversarial output")
	}
}
