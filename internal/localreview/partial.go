package localreview

import (
	"errors"
	"fmt"
	"regexp"
	"strconv"
	"strings"

	"github.com/ashita-ai/tessera/internal/domain"
	"github.com/ashita-ai/tessera/internal/engine/openapi"
	"gopkg.in/yaml.v3"
)

// DocumentIssue points to one validation blocker anywhere in the file.
// The queried operation may be unrelated. Keep raw diagnostics, keys and
// reference strings out of the projected source indexes.
type DocumentIssue struct {
	Kind    string `json:"kind"`
	Lines   []int  `json:"lines"`
	Omitted int    `json:"omitted,omitempty"`
}

const checkDocumentIssue = "Check document_issue.lines in the contract. The blocker can be elsewhere in the file. Validate the whole document again before checking compatibility."

func openAPIIssue(raw string, err error) *DocumentIssue {
	if err == nil {
		return nil
	}
	var mapping *yaml.TypeError
	if errors.As(err, &mapping) {
		if lines := duplicateLines.FindStringSubmatch(mapping.Error()); lines != nil {
			first, _ := strconv.Atoi(lines[2])
			second, _ := strconv.Atoi(lines[1])
			return &DocumentIssue{Kind: "duplicate_key", Lines: []int{first, second}}
		}
		return nil
	}
	// Without a baseline the reference diagnostic only locates sites.
	var file File
	file.diagnoseOpenAPI(err, "", raw)
	if ref := file.Reference; ref != nil {
		kind := ref.Kind
		if kind == "" {
			kind = "unresolved_schema"
		}
		return &DocumentIssue{Kind: kind, Lines: ref.Lines, Omitted: ref.Omitted}
	}
	return nil
}

// Keep diagnostics separate from Diff. A reduced document can never supply
// a verdict, count as a verified break, or authorize a watch notification.
type ReferenceSites struct {
	sibling string
	Kind    string `json:"kind,omitempty"`

	Side    string `json:"side"`
	Lines   []int  `json:"lines"`
	Omitted int    `json:"omitted,omitempty"`
}

func (f *File) diagnoseOpenAPI(err error, before, after string) {
	if errors.As(err, &f.emptyRange) {
		return
	}
	if before != "" && after != "" && duplicateLines.MatchString(err.Error()) {
		f.Partial = diagnoseDuplicatePaths(before, after)
		return
	}
	baseline := strings.HasPrefix(err.Error(), "parse old ")
	lines, changes, n := openapi.DiagnoseMissingSchema(before, after, err, baseline)
	side, raw := "candidate", after
	if baseline {
		side, raw = "baseline", before
	}
	var sibling string
	if len(lines) == 0 {
		sibling, lines = openapi.SiblingReferenceSites(raw, err)
		if len(lines) == 0 {
			return
		}
	}
	const limit = 5
	f.Reference = &ReferenceSites{Side: side, Lines: lines[:min(len(lines), limit)], Omitted: max(0, len(lines)-limit)}
	if sibling != "" {
		f.Reference.sibling = sibling
		f.Reference.Kind = "sibling_component"
		return
	}
	f.Partial = partialChanges(changes, n)
	if f.Partial != nil {
		f.Partial.Reason = "unresolved_schema"
	}
}

type PartialReview struct {
	Reason   string `json:"reason,omitempty"`
	all      []PartialHint
	Excluded int           `json:"excluded_paths"`
	Hints    []PartialHint `json:"hints"`
	Omitted  int           `json:"omitted_hints,omitempty"`
	Filtered int           `json:"filtered_hints,omitempty"`
	Next     int           `json:"next_offset,omitempty"`
}

type PartialHint struct {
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

func diagnoseDuplicatePaths(before, after string) *PartialReview {
	return partialChanges(openapi.CompareUnambiguousPaths(before, after))
}

func partialChanges(changes []domain.DiffChange, n int) *PartialReview {
	if n == 0 || len(changes) == 0 {
		return nil
	}
	result := &PartialReview{Excluded: n}
	for _, ch := range changes {
		if ch.Operation == "" || !safeContextHit(ContextHit{Producer: "local", Operation: ch.Operation}) {
			result.Filtered++
			continue
		}
		item := PartialHint{Operation: ch.Operation, Rule: ch.Code, Summary: hintSummary(ch), Test: boundaryTest(ch)}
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
func (p PartialReview) page(limit, offset int) *PartialReview {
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
