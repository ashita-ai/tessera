package localreview

import (
	"cmp"
	"context"
	"errors"
	"io"
	"io/fs"
	"maps"
	"os"
	"path"
	"slices"
	"strings"

	"github.com/ashita-ai/tessera/internal/wire"
	"github.com/ashita-ai/tessera/internal/wireuse"
)

const (
	wireFileLimit    = 2 << 20
	wirePackageLimit = 32 << 20
	wirePackageFiles = 2048
)

type WireScan struct {
	// Issues from wire.Compare depend only on the two package snapshots.
	// Failed reads may recover on a later request for the same commits.
	retryRead  bool
	fullReview bool
	codecLinks map[string][]codecLink
	Packages   int          `json:"packages"`
	Groups     []WireGroup  `json:"groups"`
	Issues     []wire.Issue `json:"issues"`
	Error      string       `json:"error,omitempty"`
}

func newWireScan() *WireScan {
	return &WireScan{Groups: []WireGroup{}, Issues: []wire.Issue{}}
}

type WireGroup struct {
	Kind      string        `json:"kind"`
	Before    string        `json:"before"`
	After     string        `json:"after,omitempty"`
	Candidate bool          `json:"candidate,omitempty"`
	Changes   []WireSite    `json:"changes"`
	Example   *wire.Witness `json:"example,omitempty"`
}

type WireSite struct {
	wire.Change
	Calls []WireCall    `json:"calls,omitempty"`
	Uses  []wireuse.Use `json:"uses,omitempty"`
}

func attachWireUses(ctx context.Context, dir, commit string, sites []WireSite, scan *WireScan) {
	fields := make([]wireuse.Field, len(sites))
	for i, s := range sites {
		fields[i] = wireuse.Field{Dir: path.Dir(s.PreviousLocation), Package: s.Package, Type: s.Type, Name: s.Field}
	}
	include := func(name string) bool { return wireFile(name) || path.Base(name) == "go.mod" }
	err := withSelectedSnapshot(ctx, dir, commit, include, func(tree fs.FS) error {
		find := wireuse.FindStrict
		if slices.ContainsFunc(sites, func(s WireSite) bool { return s.Kind != "strict_addition" }) {
			find = wireuse.Find
		}
		uses, err := find(ctx, tree, fields)
		if err != nil {
			return err
		}
		for i, f := range fields {
			sites[i].Uses = uses[f]
			if sites[i].Kind == "strict_addition" {
				sites[i].Uses = slices.DeleteFunc(slices.Clone(uses[f]), func(u wireuse.Use) bool { return u.StrictAt == "" })
			}
		}
		return nil
	})
	if err != nil {
		scan.retryRead = true
		scan.Issues = append(scan.Issues, wire.Issue{Location: ".", Message: "Could not scan the base revision for Go field references."})
	}
}

func wireFile(name string) bool {
	if !strings.HasSuffix(name, ".go") || strings.HasSuffix(name, "_test.go") || strings.HasSuffix(name, ".pb.go") {
		return false
	}
	for part := range strings.SplitSeq(name, "/") {
		if strings.HasPrefix(part, ".") || strings.HasPrefix(part, "_") || part == "vendor" || part == "testdata" {
			return false
		}
	}
	return true
}

// Read siblings as a unit. A method on a different file can change the
// encoding of an otherwise ordinary struct. Never substitute an untracked file.
func readWirePackage(tree fs.FS, dir string) (map[string][]byte, error) {
	return readWirePackageLimit(tree, dir, wirePackageLimit)
}

func readWirePackageLimit(tree fs.FS, dir string, remaining int) (map[string][]byte, error) {
	entries, err := fs.ReadDir(tree, dir)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	files := make(map[string][]byte)
	for _, entry := range entries {
		name := path.Join(dir, entry.Name())
		if !entry.Type().IsRegular() || !wireFile(name) {
			continue
		}
		if len(files) >= wirePackageFiles {
			return nil, errors.New("too many source files")
		}
		f, err := tree.Open(name)
		if err != nil {
			return nil, err
		}
		data, err := io.ReadAll(io.LimitReader(f, int64(min(remaining, wireFileLimit)+1)))
		f.Close()
		if err != nil {
			return nil, err
		}
		if len(data) > remaining || len(data) > wireFileLimit {
			return nil, errors.New("source size limit exceeded")
		}
		remaining -= len(data)
		files[name] = data
	}
	return files, nil
}

func (r *Report) compareWire(ctx context.Context, root *os.Root, dirs map[string]bool, evidence bool) {
	scan := newWireScan()
	r.WireScan = scan
	scan.fullReview = evidence
	keep := func(name string) bool { return dirs[path.Dir(name)] && wireFile(name) }
	var sites []WireSite
	err := withSelectedSnapshot(ctx, root.Name(), r.BaseCommit, keep, func(before fs.FS) error {
		compare := func(after fs.FS) error {
			stable := scan.stableImports(ctx, root, r.BaseCommit, r.HeadCommit, after)
			for _, dir := range slices.Sorted(maps.Keys(dirs)) {
				if err := ctx.Err(); err != nil {
					return err
				}
				a, errA := readWirePackage(before, dir)
				b, errB := readWirePackage(after, dir)
				sites = scan.comparePackage(ctx, nil, stable, sites, dir, a, b, errA != nil || errB != nil)
			}
			return nil
		}
		if r.HeadCommit != "" {
			return withSelectedSnapshot(ctx, root.Name(), r.HeadCommit, keep, compare)
		}
		after, err := trackedReviewSource(ctx, root)
		if err != nil {
			return err
		}
		return compare(after)
	})
	if err != nil {
		scan.Error = "Cannot compare tracked Go packages. Check the local Git objects, checkout and index."
		return
	}
	if len(sites) == 0 {
		return
	}
	if evidence {
		attachWireUses(ctx, root.Name(), r.BaseCommit, sites, scan)
		sites = slices.DeleteFunc(sites, func(site WireSite) bool { return site.Kind == "strict_addition" && len(site.Uses) == 0 })
	}
	scan.Groups = groupWireSites(sites)
}

// The same wire key can change in a sender and several independent readers.
// Group the edit once, retaining each distinct type and location. Do not
// infer that two types communicate just because they have a common key.
func groupWireSites(sites []WireSite) []WireGroup {
	type key struct{ kind, before, after, from, to string }
	index := map[key]int{}
	var groups []WireGroup
	for _, s := range sites {
		k := key{kind: s.Kind, before: s.Before, after: s.After}
		if s.Kind == "shape_changed" || s.Kind == "strict_addition" {
			k.from, k.to = s.BeforeShape, s.AfterShape
		}
		i, ok := index[k]
		if !ok {
			i = len(groups)
			index[k] = i
			groups = append(groups, WireGroup{Kind: s.Kind, Before: s.Before, After: s.After, Example: wire.Example(s.Change)})
		}
		g := &groups[i]
		g.Candidate = g.Candidate || s.Candidate
		g.Changes = append(g.Changes, s)
	}
	// Surface repetitions with actual codec evidence first. A dozen accesses
	// in one loop are a single model, not twelve separate consumers.
	slices.SortStableFunc(groups, func(a, b WireGroup) int {
		return cmp.Or(cmp.Compare(len(b.Changes), len(a.Changes)), cmp.Compare(codecSites(b), codecSites(a)),
			strings.Compare(a.Before, b.Before), strings.Compare(a.After, b.After))
	})
	return groups
}

func codecSites(g WireGroup) int {
	n := 0
	for _, s := range g.Changes {
		if slices.ContainsFunc(s.Uses, func(u wireuse.Use) bool { return u.Kind == "JSON encode" || u.Kind == "JSON decode" }) {
			n++
		}
	}
	return n
}

func (scan *WireScan) comparePackage(ctx context.Context, cache *wire.ParseCache, stable wire.StableImport, sites []WireSite, dir string, a, b map[string][]byte, unavailable bool) []WireSite {
	if unavailable {
		scan.retryRead = true
		scan.Issues = append(scan.Issues, wire.Issue{Location: dir, Message: "Skipped package. Check tracked files and size limits (2 MiB per file, 32 MiB and 2048 files per package)."})
		return sites
	}
	if len(a) == 0 || len(b) == 0 {
		return sites
	}
	result := cache.CompareWithImports(a, b, stable)
	scan.Packages++
	scan.Issues = append(scan.Issues, result.Issues...)
	for _, change := range result.Changes {
		sites = append(sites, WireSite{Change: change})
	}
	if len(result.Additions) == 0 {
		return sites
	}
	// Full reviews match all changes against the baseline tree together.
	// History has only the edited packages and should not load a whole
	// repository for each commit. Only surface locally proven readers there.
	var fields []wireuse.Field
	var local map[wireuse.Field][]wireuse.Use
	if !scan.fullReview {
		for _, c := range result.Additions {
			fields = append(fields, wireuse.Field{Dir: dir, Package: c.Package, Type: c.Type, Name: c.Field})
		}
		var err error
		local, err = wireuse.PackageStrict(ctx, a, fields)
		if err != nil {
			scan.retryRead = true
			return sites
		}
	}
	for i, change := range result.Additions {
		if !scan.fullReview && len(local[fields[i]]) == 0 {
			continue
		}
		change.Kind = "strict_addition"
		sites = append(sites, WireSite{Change: change})
	}
	return sites
}
