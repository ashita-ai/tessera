package localreview

import (
	"bytes"
	"context"
	"fmt"
	"io/fs"
	"path"
	"slices"
	"strings"

	"github.com/ashita-ai/tessera/internal/discovery"
	"github.com/ashita-ai/tessera/internal/sqluse"
)

type SQLReview struct {
	Files    int                   `json:"files"`
	Changes  int                   `json:"column_changes"`
	Partial  bool                  `json:"partial,omitempty"`
	Baseline discovery.SQLCoverage `json:"baseline,omitzero"`
	Findings []SQLFinding          `json:"findings"`
}

type SQLFinding struct {
	Definitions   []string  `json:"baseline_declarations,omitempty"`
	Path          string    `json:"path"`
	Relation      string    `json:"relation"`
	Column        string    `json:"column"`
	Change        string    `json:"change"`
	Uses          []SQLSite `json:"possible_baseline_uses,omitempty"`
	OtherOrder    string    `json:"other_order_path,omitempty"`
	AlsoAdded     []string  `json:"other_additions,omitempty"`
	CandidateUses []SQLSite `json:"possible_candidate_uses,omitempty"`
}

type migration struct {
	file string
	sqluse.Change
}

// Compare only forward actions in edited, tracked scripts. The source for
// existing clients comes from the old revision. For a new column also
// check edited clients in the candidate. No database or migration tool runs.
func (r *Report) reviewSQL(ctx context.Context, dir string) {
	var edits gitEdits
	files := map[string]bool{}
	scan := SQLReview{Findings: []SQLFinding{}}
	for _, e := range r.edits {
		if e.after == "" || !discovery.SQLSourcePath(e.name) || path.Ext(e.name) != ".sql" || strings.HasSuffix(e.name, ".down.sql") {
			continue
		}
		scan.Files++
		if len(edits) >= 128 || !validImpactFile(e.name) {
			scan.Partial = true
			continue
		}
		edits = append(edits, e)
		files[e.name] = true
		if e.before != "" {
			files[e.oldName] = true
		}
	}
	if scan.Files == 0 {
		return
	}
	r.SQL = &scan
	if len(edits) == 0 {
		return
	}
	// Select edited blobs before opening the corpus. Most edits to
	// queries and data leave the DDL unchanged.
	selected := func(file string) bool { return files[file] }
	var migrations []migration
	err := withSelectedSnapshot(ctx, dir, r.BaseCommit, selected, func(base fs.FS) error {
		compare := func(head fs.FS) error {
			for _, e := range edits {
				if err := ctx.Err(); err != nil {
					return err
				}
				var before []byte
				if e.before != "" {
					before = discovery.ReadSQLSource(base, e.oldName)
					if before == nil {
						scan.Partial = true
						continue
					}
				}
				after := discovery.ReadSQLSource(head, e.name)
				if after == nil {
					scan.Partial = true
					continue
				}
				changes, ok := sqluse.Changes(string(before), string(after))
				if !ok {
					scan.Partial = true
					continue
				}
				scan.Changes += len(changes)
				for _, change := range changes {
					if len(migrations) >= 32 {
						scan.Partial = true
						break
					}
					migrations = append(migrations, migration{e.name, change})
				}
			}
			return nil
		}
		if r.HeadCommit != "" {
			return withSelectedSnapshot(ctx, dir, r.HeadCommit, selected, compare)
		}
		return (&Project{dir: dir}).localTree(ctx, "", compare)
	})
	if err != nil {
		scan.Partial = true
		return
	}
	if len(migrations) == 0 {
		return
	}
	var known map[sqluse.Target]bool
	err = withSelectedSnapshot(ctx, dir, r.BaseCommit, discovery.SQLSourcePath, func(base fs.FS) error {
		known = scan.findUses(ctx, base, migrations)
		return ctx.Err()
	})
	if err != nil {
		scan.Partial = true
		return
	}
	r.reviewNewSQLUses(ctx, dir, migrations, known)
	scan.checkSQLOrder()
}

// Parse only sites with a relevant relation name and scan each distinct
// relation/column pair once per file. Cap retained evidence independently
// of the MCP page size, and surface every cut-off.
func (s *SQLReview) findUses(ctx context.Context, tree fs.FS, changes []migration) map[sqluse.Target]bool {
	known := map[sqluse.Target]bool{}
	names := map[sqluse.Target][]byte{}
	for _, m := range changes {
		_, name, qualified := strings.Cut(m.Relation, ".")
		if !qualified {
			name = m.Relation
		}
		names[m.Target] = []byte(strings.ToLower(name))
	}
	uses := map[sqluse.Target][]SQLSite{}
	declarations := map[sqluse.Target][]string{}
	s.Baseline = discovery.SQLFiles(ctx, tree, func(file string, data []byte) bool {
		if !validImpactFile(file) {
			return false
		}
		lower := bytes.ToLower(data)
		complete := true
		for key, name := range names {
			if !bytes.Contains(lower, name) {
				continue
			}
			ok := discovery.SQLReferences(file, data, key, func(site sqluse.Site) {
				if site.NamedColumn() && site.Kind != "drop_column" {
					known[key] = true
				}
				switch site.Kind {
				case "declare":
					if len(declarations[key]) < 3 {
						declarations[key] = append(declarations[key], fmt.Sprintf("%s:%d", file, site.Line))
					}
					return
				case "select", "insert", "reference", "update", "mapping":
				default:
					return
				}
				if len(uses[key]) >= 256 {
					s.Partial = true
					return
				}
				site.Relation = sqluse.Identifier(site.Relation)
				uses[key] = append(uses[key], SQLSite{file, site})
			})
			complete = complete && ok
		}
		return complete
	})
	for _, m := range changes {
		f := SQLFinding{Path: fmt.Sprintf("%s:%d", m.file, m.Line), Relation: sqluse.Identifier(m.Relation), Column: sqluse.Identifier(m.Column), Change: m.Kind}
		for _, ref := range uses[m.Target] {
			if m.Kind == sqluse.Rewritten && migrationScript(ref.File) {
				continue
			}
			if m.Relevant(ref.Site) {
				f.Uses = append(f.Uses, ref)
			}
		}
		if len(f.Uses) > 0 {
			f.Definitions = declarations[m.Target]
			slices.SortFunc(f.Uses, compareSQLSites)
			f.Uses = slices.Compact(f.Uses)
			s.Findings = append(s.Findings, f)
		}
	}
	return known
}

// Do not advise moving either side first when both upgrades have
// prerequisites. Keep the warning even on a one-item MCP page.
func (s *SQLReview) checkSQLOrder() {
	for i, f := range s.Findings {
		if f.Change != newColumnUse {
			continue
		}
		for j, other := range s.Findings {
			if other.Relation == f.Relation && other.Change != newColumnUse {
				if s.Findings[i].OtherOrder == "" {
					s.Findings[i].OtherOrder = other.Path
				}
				if s.Findings[j].OtherOrder == "" {
					s.Findings[j].OtherOrder = f.Path
				}
			}
		}
	}
}

func (f SQLFinding) Description() (rule, summary, action string) {
	rule, summary, action = f.description()
	if f.OtherOrder != "" {
		action = "Check both orders. Stage changes to preserve old queries and values. " + action
	}
	if len(f.Definitions) > 1 {
		summary += " " + sqlAmbiguity
	}
	if len(f.AlsoAdded) > 0 {
		summary += " Several scripts add this name. Verify which databases they apply to."
	}
	return
}

func (f SQLFinding) description() (rule, summary, action string) {
	name := f.Relation + "." + f.Column
	switch f.Change {
	case newColumnUse:
		return "SQL_NEW_COLUMN_USE", "The proposed client names " + name + " added by this migration.", "Run the proposed query on the previous schema before deploying it. Test the previous client after migration too, including any backfilled values."
	case sqluse.Rewritten:
		return "SQL_BACKFILL_REWRITE", "While filling a new column, this UPDATE also assigns " + name + " using CASE. A baseline query selects it.", "Run the old reader on migrated rows on both sides of the condition. Assert the returned values and the action the reader chooses."
	case sqluse.Added:
		return "SQL_POSITIONAL_INSERT", "Adding " + name + " may change the value count for baseline inserts.", "Run the old insert on the migrated schema and verify each stored value. Supply an explicit column list before extending the table."
	case sqluse.Renamed:
		return "SQL_COLUMN_RENAMED", "Baseline clients may still use " + name + " after this rename.", "Test the baseline queries against the renamed column and new queries against the old schema. Keep both names usable during a rolling upgrade."
	default:
		return "SQL_COLUMN_REMOVED", "Removing " + name + " may affect baseline clients.", "Run baseline statements on the migrated schema. Check result shapes and stored values. Retire dependent client versions before dropping the column."
	}
}

func (b *Brief) sqlReview(scan *SQLReview) {
	if scan == nil {
		return
	}
	b.Coverage.SQLFiles = scan.Files
	b.Coverage.SQLChanges = scan.Changes
	b.Coverage.SQLFindings = len(scan.Findings)
	b.Coverage.SQLPartial = scan.Partial || scan.Baseline.Truncated || scan.Baseline.Partial+scan.Baseline.Skipped > 0
	if b.Coverage.SQLPartial {
		b.Unknowns = append(b.Unknowns, "SQL source coverage is partial. Check skipped statements, files and scan limits.")
	}
	if scan.Changes > 0 || scan.Partial {
		b.Unknowns = append(b.Unknowns, "SQL evidence identifies possible clients in the base or target revision. Verify database identity, migration order and active versions independently. SQL does not affect the gate.")
	}
	for i := range scan.Findings {
		item := &scan.Findings[i]
		rule, summary, action := item.Description()
		f := BriefFinding{priority: advisory, Kind: "sql", Rule: rule, Path: item.Path, Field: item.Column, Summary: summary, Action: action, sql: item, OtherOrderPath: briefText(item.OtherOrder)}
		if len(item.Definitions) > 1 {
			f.SQLDefinitions = item.Definitions
		}
		for _, u := range item.Uses {
			b.evidence(&f, BriefEvidence{Kind: "sql_" + u.Kind, Symbol: u.Relation, FieldUsage: u.Evidence, Base: fmt.Sprintf("%s:%d", u.File, u.Line)})
		}
		for e := range item.candidateEvidence {
			b.evidence(&f, e)
		}
		b.add(f, item.Relation, item.Column)
	}
}
