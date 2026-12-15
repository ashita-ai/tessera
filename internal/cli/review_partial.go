package cli

import (
	"errors"
	"fmt"
	"io"
	"regexp"
	"strconv"
	"strings"

	"github.com/ashita-ai/tessera/internal/domain"
	"github.com/ashita-ai/tessera/internal/engine/openapi"
)

// Keep diagnostics separate from Diff. A reduced document can never supply
// a verdict, count as a verified break, or authorize a watch notification.
type referenceSites struct {
	Side    string `json:"side"`
	Lines   []int  `json:"lines"`
	Omitted int    `json:"omitted,omitempty"`
}

func (f *reviewFile) diagnoseOpenAPI(err error, before, after string) {
	if errors.As(err, &f.emptyRange) {
		return
	}
	if before != "" && after != "" && duplicateLines.MatchString(err.Error()) {
		f.Partial = diagnoseDuplicatePaths(before, after)
		return
	}
	baseline := strings.HasPrefix(err.Error(), "parse old ")
	lines, changes, n := openapi.DiagnoseMissingSchema(before, after, err, baseline)
	if len(lines) == 0 {
		return
	}
	side := "candidate"
	if baseline {
		side = "baseline"
	}
	const limit = 5
	f.Reference = &referenceSites{Side: side, Lines: lines[:min(len(lines), limit)], Omitted: max(0, len(lines)-limit)}
	f.Partial = partialChanges(changes, n)
	if f.Partial != nil {
		f.Partial.Reason = "unresolved_schema"
	}
}

type partialReview struct {
	Reason   string `json:"reason,omitempty"`
	all      []partialHint
	Excluded int           `json:"excluded_paths"`
	Hints    []partialHint `json:"hints"`
	Omitted  int           `json:"omitted_hints,omitempty"`
	Filtered int           `json:"filtered_hints,omitempty"`
	Next     int           `json:"next_offset,omitempty"`
}

type partialHint struct {
	Rule      string `json:"rule"`
	Operation string `json:"operation"`
	Field     string `json:"field_path,omitempty"`
	Summary   string `json:"summary"`
	Test      string `json:"suggested_test,omitempty"`
}

// A rejected document may contain private values. Only show coordinates,
// stable rule names and simple numeric bounds, never raw error strings,
// patterns, enumerations, URLs or examples in agent diagnostics.
var hintBound = regexp.MustCompile(`^(unbounded|-?[0-9]{1,16}(\.[0-9]{1,12})?)$`)
var hintField = regexp.MustCompile(`^[[:alnum:]_.$\[\]-]{1,128}$`)

func diagnoseDuplicatePaths(before, after string) *partialReview {
	return partialChanges(openapi.CompareUnambiguousPaths(before, after))
}

func partialChanges(changes []domain.DiffChange, n int) *partialReview {
	if n == 0 || len(changes) == 0 {
		return nil
	}
	result := &partialReview{Excluded: n}
	for _, ch := range changes {
		if ch.Operation == "" || !safeContextHit(contextHit{Producer: "local", Operation: ch.Operation}) {
			result.Filtered++
			continue
		}
		item := partialHint{Operation: ch.Operation, Rule: ch.Code, Summary: hintSummary(ch), Test: boundaryTest(ch)}
		if hintField.MatchString(ch.FieldPath) {
			item.Field = ch.FieldPath
		}
		result.all = append(result.all, item)
	}
	if len(result.all) == 0 {
		return nil
	}
	return result.page(5, 0)
}

// Page only displayable hints. Keep unsafe coordinates out of counts used
// to advance the cursor, including when they precede the first safe hint.
func (p partialReview) page(limit, offset int) *partialReview {
	p.Hints, p.Next = reviewPage(p.all, limit, offset)
	p.Omitted = len(p.all) - len(p.Hints) + p.Filtered
	return &p
}

// Suggest adjacent sizes, never an executable payload. Other constraints
// can still reject either case, so compare both implementations in isolation.
func boundaryTest(ch domain.DiffChange) string {
	if ch.Code != "REQUEST_CONSTRAINT_TIGHTENED" || !hintField.MatchString(ch.FieldPath) || len(ch.FieldPath) > 80 {
		return ""
	}
	limit, err := strconv.ParseUint(ch.NewValue, 10, 32)
	if err != nil || limit > 10000 {
		return ""
	}
	bound := ch.Path[strings.LastIndexByte(ch.Path, '.')+1:]
	var unit string
	switch bound {
	case "maxLength", "minLength":
		unit = "characters"
	case "maxItems", "minItems":
		unit = "items"
	default:
		return ""
	}
	low := limit
	if strings.HasPrefix(bound, "min") {
		if low == 0 {
			return ""
		}
		low--
	}
	return fmt.Sprintf("Compare both versions locally with %d and %d %s in %s.", low, low+1, unit, ch.FieldPath)
}

func hintSummary(ch domain.DiffChange) string {
	if strings.HasSuffix(ch.Code, "_CONSTRAINT_TIGHTENED") && hintBound.MatchString(ch.OldValue) && hintBound.MatchString(ch.NewValue) {
		bound := ch.Path[strings.LastIndexByte(ch.Path, '.')+1:]
		switch bound {
		case "maxLength", "minLength", "maxItems", "minItems", "maxProperties", "minProperties", "minimum", "maximum", "exclusiveMinimum", "exclusiveMaximum":
			return fmt.Sprintf("%s %s → %s", bound, ch.OldValue, ch.NewValue)
		}
	}
	return strings.ToLower(strings.ReplaceAll(ch.Code, "_", " "))
}

func (p *partialReview) print(w io.Writer) {
	if p == nil {
		return
	}
	cause := "duplicate paths"
	if p.Reason == "unresolved_schema" {
		cause = "paths with unresolved references"
	}
	fmt.Fprintf(w, "  Possible changes outside %s (%d excluded). Repair the contract and compare again.\n", cause, p.Excluded)
	for _, h := range p.Hints {
		fmt.Fprintf(w, "    %s  %s  %s\n", h.Operation, h.Field, h.Summary)
		if h.Test != "" {
			fmt.Fprintf(w, "      %s\n", h.Test)
		}
	}
	if p.Omitted > 0 {
		fmt.Fprintf(w, "    %d additional hints omitted.\n", p.Omitted)
	}
}
