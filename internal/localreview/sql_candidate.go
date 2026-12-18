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

const newColumnUse = "new_column_use"

// A candidate can fail on the previous schema even when no old INSERT
// depends on column order. Require a named column on a changed query line.
// Skip columns already seen in the baseline and migrations' own writes.
func (r *Report) reviewNewSQLUses(ctx context.Context, dir string, changes []migration, known map[sqluse.Target]bool) {
	var additions []migration
	// A checked-in schema and a migration may add the same column.
	// Look up its callers once and retain every candidate DDL location.
	paths := map[sqluse.Target][]string{}
	scripts := map[string]bool{}
	for _, m := range changes {
		scripts[m.file] = true
		if m.Kind == sqluse.Added && !known[m.Target] {
			if len(paths[m.Target]) == 0 {
				additions = append(additions, m)
			}
			paths[m.Target] = append(paths[m.Target], fmt.Sprintf("%s:%d", m.file, m.Line))
		}
	}
	if len(additions) == 0 {
		return
	}
	var files []string
	for _, e := range r.edits {
		if e.after == "" || scripts[e.name] || !discovery.SQLSourcePath(e.name) || migrationScript(e.name) {
			continue
		}
		if !validImpactFile(e.name) || len(files) >= 256 {
			r.SQL.Partial = true
			continue
		}
		files = append(files, e.name)
	}
	if len(files) == 0 {
		return
	}
	uses := map[sqluse.Target][]SQLSite{}
	lines := map[string][]int{}
	visit := func(tree fs.FS) error {
		left := 64 << 20
		for _, file := range files {
			if err := ctx.Err(); err != nil {
				return err
			}
			data := discovery.ReadSQLSource(tree, file)
			if data == nil {
				r.SQL.Partial = true
				continue
			}
			left -= len(data)
			if left < 0 {
				r.SQL.Partial = true
				break
			}
			if path.Ext(file) == ".sql" {
				ddl := false
				if !sqluse.Definitions(string(data), func(sqluse.Definition) { ddl = true }) {
					r.SQL.Partial = true
					continue
				}
				if ddl {
					continue
				}
			}
			lower := bytes.ToLower(data)
			for _, m := range additions {
				if !bytes.Contains(lower, []byte(strings.ToLower(m.Column))) {
					continue
				}
				ok := discovery.SQLReferences(file, data, m.Target, func(site sqluse.Site) {
					if !site.NamedColumn() {
						return
					}
					switch site.Kind {
					case "select", "insert", "update", "reference":
					default:
						return
					}
					if len(uses[m.Target]) >= 256 {
						r.SQL.Partial = true
						return
					}
					site.Relation = sqluse.Identifier(site.Relation)
					uses[m.Target] = append(uses[m.Target], SQLSite{file, site})
					lines[file] = append(lines[file], site.Line)
				})
				if !ok {
					r.SQL.Partial = true
				}
			}
		}
		return nil
	}
	var err error
	if r.HeadCommit != "" {
		selected := map[string]bool{}
		for _, file := range files {
			selected[file] = true
		}
		err = withSelectedSnapshot(ctx, dir, r.HeadCommit, func(file string) bool { return selected[file] }, visit)
	} else {
		err = (&Project{dir: dir}).localTree(ctx, "", visit)
	}
	if err != nil {
		r.SQL.Partial = true
		return
	}
	if len(lines) == 0 {
		return
	}
	changed, err := changedCallerLines(ctx, dir, r.BaseCommit, r.HeadCommit, lines, true)
	if err != nil {
		r.SQL.Partial = true
		return
	}
	for _, m := range additions {
		f := SQLFinding{Path: paths[m.Target][0], AlsoAdded: paths[m.Target][1:], Relation: sqluse.Identifier(m.Relation), Column: sqluse.Identifier(m.Column), Change: newColumnUse}
		for _, u := range uses[m.Target] {
			if changed[fmt.Sprintf("%s:%d", u.File, u.Line)] {
				f.CandidateUses = append(f.CandidateUses, u)
			}
		}
		if len(f.CandidateUses) > 0 {
			slices.SortFunc(f.CandidateUses, compareSQLSites)
			f.CandidateUses = slices.Compact(f.CandidateUses)
			r.SQL.Findings = append(r.SQL.Findings, f)
		}
	}
}

func migrationScript(file string) bool {
	// Go and other source files often contain embedded migration scripts.
	file = strings.ToLower(file)
	for part := range strings.SplitSeq(file, "/") {
		switch part {
		case "migrate", "migration", "migrations", "changelog":
			return true
		}
	}
	return strings.HasSuffix(file, ".down.sql") || strings.HasSuffix(file, ".up.sql")
}

func (f *SQLFinding) candidateEvidence(yield func(BriefEvidence) bool) {
	for i, u := range f.CandidateUses {
		if !yield(BriefEvidence{Kind: "sql_" + u.Kind, Symbol: u.Relation, FieldUsage: u.Evidence, Target: fmt.Sprintf("%s:%d", u.File, u.Line)}) {
			return
		}
		if i == 0 {
			for _, at := range f.AlsoAdded {
				if !yield(BriefEvidence{Kind: "sql_add_column", Symbol: f.Relation, Target: at}) {
					return
				}
			}
		}
	}
}

// Preflight can match a query beyond the first evidence page. Put requested
// coordinates first in this preview only. Keep the review and its pages stable.
func (f *BriefFinding) focusSQL(locations []PreflightLocation) {
	f.Evidence = nil
	f.More = 0
	var preview Brief
	for _, requested := range []bool{true, false} {
		for e := range f.sql.candidateEvidence {
			file, line := splitFileLine(e.Target)
			if slices.ContainsFunc(locations, func(loc PreflightLocation) bool { return file == loc.File && (loc.Line == 0 || loc.Line == line) }) == requested {
				preview.evidence(f, e)
			}
		}
	}
}
