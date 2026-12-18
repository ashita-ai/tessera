// Package wire compares the JSON fields of matching Go structs without
// compiling source or resolving dependencies outside the supplied package.
package wire

import (
	"cmp"
	"fmt"
	"maps"
	"slices"
	"strings"
	"unicode"
)

type Result struct {
	// Additions alone are compatible with ordinary encoding/json readers.
	// The review layer can pair them with strict baseline decoder evidence.
	Additions []Change `json:"-"`
	Changes   []Change `json:"changes,omitempty"`
	Issues    []Issue  `json:"issues,omitempty"`
}

// Change describes a JSON key. Field is the old Go field name unless the
// key was added, in which case PreviousLocation identifies the old type.
// A candidate rename is a hypothesis.
type Change struct {
	Package          string `json:"package"`
	Type             string `json:"type"`
	Field            string `json:"field"`
	Before           string `json:"before"`
	After            string `json:"after,omitempty"`
	Location         string `json:"location"`
	PreviousLocation string `json:"previous_location"`
	Kind             string `json:"kind"`
	BeforeShape      string `json:"before_shape,omitempty"`
	AfterShape       string `json:"after_shape,omitempty"`
	Candidate        bool   `json:"candidate,omitempty"`
}

// Issue explains why a package or message could not be compared reliably.
type Issue struct {
	Embedding   *EmbeddedSource `json:"-"`
	RemovedTags []RemovedTag    `json:"removed_tags,omitempty"`
	Type        string          `json:"-"`
	TypeEnd     int             `json:"-"`
	Location    string          `json:"location"`
	Message     string          `json:"message"`
	Codecs      []CodecMethod   `json:"codecs,omitempty"`
}

// Compare takes two versions of one Go package, keyed by source path. Files
// may move within the package. At least one version of a struct must have an
// explicit JSON tag to distinguish wire models from ordinary implementation
// details. The comparison is about Go keys and shapes, not observed traffic.
func Compare(before, after map[string][]byte) Result {
	return (*ParseCache)(nil).Compare(before, after)
}

// Compare reuses unchanged source declarations between comparisons.
// A nil receiver performs an independent comparison.
func (cache *ParseCache) Compare(before, after map[string][]byte) Result {
	return cache.CompareWithImports(before, after, nil)
}

// StableImport compares a tracked package across two revisions of the
// same Go module. Missing or uncertain inputs return nil.
type StableImport func(EmbeddedSource) *StablePackage

// CompareWithImports also compares the named fields of wrappers whose
// one imported embedding contributes a known, disjoint set of keys.
func (cache *ParseCache) CompareWithImports(before, after map[string][]byte, stable StableImport) Result {
	var result Result
	old := parsePackage(cache, before, "baseline", &result)
	next := parsePackage(cache, after, "current", &result)
	if old == nil || next == nil || old.name != next.name {
		return result
	}
	for _, name := range slices.Sorted(maps.Keys(old.types)) {
		if next.types[name] == nil || (!old.tagged[name] && !next.tagged[name]) {
			continue
		}
		a, b := old.message(name), next.message(name)
		if a.problem != "" || b.problem != "" {
			methods := compareCodecs(old, next, name)
			codecChanged := len(methods) > 0 && methods[0].Changed
			if !codecChanged && a.problem == b.problem && a.problem != duplicateType && declaration(old.types[name]) == declaration(next.types[name]) {
				continue // An unrelated edit in a package with a custom codec.
			}
			if stable != nil && a.problem == embedProblem && b.problem == embedProblem && len(methods) == 0 {
				if left, right, ok := disjointFields(old, next, name, stable); ok {
					compareFields(&result, old.name, name, left, right)
					continue
				}
			}
			issue := Issue{
				Location: cmp.Or(b.location, a.location),
				Type:     name,
				TypeEnd:  next.files.PositionFor(next.types[name].End(), false).Line,
				Codecs:   methods,
				Message:  "Skipped " + name + ": " + cmp.Or(b.problem, a.problem),
			}
			if a.problem == embedProblem || b.problem == embedProblem || len(methods) > 0 {
				issue.RemovedTags = removedTags(old, next, name)
				if len(issue.RemovedTags) > 0 && len(methods) == 0 {
					issue.Embedding = next.importedEmbedding(name)
				}
			}
			result.Issues = append(result.Issues, issue)
			continue
		}
		compareFields(&result, old.name, name, a, b)
	}
	return result
}

type field struct {
	constraint                 constraint
	name, key, shape, location string
}

type message struct {
	location, problem string
	fields            map[string]field  // JSON key to visible field
	folded            map[string]string // first declaration wins on a folded match
	ignored           map[string]string // ignored Go field to source location
}

// encoding/json prefers exact names but also accepts case-insensitive names.
// Never infer a rename solely from a change in capitalization.
func foldKey(key string) string {
	return strings.Map(func(r rune) rune {
		// SimpleFold cycles through each equivalence class in sorted order.
		// The smallest rune represents every spelling, including ſ and K.
		for {
			next := unicode.SimpleFold(r)
			if next <= r {
				return next
			}
			r = next
		}
	}, key)
}

func (m message) lookup(key string) (field, bool) {
	if f, ok := m.fields[key]; ok {
		return f, true
	}
	f, ok := m.fields[m.folded[foldKey(key)]]
	return f, ok
}

func compareFields(result *Result, pkg, name string, a, b message) {
	added := map[string]field{}
	for key, f := range b.fields {
		if _, kept := a.lookup(key); !kept {
			added[f.name] = f
		}
	}
	var lost []int
	// A folded match can still lose data if two distinct historical keys
	// now land on the same field. Neither key is unknown in that case.
	matched := map[string]string{}
	for _, key := range slices.Sorted(maps.Keys(a.fields)) {
		from := a.fields[key]
		change := Change{
			Package: pkg, Type: name, Field: from.name, Before: key, BeforeShape: from.shape,
			PreviousLocation: from.location, Location: b.location,
		}
		if to, kept := b.lookup(key); kept {
			if previous, seen := matched[to.key]; !seen {
				matched[to.key] = key
			} else if previous != "" {
				result.Issues = append(result.Issues, Issue{
					Location: to.location,
					Message:  fmt.Sprintf("JSON keys %q and %q both decode into %s.%s. One value can overwrite the other.", previous, key, name, to.name),
				})
				matched[to.key] = "" // one warning per destination
			}
			beforeShape, afterShape, changed := changedShape(from, to)
			if !changed {
				continue
			}
			change.Kind = "shape_changed"
			change.BeforeShape = beforeShape
			change.After, change.AfterShape, change.Location = to.key, afterShape, to.location
		} else if location := b.ignored[from.name]; location != "" {
			change.Kind, change.Location = "ignored", location
		} else if to, ok := added[from.name]; ok {
			change.Kind = "renamed"
			change.After, change.AfterShape, change.Location = to.key, to.shape, to.location
			delete(added, from.name)
		} else {
			change.Kind = "removed"
			lost = append(lost, len(result.Changes))
		}
		result.Changes = append(result.Changes, change)
	}
	if len(lost) == 0 {
		for _, fieldName := range slices.Sorted(maps.Keys(added)) {
			to := added[fieldName]
			result.Additions = append(result.Additions, Change{
				Kind: "added", Package: pkg, Type: name, Field: to.name, After: to.key, AfterShape: to.shape,
				PreviousLocation: a.location, Location: to.location,
			})
		}
		return
	}
	// Preserve definite removals when multiple replacements are plausible.
	if len(lost) != 1 || len(added) != 1 {
		return
	}
	change := &result.Changes[lost[0]]
	for _, to := range added {
		if change.BeforeShape != "" && to.shape != "" && !incompatible(change.BeforeShape, to.shape) {
			change.Kind, change.Candidate = "renamed", true
			change.After, change.AfterShape, change.Location = to.key, to.shape, to.location
		}
	}
}
