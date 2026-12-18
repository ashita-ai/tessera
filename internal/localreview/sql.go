package localreview

import (
	"cmp"
	"context"
	"errors"
	"io/fs"
	"slices"
	"strings"

	"github.com/ashita-ai/tessera/internal/discovery"
	"github.com/ashita-ai/tessera/internal/sqluse"
)

type SQLArguments struct {
	Relation string `json:"relation"`
	Column   string `json:"column,omitempty"`
	Limit    int    `json:"limit,omitempty"`
	Offset   int    `json:"offset,omitempty"`
}

type SQLSite struct {
	File string `json:"file"`
	sqluse.Site
}

type SQLReport struct {
	Scope      string                `json:"scope"`
	Commit     string                `json:"commit,omitempty"`
	Relation   string                `json:"relation"`
	Column     string                `json:"column,omitempty"`
	Coverage   discovery.SQLCoverage `json:"coverage"`
	Total      int                   `json:"total_matches"`
	Evidence   map[string]int        `json:"by_evidence"`
	Results    []SQLSite             `json:"results"`
	Next       *SQLArguments         `json:"next_arguments,omitempty"`
	Unknowns   []string              `json:"unknowns"`
	NextAction string                `json:"next_action"`
}

const sqlLimitations = "Source candidates only. Equal names may use different databases or search paths. Execution, migration order, dynamic SQL and unscanned clients are unknown. The repository gate does not check SQL."

func (p *Project) sqlTree(ctx context.Context, commit string, visit func(fs.FS)) error {
	if p.workspace != nil {
		return p.scanAt(ctx, commit, func(tree fs.FS, _ *discovery.AutoDetectResult) { visit(tree) })
	}
	return p.localTree(ctx, commit, func(tree fs.FS) error { visit(tree); return ctx.Err() })
}

func (p *Project) SQLContext(ctx context.Context, relation, column string, limit, offset int) (any, error) {
	q, ok := sqluse.Parse(relation, true)
	col, valid := sqluse.Parse(column, false)
	if !ok || (column != "" && !valid) || offset < 0 {
		return nil, errors.New("use relation with a simple SQL table or schema.table and an optional column")
	}
	if limit <= 0 {
		limit = 5
	}
	scope := p.impactScope(p.head)
	out := SQLReport{Scope: scope.Scope, Commit: p.head, Relation: relation, Column: column, Unknowns: []string{sqlLimitations}, Results: []SQLSite{}, Evidence: map[string]int{}}
	out.Unknowns = append(out.Unknowns, scope.Unknowns[1:]...)
	target := sqluse.Target{Relation: q, Column: col}
	seen := map[SQLSite]bool{}
	overflow := false
	err := p.sqlTree(ctx, p.head, func(tree fs.FS) {
		out.Coverage = discovery.SQLFiles(ctx, tree, func(file string, data []byte) bool {
			if !validImpactFile(file) {
				return false
			}
			if overflow {
				return false
			}
			return discovery.SQLReferences(file, data, target, func(site sqluse.Site) {
				if len(seen) >= 10000 {
					overflow = true
					return
				}
				site.Relation = sqluse.Identifier(site.Relation)
				row := SQLSite{file, site}
				if !seen[row] {
					out.Results = append(out.Results, row)
					out.Evidence[site.Evidence]++
					seen[row] = true
				}
			})
		})
	})
	if err != nil {
		return nil, err
	}
	out.Coverage.Truncated = out.Coverage.Truncated || overflow
	if out.Coverage.Truncated || out.Coverage.Skipped+out.Coverage.Partial > 0 {
		out.Unknowns = append(out.Unknowns, "Some source was skipped or only partially read. Counts cover retained sites.")
	}
	slices.SortFunc(out.Results, compareSQLSites)
	var declarations int
	for _, u := range out.Results {
		if u.Kind == "declare" || u.Kind == "create_table" {
			declarations++
		}
	}
	if declarations > 1 {
		out.Unknowns = append(out.Unknowns, sqlAmbiguity)
	}
	out.Total = len(out.Results)
	start := min(offset, out.Total)
	end := min(start+min(limit, 20), out.Total)
	out.Results = out.Results[start:end]
	if end < out.Total {
		out.Next = &SQLArguments{relation, column, min(limit, 20), end}
	}
	out.NextAction = "Confirm database and schema identity. Run named queries on both schemas and check returned values. Test positional inserts even for a nullable addition."
	if out.Total == 0 {
		out.NextAction = "Check schema qualifiers, generated clients and query construction. No matches cannot establish safety."
	}
	return out, ctx.Err()
}

const sqlAmbiguity = "Multiple declarations match. Assign each client to its database before relying on the listed sites."

func compareSQLSites(a, b SQLSite) int {
	return cmp.Or(cmp.Compare(sqlRank(a), sqlRank(b)), strings.Compare(a.File, b.File), cmp.Compare(a.Line, b.Line), strings.Compare(a.Kind, b.Kind), strings.Compare(a.Relation, b.Relation), strings.Compare(a.Evidence, b.Evidence))
}

func sqlRank(row SQLSite) int {
	switch row.Evidence {
	case "positional", "wildcard", "ambiguous_join":
		return 3
	}
	switch row.Kind {
	case "select", "insert", "update", "delete", "reference":
		return 0
	case "mapping":
		return 1
	default:
		return 2
	}
}

type SQLDefinition struct {
	Line   int          `json:"line"`
	Kind   string       `json:"kind"`
	Lookup SQLArguments `json:"context_arguments"`
}

type SQLDefinitions struct {
	Total      int             `json:"total"`
	NextOffset int             `json:"next_offset,omitempty"`
	Results    []SQLDefinition `json:"results"`
}

// A file lookup lists tables. A line lookup can name multiple columns
// declared together. Never synthesize an API operation for a database.
func (p *Project) sqlDefinitions(ctx context.Context, commit string, queries []impactQuery, limit, offset int) ([]*SQLDefinitions, error) {
	if !slices.ContainsFunc(queries, func(q impactQuery) bool { return strings.HasSuffix(q.file, ".sql") }) {
		return nil, nil
	}
	results := make([]*SQLDefinitions, len(queries))
	err := p.sqlTree(ctx, commit, func(tree fs.FS) {
		for i, q := range queries {
			if !strings.HasSuffix(q.file, ".sql") || !validImpactFile(q.file) {
				continue
			}
			var page SQLDefinitions
			sqluse.Definitions(string(discovery.ReadSQLSource(tree, q.file)), func(d sqluse.Definition) {
				if q.line == 0 && d.Column != "" || q.line != 0 && q.line != d.Line {
					return
				}
				page.Total++
				if page.Total <= offset {
					return
				}
				if len(page.Results) >= limit {
					page.NextOffset = offset + limit
					return
				}
				args := SQLArguments{Relation: sqluse.Identifier(d.Relation), Column: sqluse.Identifier(d.Column)}
				page.Results = append(page.Results, SQLDefinition{d.Line, d.Kind, args})
			})
			if page.Total > 0 {
				results[i] = &page
			}
		}
	})
	return results, err
}
