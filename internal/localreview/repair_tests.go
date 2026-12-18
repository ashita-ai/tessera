package localreview

import (
	"bytes"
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
	Fixtures        int    `json:"fixture_files,omitempty"`
	SkippedFixtures int    `json:"skipped_fixtures,omitempty"`
	Scope           string `json:"scope"`
	Screened        int    `json:"screened_files,omitempty"`
	Scanned         int    `json:"scanned_files"`
	Skipped         int    `json:"skipped_files,omitempty"`
	Unavailable     bool   `json:"unavailable,omitempty"`
}

// Limit the search before asking Git for any blob contents. Prefer the
// directories of the evidence to a large unrelated suite elsewhere.
func (p *Project) findTests(ctx context.Context, report *RepairReport) error {
	search := &TestSearch{Scope: "Candidate revision, literal routes, Go path bindings or pytest client prefixes. Verify the service and assertions. Run suggested argv only in a trusted checkout."}
	report.Search = search
	routes := map[string][]discovery.TestCandidate{}
	tests := discovery.RouteTestContext{EnumValues: map[string]string{}}
	near := map[string]bool{}
	for _, task := range report.Tasks {
		op := task.OperationKey()
		if !logTemplate.MatchString(op) {
			continue
		}
		routes[op] = nil
		if v, seen := tests.EnumValues[op]; !seen || v == task.testLiteral {
			tests.EnumValues[op] = task.testLiteral
		} else {
			tests.EnumValues[op] = ""
		}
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
		return safeHistoryPath(name) && (discovery.RouteTestFile(name) || path.Base(name) == "conftest.py") && safeContextHit(ContextHit{Producer: "local", Call: name}) &&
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
	configs := map[string]reviewBlob{}
	files = slices.DeleteFunc(files, func(f reviewBlob) bool {
		if path.Base(f.name) != "conftest.py" {
			return false
		}
		configs[f.name] = f
		return true
	})
	slices.SortFunc(files, func(a, b reviewBlob) int {
		first, second := near[path.Dir(a.name)], near[path.Dir(b.name)]
		if first != second {
			if first {
				return -1
			}
			return 1
		}
		// Java integration suites often exercise a request over HTTP.
		if x, y := strings.HasSuffix(a.name, "IT.java"), strings.HasSuffix(b.name, "IT.java"); x != y {
			if x {
				return -1
			}
			return 1
		}
		return cmp.Compare(a.name, b.name)
	})
	if len(files) > 128 {
		if err := prioritizeRouteTests(ctx, p.dir, working, files, routes, search); err != nil {
			return err
		}
	}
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
	// Include only ancestor fixtures for the selected tests. A skipped
	// fixture can shadow a parent, so never fall through it.
	var fixtures []reviewBlob
	configBudget := int64(2 << 20)
	for _, f := range chosen {
		if !strings.HasSuffix(f.name, ".py") {
			continue
		}
		for dir := path.Dir(f.name); ; dir = path.Dir(dir) {
			name := path.Join(dir, "conftest.py")
			if cfg, exists := configs[name]; exists {
				delete(configs, name)
				tests.MarkFixture(name)
				search.SkippedFixtures++
				if len(fixtures) < 64 && cfg.size <= discovery.RouteTestBytes && cfg.size <= configBudget {
					fixtures = append(fixtures, cfg)
					configBudget -= cfg.size
				}
			}
			if dir == "." {
				break
			}
		}
	}
	visit := func(tree fs.FS) error {
		leftConfig := 2 << 20
		for _, cfg := range fixtures {
			if err := ctx.Err(); err != nil {
				return err
			}
			if n, ok := tests.ReadFixture(tree, cfg.name, leftConfig); ok {
				leftConfig -= n
				search.Fixtures++
				search.SkippedFixtures--
			}
		}
		left := budget
		for _, f := range chosen {
			if err := ctx.Err(); err != nil {
				return err
			}
			if n, ok := tests.Match(tree, f.name, left, routes); ok {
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
		if err := visitSnapshot(ctx, p.dir, append(chosen, fixtures...), visit); err != nil {
			return err
		}
	}
	for i := range report.Tasks {
		t := &report.Tasks[i]
		t.Candidates = routes[t.OperationKey()]
		slices.SortStableFunc(t.Candidates, discovery.CompareTestCandidates)
	}
	return nil
}

// A literal prefilter prevents a large unrelated test directory from
// consuming the whole parser budget. Only MatchRouteTests can emit a site.
// Read immutable Git objects in one batch, never through checkout filters.
func prioritizeRouteTests(ctx context.Context, dir string, working fs.FS, files []reviewBlob, routes map[string][]discovery.TestCandidate, search *TestSearch) error {
	var patterns [][]byte
	var suffixes [][]byte
	for op := range routes {
		_, route, ok := strings.Cut(op, " ")
		if ok && len(route) > 1 {
			if strings.Contains(route, "{") {
				patterns = append(patterns, []byte("SetPathValue"))
				if before, _, ok := strings.Cut(route, "/{"); ok && before != "" {
					suffixes = append(suffixes, []byte("/"+path.Base(before)+"/{"))
				}
			}
			for _, quote := range []string{"\"", "'", "`"} {
				patterns = append(patterns, []byte(route+quote))
				if quote != "`" && strings.Count(route, "/") > 1 && !strings.Contains(route, "{") {
					suffixes = append(suffixes, []byte("/"+path.Base(route)+quote))
				}
			}
		}
	}
	if len(patterns) == 0 {
		return nil
	}
	priority := map[string]int{}
	python := map[string]bool{}
	check := func(key string, data []byte) {
		search.Screened++
		for _, pattern := range patterns {
			if bytes.Contains(data, pattern) {
				priority[key] = 2
				return
			}
		}
		if python[key] {
			for _, suffix := range suffixes {
				if bytes.Contains(data, suffix) {
					priority[key] = 1
					break
				}
			}
		}
	}
	var ids []string
	left := int64(64 << 20)
	for _, file := range files[:min(8192, len(files))] {
		if err := ctx.Err(); err != nil {
			return err
		}
		if left == 0 {
			break
		}
		if strings.HasSuffix(file.name, ".py") {
			python[cmp.Or(file.oid, file.name)] = true
		}
		if working != nil {
			if body, ok := discovery.ReadRouteTest(working, file.name, int(left)); ok {
				left -= int64(len(body))
				check(file.name, body)
			}
		} else if file.size <= discovery.RouteTestBytes && file.size <= left {
			left -= file.size
			ids = append(ids, file.oid)
		}
	}
	if len(ids) > 0 {
		if err := readHistoryBlobs(ctx, dir, ids, check); err != nil {
			return err
		}
	}
	// Prefer a plausible literal over proximity. Retain the existing
	// deterministic order within each group, including unscreened files.
	slices.SortStableFunc(files, func(a, b reviewBlob) int {
		x, y := priority[cmp.Or(a.oid, a.name)], priority[cmp.Or(b.oid, b.name)]
		return cmp.Compare(y, x)
	})
	return nil
}
