package localreview

import (
	"encoding/json"
	"fmt"
	"strconv"
	"strings"
	"unicode/utf8"
)

// DefaultMarkdownMarker is the HTML comment marker placed on line 1 of rendered
// review comments so CI workflows can find and update a single comment per PR.
const DefaultMarkdownMarker = "<!-- tessera-review -->"

const maxMarkdownBytes = 24 * 1024

type markdownMeta struct {
	Gate              string `json:"gate"`
	Status            string `json:"status"`
	BreakingChanges   int    `json:"breaking_changes"`
	ContractsCompared int    `json:"contracts_compared"`
}

// Markdown renders a bounded, GitHub-Flavored Markdown review summary suitable
// for pull request comments and job summaries using DefaultMarkdownMarker.
func (b Brief) Markdown() string {
	return b.MarkdownWithMarker(DefaultMarkdownMarker)
}

// MarkdownWithMarker renders a bounded, GitHub-Flavored Markdown review summary
// starting with marker on line 1. Invalid markers fall back to DefaultMarkdownMarker.
func (b Brief) MarkdownWithMarker(marker string) string {
	marker = sanitizeMarker(marker)

	meta := markdownMeta{
		Gate:              normalizeGate(b.Gate),
		Status:            normalizeStatus(b.Status),
		BreakingChanges:   max(0, b.Coverage.Breaking),
		ContractsCompared: max(0, b.Coverage.ContractsCompared),
	}
	metaBytes, _ := json.Marshal(meta)

	var prefix strings.Builder
	prefix.WriteString(marker)
	prefix.WriteByte('\n')
	prefix.WriteString("<!-- tessera-meta ")
	prefix.Write(metaBytes)
	prefix.WriteString(" -->\n\n")

	prefix.WriteString(verdictHeading(b))
	prefix.WriteString("\n\n")

	prefix.WriteString(renderSubtitle(b))
	prefix.WriteByte('\n')

	if b.Gate == "fail" && strings.TrimSpace(b.GateReason) != "" {
		prefix.WriteString("\n**Gate:** ")
		prefix.WriteString(mdText(b.GateReason))
		prefix.WriteByte('\n')
	}

	prefix.WriteByte('\n')
	prefix.WriteString(renderCoverageTable(b.Coverage))
	if c := b.Coverage; c.Contracts > 0 {
		fmt.Fprintf(&prefix, "\nCompared %d contract file(s) across revisions · %d added · %d removed · %d invalid\n", c.ContractsCompared, c.ContractsAdded, c.ContractsRemoved, c.Invalid)
	}
	if c := b.Coverage; c.SQLFiles > 0 {
		fmt.Fprintf(&prefix, "\nSQL review found %d advisory item(s) across %d column change(s) in %d tracked file(s). SQL does not affect the gate.\n", c.SQLFindings, c.SQLChanges, c.SQLFiles)
		if c.SQLPartial {
			prefix.WriteString("SQL coverage is partial.\n")
		}
	}

	rulesBlock := renderBreakingRules(b.BreakingRules, b.OtherRules)

	var nextActionBlock string
	if strings.TrimSpace(b.NextAction) != "" {
		nextActionBlock = "\n**Next action:** " + mdText(b.NextAction) + "\n"
	}

	// Reserve room for prefix, next action, and unknowns before filling findings.
	const truncationReserve = 160
	const headingReserve = 64

	prefixStr := prefix.String()
	// Cap unknowns to at most a quarter of remaining space when findings exist,
	// or all remaining space when there are no findings.
	remainingAfterCore := maxMarkdownBytes - len(prefixStr) - len(nextActionBlock)
	unknownsBudget := max(0, remainingAfterCore)
	if len(b.Findings) > 0 && unknownsBudget > 4096 {
		unknownsBudget = max(4096, unknownsBudget/3)
	}
	unknownsBlock := renderUnknowns(b.Status, b.Unknowns, unknownsBudget)
	footerStr := unknownsBlock + nextActionBlock

	includeRules := false
	if rulesBlock != "" && len(prefixStr)+len(rulesBlock)+len(footerStr)+headingReserve+truncationReserve <= maxMarkdownBytes {
		includeRules = true
	}

	var findingsSection string
	if len(b.Findings) > 0 {
		total := max(b.Total, len(b.Findings))
		usedBase := len(prefixStr) + len(footerStr)
		if includeRules {
			usedBase += len(rulesBlock)
		}
		findingsBudget := maxMarkdownBytes - usedBase - headingReserve - truncationReserve
		if findingsBudget < 0 {
			findingsBudget = 0
		}

		var rendered []string
		usedFindings := 0
		truncated := false
		for i, f := range b.Findings {
			item := renderFinding(f)
			if usedFindings+len(item) <= findingsBudget {
				rendered = append(rendered, item)
				usedFindings += len(item)
				continue
			}
			// If even the first finding is too large, try a compact single-bullet version.
			if i == 0 {
				compact := renderCompactFinding(f)
				if len(compact) <= findingsBudget {
					rendered = append(rendered, compact)
					usedFindings += len(compact)
					if len(b.Findings) > 1 {
						truncated = true
					}
					continue
				}
			}
			truncated = true
			break
		}

		shown := len(rendered)
		var fb strings.Builder
		fmt.Fprintf(&fb, "\n### Findings (showing %d of %d)\n\n", shown, total)
		for _, item := range rendered {
			fb.WriteString(item)
		}
		omitted := max(0, total-shown)
		if truncated {
			fmt.Fprintf(&fb, "\n_Showing %d of %d findings (%d omitted; report truncated to stay within the 24 KiB PR comment limit)._\n", shown, total, omitted)
		} else if b.Omitted > 0 {
			fmt.Fprintf(&fb, "\n_+%d additional finding(s) omitted._\n", b.Omitted)
		}
		findingsSection = fb.String()
	}

	var out strings.Builder
	out.WriteString(prefixStr)
	if includeRules {
		out.WriteString(rulesBlock)
	}
	out.WriteString(findingsSection)
	out.WriteString(footerStr)

	result := out.String()
	if len(result) > maxMarkdownBytes {
		result = truncateUTF8Safe(result, maxMarkdownBytes)
	}
	return result
}

func sanitizeMarker(marker string) string {
	const maxMarkerLen = 256
	if len(marker) < len("<!---->") || len(marker) > maxMarkerLen {
		return DefaultMarkdownMarker
	}
	if !strings.HasPrefix(marker, "<!--") || !strings.HasSuffix(marker, "-->") {
		return DefaultMarkdownMarker
	}
	for i := 0; i < len(marker); i++ {
		if marker[i] < 0x20 || marker[i] == 0x7f {
			return DefaultMarkdownMarker
		}
	}
	inner := marker[4 : len(marker)-3]
	if strings.Contains(inner, "-->") || strings.Contains(inner, "<!--") {
		return DefaultMarkdownMarker
	}
	return marker
}

func normalizeGate(gate string) string {
	switch gate {
	case "pass", "fail":
		return gate
	default:
		return "unknown"
	}
}

func normalizeStatus(status string) string {
	switch status {
	case "no_findings", "needs_review", "incomplete", "breaking":
		return status
	default:
		return "unknown"
	}
}

func verdictHeading(b Brief) string {
	var heading string
	switch {
	case b.Gate == "pass" && b.Status == "no_findings" && b.Coverage.TrackedEdits && b.Coverage.Contracts == 0:
		heading = "## Tessera Review: PASS — No API contracts compared"
	case b.Gate == "pass" && b.Status == "no_findings" && b.Coverage.ContractsAdded > 0 && b.Coverage.ContractsCompared == 0:
		heading = "## Tessera Review: PASS — Only new contracts validated"
	case b.Gate == "pass" && b.Status == "no_findings":
		heading = "## Tessera Review: PASS — No findings"
	case b.Gate == "pass" && b.Status == "needs_review":
		heading = "## Tessera Review: PASS — Needs review"
	case b.Gate == "pass" && b.Status == "incomplete":
		heading = "## Tessera Review: PASS — Incomplete checks"
	case b.Gate == "fail" && b.Status == "breaking":
		heading = "## Tessera Review: FAIL — Breaking changes detected"
	case b.Gate == "fail" && b.Status == "incomplete":
		heading = "## Tessera Review: FAIL — Incomplete checks"
	case b.Gate == "fail" && b.Status == "needs_review":
		heading = "## Tessera Review: FAIL — Review required"
	case b.Gate == "pass":
		heading = "## Tessera Review: PASS"
	default:
		heading = "## Tessera Review: FAIL"
	}
	if b.Freeze {
		heading += " (Freeze)"
	}
	return heading
}

func shortSHA(rev string) string {
	s := sanitizeSingleLine(rev)
	if len(s) <= 12 {
		return s
	}
	end := 12
	for end > 0 && !utf8.RuneStart(s[end]) {
		end--
	}
	return s[:end]
}

func renderSubtitle(b Brief) string {
	base := shortSHA(b.Base)
	if base == "" {
		base = "unknown"
	}
	target := "working tree"
	if head := shortSHA(b.Head); head != "" {
		target = mdCode(head, false)
	}
	line := "Comparing " + mdCode(base, false) + " → " + target
	if scope := mdText(b.Scope); scope != "" {
		line += " · Scope: " + scope
	}
	return line
}

func renderCoverageTable(c BriefCoverage) string {
	routeCell := "—"
	if s := sanitizeSingleLine(c.Routes); s != "" {
		routeCell = mdCode(s, true)
	}
	callerCell := "—"
	if s := sanitizeSingleLine(c.Callers); s != "" {
		callerCell = mdCode(s, true)
	}
	var sb strings.Builder
	if srv := sanitizeSingleLine(c.ServerConsumers); srv != "" {
		sb.WriteString("| Contracts | Breaking | Invalid | Missing routes | Go JSON groups (gaps) | Route check | Caller check | Server consumers |\n")
		sb.WriteString("| ---: | ---: | ---: | ---: | ---: | --- | --- | --- |\n")
		fmt.Fprintf(&sb, "| %d | %d | %d | %d | %d (%d) | %s | %s | %s |\n",
			c.Contracts, c.Breaking, c.Invalid, c.Missing, c.Groups, c.WireGaps, routeCell, callerCell, mdCode(srv, true))
		return sb.String()
	}
	sb.WriteString("| Contracts | Breaking | Invalid | Missing routes | Go JSON groups (gaps) | Route check | Caller check |\n")
	sb.WriteString("| ---: | ---: | ---: | ---: | ---: | --- | --- |\n")
	fmt.Fprintf(&sb, "| %d | %d | %d | %d | %d (%d) | %s | %s |\n",
		c.Contracts, c.Breaking, c.Invalid, c.Missing, c.Groups, c.WireGaps, routeCell, callerCell)
	return sb.String()
}

func renderBreakingRules(rules []BriefRule, other int) string {
	if len(rules) == 0 {
		return ""
	}
	var sb strings.Builder
	sb.WriteString("\n### Breaking Rules Summary\n\n")
	sb.WriteString("| Rule | Count | First finding |\n")
	sb.WriteString("| --- | ---: | --- |\n")
	for _, r := range rules {
		ruleCell := "—"
		if s := sanitizeSingleLine(r.Rule); s != "" {
			ruleCell = mdCode(s, true)
		}
		idCell := "—"
		if s := sanitizeSingleLine(r.FindingID); s != "" {
			idCell = mdCode(s, true)
		}
		fmt.Fprintf(&sb, "| %s | %d | %s |\n", ruleCell, r.Count, idCell)
	}
	if other > 0 {
		fmt.Fprintf(&sb, "\n_+%d other breaking rule(s)._\n", other)
	}
	return sb.String()
}

func safeKindLabel(kind string) string {
	k := strings.ToUpper(sanitizeSingleLine(kind))
	if k == "" {
		return "FINDING"
	}
	for i := 0; i < len(k); i++ {
		c := k[i]
		if !((c >= 'A' && c <= 'Z') || (c >= '0' && c <= '9') || c == '_' || c == '-') {
			return mdText(k)
		}
	}
	return k
}

func renderFindingHeader(f BriefFinding) string {
	var sb strings.Builder
	sb.WriteString("- **[")
	sb.WriteString(safeKindLabel(f.Kind))
	sb.WriteString("]**")
	if s := sanitizeSingleLine(f.Rule); s != "" {
		sb.WriteByte(' ')
		sb.WriteString(mdCode(s, false))
	}
	if s := sanitizeSingleLine(f.Operation); s != "" {
		sb.WriteString(" · ")
		sb.WriteString(mdCode(s, false))
	}
	if s := sanitizeSingleLine(f.Path); s != "" {
		sb.WriteString(" · ")
		sb.WriteString(mdCode(s, false))
	}
	if s := sanitizeSingleLine(f.Field); s != "" {
		sb.WriteString(" · field ")
		sb.WriteString(mdCode(s, false))
	}
	sb.WriteByte('\n')
	if s := mdText(f.Summary); s != "" {
		sb.WriteString("  ")
		sb.WriteString(s)
		sb.WriteByte('\n')
	}
	return sb.String()
}

func renderCompactFinding(f BriefFinding) string {
	var sb strings.Builder
	sb.WriteString(renderFindingHeader(f))
	if s := mdText(f.Action); s != "" {
		sb.WriteString("  - **Next step:** ")
		sb.WriteString(s)
		sb.WriteByte('\n')
	}
	return sb.String()
}

func renderFinding(f BriefFinding) string {
	var sb strings.Builder
	sb.WriteString(renderFindingHeader(f))

	for _, e := range f.Evidence {
		if line := renderEvidence(e); line != "" {
			sb.WriteString("  - ")
			sb.WriteString(line)
			sb.WriteByte('\n')
		}
	}

	if ft := f.FieldTest; ft != nil {
		dir := "old → new"
		if ft.Direction == "new_to_old" {
			dir = "new → old"
		}
		sb.WriteString("  - Synthetic field test (")
		sb.WriteString(dir)
		sb.WriteString("): ")
		if s := sanitizeSingleLine(ft.Payload); s != "" {
			sb.WriteString(mdCode(s, false))
		} else {
			sb.WriteString("—")
		}
		if s := sanitizeSingleLine(ft.Outcome); s != "" {
			sb.WriteString(" → ")
			sb.WriteString(mdCode(s, false))
		}
		sb.WriteString(" _(single-field check; verify with complete messages)_\n")
	}

	if ref := f.Reference; ref != nil && len(ref.Lines) > 0 {
		side := mdText(ref.Side)
		if side == "" {
			side = "contract"
		}
		lines := make([]string, len(ref.Lines))
		for i, n := range ref.Lines {
			lines[i] = strconv.Itoa(n)
		}
		label := "line"
		if len(lines) > 1 {
			label = "lines"
		}
		sb.WriteString("  - Unresolved `$ref` in ")
		sb.WriteString(side)
		sb.WriteString(" at ")
		sb.WriteString(label)
		sb.WriteByte(' ')
		sb.WriteString(strings.Join(lines, ", "))
		if ref.Omitted > 0 {
			fmt.Fprintf(&sb, " (+%d more)", ref.Omitted)
		}
		sb.WriteByte('\n')
	}

	if p := f.Partial; p != nil {
		cause := "duplicate paths"
		if p.Reason == "unresolved_schema" {
			cause = "paths with unresolved references"
		}
		fmt.Fprintf(&sb, "  - Provisional partial review (%d excluded %s; repair contract and rerun):\n", p.Excluded, cause)
		for _, h := range p.Hints {
			sb.WriteString("    - ")
			if s := sanitizeSingleLine(h.Rule); s != "" {
				sb.WriteString(mdCode(s, false))
			}
			if s := sanitizeSingleLine(h.Operation); s != "" {
				if sanitizeSingleLine(h.Rule) != "" {
					sb.WriteString(" · ")
				}
				sb.WriteString(mdCode(s, false))
			}
			if s := sanitizeSingleLine(h.Field); s != "" {
				sb.WriteString(" · field ")
				sb.WriteString(mdCode(s, false))
			}
			if s := mdText(h.Summary); s != "" {
				sb.WriteString(" — ")
				sb.WriteString(s)
			}
			if s := mdText(h.Test); s != "" {
				sb.WriteString(" · _Suggested test:_ ")
				sb.WriteString(s)
			}
			sb.WriteByte('\n')
		}
		if p.Omitted > 0 {
			fmt.Fprintf(&sb, "    - _+%d additional partial hint(s) omitted._\n", p.Omitted)
		}
	}

	if f.More > 0 {
		fmt.Fprintf(&sb, "  - _+%d more evidence item(s) omitted._\n", f.More)
	}

	if s := mdText(f.Action); s != "" {
		sb.WriteString("  - **Next step:** ")
		sb.WriteString(s)
		sb.WriteByte('\n')
	}

	return sb.String()
}

func renderEvidence(e BriefEvidence) string {
	var sb strings.Builder
	switch e.Kind {
	case "sql_add_column":
		return "Also added at " + mdCode(sanitizeSingleLine(e.Target), false)
	case "sql_reference", "sql_mapping", "sql_insert", "sql_update", "sql_select":
		label, at := "baseline", e.Base
		if e.Target != "" {
			label, at = "candidate", e.Target
		}
		return "Possible " + label + " " + mdText(strings.TrimPrefix(e.Kind, "sql_")) + " (" + mdText(e.FieldUsage) + ") at " + mdCode(sanitizeSingleLine(at), false)
	case "caller", "declaration", "queue_subscriber":
		label := "Caller"
		if e.Kind == "queue_subscriber" {
			label = "Possible queue subscriber"
		}
		if e.Kind == "declaration" {
			label = "Declaration"
		}
		sb.WriteString(label)
		appendServicePair(&sb, e.Consumer, e.Producer, e.Operation)
		if s := sanitizeSingleLine(e.Call); s != "" {
			sb.WriteString(" at ")
			sb.WriteString(mdCode(s, false))
		}
		if s := sanitizeSingleLine(e.Registration); s != "" {
			sb.WriteString(" (registration ")
			sb.WriteString(mdCode(s, false))
			sb.WriteByte(')')
		}
		if s := sanitizeSingleLine(e.Declaration); s != "" {
			sb.WriteString(" · declared in ")
			sb.WriteString(mdCode(s, false))
		}
		if s := sanitizeSingleLine(e.Provenance); s != "" {
			sb.WriteString(" · provenance: ")
			sb.WriteString(mdCode(s, false))
		}
		if s := sanitizeSingleLine(e.InterfaceID); s != "" {
			sb.WriteString(" · interface ")
			sb.WriteString(mdCode(s, false))
		}
		if e.ObservedCalls > 0 {
			fmt.Fprintf(&sb, " · observed calls: %d", e.ObservedCalls)
		}
		if len(e.UsedFields) > 0 {
			const maxShownFields = 5
			shown := e.UsedFields
			extra := 0
			if len(shown) > maxShownFields {
				extra = len(shown) - maxShownFields
				shown = shown[:maxShownFields]
			}
			formatted := make([]string, 0, len(shown))
			for _, field := range shown {
				if clean := sanitizeSingleLine(field); clean != "" {
					formatted = append(formatted, mdCode(clean, false))
				}
			}
			if len(formatted) > 0 {
				sb.WriteString(" · used fields: ")
				sb.WriteString(strings.Join(formatted, ", "))
				if extra > 0 {
					fmt.Fprintf(&sb, " (+%d more)", extra)
				}
			}
		}
		if s := sanitizeSingleLine(e.FieldUsage); s != "" {
			sb.WriteString(" · field usage: ")
			sb.WriteString(mdCode(s, false))
		}
		if e.PossibleRead.Location != "" || e.PossibleRead.Field != "" {
			sb.WriteString(" · possible read (unverified)")
			if s := sanitizeSingleLine(e.PossibleRead.Field); s != "" {
				sb.WriteString(": ")
				sb.WriteString(mdCode(s, false))
			}
			if s := sanitizeSingleLine(e.PossibleRead.Location); s != "" {
				sb.WriteString(" at ")
				sb.WriteString(mdCode(s, false))
			}
			if s := sanitizeSingleLine(e.PossibleRead.ClientCall); s != "" && s != e.PossibleRead.Body {
				sb.WriteString(" via ")
				sb.WriteString(mdCode(s, false))
			}
			if s := sanitizeSingleLine(e.PossibleRead.Body); s != "" {
				sb.WriteString(" (body ")
				sb.WriteString(mdCode(s, false))
				sb.WriteByte(')')
			}
		}

	case "operation":
		if s := sanitizeSingleLine(e.Operation); s != "" {
			sb.WriteString("Affected operation: ")
			sb.WriteString(mdCode(s, false))
		}

	case "candidate_call":
		if c := e.CandidateCall; c != nil {
			sb.WriteString("Updated client at ")
			sb.WriteString(mdCode(sanitizeSingleLine(c.Call), false))
			sb.WriteString(" · new registration at ")
			sb.WriteString(mdCode(sanitizeSingleLine(c.Registration), false))
		}

	case "candidate_read":
		if c := e.CandidateRead; c != nil {
			sb.WriteString("Possible updated read at ")
			sb.WriteString(mdCode(sanitizeSingleLine(c.Read.Location), false))
			sb.WriteString(" · added key at ")
			sb.WriteString(mdCode(sanitizeSingleLine(c.Key.Location), false))
		}

	case "test_reference":
		if s := sanitizeSingleLine(e.Target); s != "" {
			sb.WriteString("Changed test reference: ")
			sb.WriteString(mdCode(s, false))
		}

	case "field", "decode", "encode", "response", "handler", "custom_codec", "type_reference", "removed_json_tag":
		switch e.Kind {
		case "removed_json_tag":
			sb.WriteString("Removed tag ")
			sb.WriteString(mdCode(sanitizeSingleLine(e.JSONKey), false))
			sb.WriteString(" (wire effect unknown) on")
		case "type_reference":
			sb.WriteString("Type reference · target registration")
		case "custom_codec":
			if e.Changed {
				sb.WriteString("Changed custom method")
			} else {
				sb.WriteString("Custom method")
			}
			if e.Ambiguous {
				sb.WriteString(" (multiple declarations)")
			}
		case "response":
			sb.WriteString("Response decode")
		case "handler":
			sb.WriteString("Handler decode")
		case "decode":
			sb.WriteString("JSON decode")
		case "encode":
			sb.WriteString("JSON encode")
		default:
			sb.WriteString("Go field")
		}
		if s := sanitizeSingleLine(e.Symbol); s != "" {
			sb.WriteByte(' ')
			sb.WriteString(mdCode(s, false))
		}
		if t := e.Embedded; t != nil {
			sb.WriteString(" · matching tag on ")
			sb.WriteString(mdCode(sanitizeSingleLine(t.Symbol), false))
			sb.WriteString(" at ")
			sb.WriteString(mdCode(sanitizeSingleLine(t.Declaration), false))
			sb.WriteString(" · embedded at ")
			sb.WriteString(mdCode(sanitizeSingleLine(t.Embedding), false))
		}
		base := sanitizeSingleLine(e.Base)
		target := sanitizeSingleLine(e.Target)
		switch {
		case base != "" && target != "":
			sb.WriteString(" (")
			sb.WriteString(mdCode(base, false))
			sb.WriteString(" → ")
			sb.WriteString(mdCode(target, false))
			sb.WriteByte(')')
		case base != "":
			sb.WriteString(" (base ")
			sb.WriteString(mdCode(base, false))
			sb.WriteByte(')')
		case target != "":
			sb.WriteString(" (")
			sb.WriteString(mdCode(target, false))
			sb.WriteByte(')')
		}
		appendServicePair(&sb, e.Consumer, e.Producer, e.Operation)
		if s := sanitizeSingleLine(e.Call); s != "" {
			sb.WriteString(" · call ")
			sb.WriteString(mdCode(s, false))
		}
		if s := sanitizeSingleLine(e.Registration); s != "" {
			sb.WriteString(" · registration ")
			sb.WriteString(mdCode(s, false))
		}
		if s := sanitizeSingleLine(e.StrictAt); s != "" {
			sb.WriteString(" · DisallowUnknownFields ")
			sb.WriteString(mdCode(s, false))
		}
		if s := sanitizeSingleLine(e.Helper); s != "" {
			sb.WriteString(" · decoder helper ")
			sb.WriteString(mdCode(s, false))
		}
		if s := sanitizeSingleLine(e.Decode); s != "" {
			sb.WriteString(" · decode ")
			sb.WriteString(mdCode(s, false))
		}
		if s := sanitizeSingleLine(e.Encode); s != "" {
			sb.WriteString(" · encode ")
			sb.WriteString(mdCode(s, false))
		}

	default:
		kind := mdText(e.Kind)
		if kind == "" {
			kind = "Evidence"
		}
		sb.WriteString(kind)
		if s := sanitizeSingleLine(e.Symbol); s != "" {
			sb.WriteByte(' ')
			sb.WriteString(mdCode(s, false))
		}
		if s := sanitizeSingleLine(e.Target); s != "" {
			sb.WriteString(" at ")
			sb.WriteString(mdCode(s, false))
		}
		if s := sanitizeSingleLine(e.Base); s != "" {
			sb.WriteString(" (base ")
			sb.WriteString(mdCode(s, false))
			sb.WriteByte(')')
		}
		if s := sanitizeSingleLine(e.Operation); s != "" {
			sb.WriteString(" (")
			sb.WriteString(mdCode(s, false))
			sb.WriteByte(')')
		}
	}
	return sb.String()
}

func appendServicePair(sb *strings.Builder, consumer, producer, operation string) {
	c := sanitizeSingleLine(consumer)
	p := sanitizeSingleLine(producer)
	op := sanitizeSingleLine(operation)
	if c != "" && p != "" {
		sb.WriteByte(' ')
		sb.WriteString(mdCode(c, false))
		sb.WriteString(" → ")
		sb.WriteString(mdCode(p, false))
	} else if c != "" {
		sb.WriteByte(' ')
		sb.WriteString(mdCode(c, false))
	} else if p != "" {
		sb.WriteByte(' ')
		sb.WriteString(mdCode(p, false))
	}
	if op != "" {
		sb.WriteString(" (")
		sb.WriteString(mdCode(op, false))
		sb.WriteByte(')')
	}
}

func renderUnknowns(status string, unknowns []string, maxBytes int) string {
	if len(unknowns) == 0 {
		return ""
	}
	openTag := "\n<details>\n"
	if status == "incomplete" || len(unknowns) > 1 {
		openTag = "\n<details open>\n"
	}
	summary := fmt.Sprintf("<summary>Coverage &amp; unknowns (%d)</summary>\n\n", len(unknowns))
	closeTag := "\n</details>\n"
	const omitReserve = 64

	if len(openTag)+len(summary)+len(closeTag) > maxBytes {
		return ""
	}

	var body strings.Builder
	included := 0
	for _, u := range unknowns {
		line := "- " + mdText(u) + "\n"
		if len(openTag)+len(summary)+body.Len()+len(line)+omitReserve+len(closeTag) > maxBytes {
			break
		}
		body.WriteString(line)
		included++
	}
	if omitted := len(unknowns) - included; omitted > 0 {
		fmt.Fprintf(&body, "- _+%d more unknown(s) omitted._\n", omitted)
	}
	return openTag + summary + body.String() + closeTag
}

func sanitizeSingleLine(s string) string {
	var out strings.Builder
	out.Grow(len(s))
	lastSpace := true
	for i := 0; i < len(s); i++ {
		c := s[i]
		switch {
		case c == '\r' || c == '\n' || c == '\t' || c == ' ':
			if !lastSpace {
				out.WriteByte(' ')
				lastSpace = true
			}
		case c < 0x20 || c == 0x7f:
			continue
		default:
			out.WriteByte(c)
			lastSpace = false
		}
	}
	return strings.TrimSuffix(out.String(), " ")
}

func mdText(s string) string {
	s = sanitizeSingleLine(s)
	if s == "" {
		return ""
	}
	var out strings.Builder
	out.Grow(len(s))
	for i := 0; i < len(s); i++ {
		switch c := s[i]; c {
		case '&':
			out.WriteString("&amp;")
		case '<':
			out.WriteString("&lt;")
		case '>':
			out.WriteString("&gt;")
		case '\\', '`', '[', ']', '|', '*', '_', '~':
			out.WriteByte('\\')
			out.WriteByte(c)
		default:
			out.WriteByte(c)
		}
	}
	return out.String()
}

func mdCode(s string, inTable bool) string {
	s = sanitizeSingleLine(s)
	if inTable {
		s = strings.ReplaceAll(s, "|", `\|`)
	}
	maxRun, cur := 0, 0
	for i := 0; i < len(s); i++ {
		if s[i] == '`' {
			cur++
			if cur > maxRun {
				maxRun = cur
			}
		} else {
			cur = 0
		}
	}
	fence := strings.Repeat("`", maxRun+1)
	if s == "" || strings.HasPrefix(s, "`") || strings.HasSuffix(s, "`") || strings.HasPrefix(s, " ") || strings.HasSuffix(s, " ") {
		return fence + " " + s + " " + fence
	}
	return fence + s + fence
}

func truncateUTF8Safe(s string, limit int) string {
	if len(s) <= limit {
		return s
	}
	const notice = "\n\n_(Report truncated to stay within the 24 KiB limit.)_\n"
	const detailsClose = "\n</details>"

	// Reserve room for closing an open <details> block if needed, plus notice.
	cut := limit - len(notice) - len(detailsClose)
	if cut < 0 {
		cut = max(0, limit-len(notice))
	}
	for cut > 0 && !utf8.RuneStart(s[cut]) {
		cut--
	}
	prefix := s[:cut]
	// Prefer cutting at a newline to avoid splitting a markdown token mid-line.
	if nl := strings.LastIndexByte(prefix, '\n'); nl > cut/2 {
		prefix = prefix[:nl]
	}
	if strings.Count(prefix, "<details") > strings.Count(prefix, "</details>") {
		prefix += detailsClose
	}
	out := prefix + notice
	if len(out) > limit {
		end := limit
		for end > 0 && !utf8.RuneStart(out[end]) {
			end--
		}
		out = out[:end]
	}
	return out
}
