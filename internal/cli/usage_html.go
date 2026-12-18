package cli

import (
	"cmp"
	_ "embed"
	"fmt"
	"html/template"
	"io"
	"slices"
	"strings"

	"github.com/ashita-ai/tessera/internal/usage"
)

//go:embed usage.html
var usagePage string

type usageRow struct {
	Name string
	usage.Summary
}
type usageGroup struct {
	ID, Label string
	Rows      []usageRow
}

func recordedGroup(id, label string, values map[string]*usage.Summary) usageGroup {
	g := usageGroup{ID: id, Label: label}
	for name, summary := range values {
		g.Rows = append(g.Rows, usageRow{strings.TrimPrefix(name, "tessera_"), *summary})
	}
	slices.SortFunc(g.Rows, func(a, b usageRow) int {
		if id == "day" {
			return cmp.Compare(b.Name, a.Name)
		}
		return cmp.Or(cmp.Compare(b.Calls, a.Calls), cmp.Compare(a.Name, b.Name))
	})
	return g
}

// Use only group summaries, even if recent entries were requested elsewhere.
// The report is a portable snapshot with no scripts or network access.
func writeUsageHTML(w io.Writer, r usage.Report) error {
	const group = "usage"
	page, err := template.New(group).Funcs(template.FuncMap{
		"bytes": func(n int64) string {
			for _, u := range []struct {
				scale int64
				name  string
			}{{1 << 30, "GiB"}, {1 << 20, "MiB"}, {1 << 10, "KiB"}} {
				if n >= u.scale {
					return fmt.Sprintf("%.1f %s", float64(n)/float64(u.scale), u.name)
				}
			}
			return fmt.Sprintf("%d B", n)
		},
		"latency": func(ms int64) string {
			if ms >= 1000 {
				return fmt.Sprintf("%.2f s", float64(ms)/1000)
			}
			return fmt.Sprintf("%d ms", ms)
		},
		"gaps":        func(s usage.Summary) int { return s.Outcomes["incomplete"] + s.Outcomes["unresolved"] },
		"unrated":     func(s usage.Summary) int { return s.Calls - s.Rated },
		"missingGate": func(s usage.Summary) int { return s.Calls - s.Gates["pass"] - s.Gates["fail"] },
	}).Parse(usagePage)
	if err != nil {
		return err
	}
	return page.Execute(w, struct {
		From, Through string
		Limit         int
		Total         usage.Summary
		Groups        []usageGroup
	}{r.From, r.Through, r.Limit, r.Total, []usageGroup{
		recordedGroup("tool", "Tool", r.ByTool),
		recordedGroup("client", "Client", r.ByClient),
		recordedGroup("scope", "Scope", r.ByScope),
		recordedGroup("day", "UTC day", r.ByDay),
	}})
}
