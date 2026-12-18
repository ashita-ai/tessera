package localreview

import (
	"cmp"
	"context"
	"io/fs"
	"os"
	"path"
	"slices"
	"strings"

	"github.com/ashita-ai/tessera/internal/discovery"
)

type TestSearch struct {
	Scope       string `json:"scope"`
	Scanned     int    `json:"scanned_files"`
	Skipped     int    `json:"skipped_files,omitempty"`
	Unavailable bool   `json:"unavailable,omitempty"`
}

// Limit the search before asking Git for any blob contents. Prefer the
// directories of the evidence to a large unrelated suite elsewhere.
func (p *Project) findTests(ctx context.Context, report *RepairReport) error {
	search := &TestSearch{Scope: "Candidate revision, exact method and path literals only. Verify the service and assertions. Run suggested argv only in a trusted checkout."}
	report.Search = search
	routes := map[string][]discovery.TestCandidate{}
	near := map[string]bool{}
	for _, task := range report.Tasks {
		op := task.OperationKey()
		if !logTemplate.MatchString(op) {
			continue
		}
		routes[op] = nil
		for _, loc := range []string{task.Path, task.Caller} {
			file, _ := routeLocation(loc)
			if file == "" {
				file = loc
			}
			if file != "" {
				near[path.Dir(file)] = true
			}
		}
	}
	if len(routes) == 0 {
		search.Scope = "No supported HTTP operation in the displayed tasks."
		return nil
	}
	eligible := func(name string) bool {
		return safeHistoryPath(name) && discovery.RouteTestFile(name) && safeContextHit(ContextHit{Producer: "local", Call: name}) &&
			!strings.Contains("/"+name, "/vendor/") && !strings.Contains("/"+name, "/node_modules/")
	}
	var files []reviewBlob
	var working fs.FS
	if report.Head != "" {
		blobs, err := snapshotBlobs(ctx, p.dir, report.Head, eligible)
		if err != nil {
			return err
		}
		files = blobs
	} else {
		root, err := os.OpenRoot(p.dir)
		if err != nil {
			return err
		}
		defer root.Close()
		source, err := trackedReviewSource(ctx, root)
		if err != nil {
			return err
		}
		working = source
		for name := range source.names {
			if eligible(name) {
				files = append(files, reviewBlob{name: name})
			}
		}
	}
	slices.SortFunc(files, func(a, b reviewBlob) int {
		first, second := near[path.Dir(a.name)], near[path.Dir(b.name)]
		if first != second {
			if first {
				return -1
			}
			return 1
		}
		return cmp.Compare(a.name, b.name)
	})
	const budget = 4 << 20
	remaining := int64(budget)
	search.Skipped = len(files)
	chosen := files[:0]
	for _, f := range files {
		if len(chosen) >= 128 {
			break
		}
		if f.size <= discovery.RouteTestBytes && f.size <= remaining {
			chosen = append(chosen, f)
			remaining -= f.size
		}
	}
	visit := func(tree fs.FS) error {
		left := budget
		for _, f := range chosen {
			if err := ctx.Err(); err != nil {
				return err
			}
			if n, ok := discovery.MatchRouteTests(tree, f.name, left, routes); ok {
				left -= n
				search.Scanned++
				search.Skipped--
			}
		}
		return nil
	}
	if working != nil {
		if err := visit(working); err != nil {
			return err
		}
	} else if len(chosen) > 0 {
		if err := visitSnapshot(ctx, p.dir, chosen, visit); err != nil {
			return err
		}
	}
	for i := range report.Tasks {
		t := &report.Tasks[i]
		t.Candidates = routes[t.OperationKey()]
	}
	return nil
}
