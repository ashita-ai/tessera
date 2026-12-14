package cli

import (
	"cmp"
	"context"
	"errors"
	"fmt"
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

type reviewWireScan struct {
	Packages int          `json:"packages"`
	Groups   []wireGroup  `json:"groups"`
	Issues   []wire.Issue `json:"issues"`
	Error    string       `json:"error,omitempty"`
}

func newWireScan() *reviewWireScan {
	return &reviewWireScan{Groups: []wireGroup{}, Issues: []wire.Issue{}}
}

type wireGroup struct {
	Kind      string        `json:"kind"`
	Before    string        `json:"before"`
	After     string        `json:"after,omitempty"`
	Candidate bool          `json:"candidate,omitempty"`
	Changes   []wireSite    `json:"changes"`
	Example   *wire.Witness `json:"example,omitempty"`
}

type wireSite struct {
	wire.Change
	Calls []wireCall    `json:"calls,omitempty"`
	Uses  []wireuse.Use `json:"uses,omitempty"`
}

func attachWireUses(ctx context.Context, dir, commit string, sites []wireSite, scan *reviewWireScan) {
	fields := make([]wireuse.Field, len(sites))
	for i, s := range sites {
		fields[i] = wireuse.Field{Dir: path.Dir(s.PreviousLocation), Package: s.Package, Type: s.Type, Name: s.Field}
	}
	include := func(name string) bool { return wireFile(name) || path.Base(name) == "go.mod" }
	err := withSelectedSnapshot(ctx, dir, commit, include, func(tree fs.FS) error {
		uses, err := wireuse.Find(ctx, tree, fields)
		if err != nil {
			return err
		}
		for i, f := range fields {
			sites[i].Uses = uses[f]
		}
		return nil
	})
	if err != nil {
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
	entries, err := fs.ReadDir(tree, dir)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	files := make(map[string][]byte)
	remaining := wirePackageLimit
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

func (r *reviewReport) compareWire(ctx context.Context, root *os.Root, dirs map[string]bool, evidence bool) {
	scan := newWireScan()
	r.WireScan = scan
	keep := func(name string) bool { return dirs[path.Dir(name)] && wireFile(name) }
	var sites []wireSite
	err := withSelectedSnapshot(ctx, root.Name(), r.BaseCommit, keep, func(before fs.FS) error {
		compare := func(after fs.FS) error {
			for _, dir := range slices.Sorted(maps.Keys(dirs)) {
				if err := ctx.Err(); err != nil {
					return err
				}
				a, errA := readWirePackage(before, dir)
				b, errB := readWirePackage(after, dir)
				sites = scan.comparePackage(sites, dir, a, b, errA != nil || errB != nil)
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
	}
	scan.Groups = groupWireSites(sites)
}

// The same wire key can change in a sender and several independent readers.
// Group the edit once, retaining each distinct type and location. Do not
// infer that two types communicate just because they have a common key.
func groupWireSites(sites []wireSite) []wireGroup {
	type key struct{ kind, before, after, from, to string }
	index := map[key]int{}
	var groups []wireGroup
	for _, s := range sites {
		k := key{kind: s.Kind, before: s.Before, after: s.After}
		if s.Kind == "shape_changed" {
			k.from, k.to = s.BeforeShape, s.AfterShape
		}
		i, ok := index[k]
		if !ok {
			i = len(groups)
			index[k] = i
			groups = append(groups, wireGroup{Kind: s.Kind, Before: s.Before, After: s.After, Example: wire.Example(s.Change)})
		}
		g := &groups[i]
		g.Candidate = g.Candidate || s.Candidate
		g.Changes = append(g.Changes, s)
	}
	// Surface repetitions with actual codec evidence first. A dozen accesses
	// in one loop are a single model, not twelve separate consumers.
	slices.SortStableFunc(groups, func(a, b wireGroup) int {
		return cmp.Or(cmp.Compare(len(b.Changes), len(a.Changes)), cmp.Compare(codecSites(b), codecSites(a)),
			strings.Compare(a.Before, b.Before), strings.Compare(a.After, b.After))
	})
	return groups
}

func codecSites(g wireGroup) int {
	n := 0
	for _, s := range g.Changes {
		if slices.ContainsFunc(s.Uses, func(u wireuse.Use) bool { return u.Kind == "JSON encode" || u.Kind == "JSON decode" }) {
			n++
		}
	}
	return n
}

func (scan *reviewWireScan) print(w io.Writer) {
	if scan.Error != "" {
		fmt.Fprintf(w, "Go JSON review incomplete. %s\n", scan.Error)
		return
	}
	if len(scan.Groups) > 0 {
		fmt.Fprintf(w, "Go JSON advisory (%d). Check older senders and readers before rolling out.\n", len(scan.Groups))
	}
	for i, g := range scan.Groups {
		if i == 12 {
			fmt.Fprintln(w, "  Use --format json for the remaining groups.")
			break
		}
		label := g.Kind
		if g.Candidate {
			label = "possible rename"
		}
		fmt.Fprintf(w, "  [%s] %q", label, g.Before)
		switch g.Kind {
		case "renamed":
			fmt.Fprintf(w, " → %q", g.After)
		case "shape_changed":
			fmt.Fprintf(w, "  %s → %s", g.Changes[0].BeforeShape, g.Changes[0].AfterShape)
		}
		fmt.Fprintln(w)
		if e := g.Example; e != nil {
			label := "default reader skips the unknown key"
			if e.Outcome == "incompatible_type" {
				label = "reader rejects the value type"
			}
			if e.Direction == "new_to_old" {
				fmt.Fprintf(w, "    Synthetic new payload %s → old %s in this single-field model.\n", e.Payload, label)
			} else {
				fmt.Fprintf(w, "    Synthetic old payload %s → %s in this single-field model.\n", e.Payload, label)
			}
		}
		for j, s := range g.Changes {
			if j == 6 {
				fmt.Fprintf(w, "    %d more types. Use --format json.\n", len(g.Changes)-j)
				break
			}
			fmt.Fprintf(w, "    %s.%s.%s  %s → %s\n", s.Package, s.Type, s.Field, s.PreviousLocation, s.Location)
			for _, c := range s.Calls[:min(3, len(s.Calls))] {
				pair := c.Producer
				if c.Consumer != "" {
					pair = c.Consumer + " → " + pair
				}
				fmt.Fprintf(w, "      Base %s  %s  %s  decode %s\n", c.Role, pair, c.Operation, c.Decode)
				if c.Call != "" {
					fmt.Fprintf(w, "        Request %s\n", c.Call)
				}
				if c.Registration != "" {
					fmt.Fprintf(w, "        Registration %s\n", c.Registration)
				}
			}
			for _, u := range s.Uses[:min(3, len(s.Uses))] {
				fmt.Fprintf(w, "      Base %s  %s", u.Kind, u.Location)
				if u.Symbol != "" {
					fmt.Fprintf(w, "  %s", u.Symbol)
				}
				if u.Helper != "" {
					fmt.Fprintf(w, " via %s", u.Helper)
				}
				fmt.Fprintln(w)
			}
		}
	}
	if len(scan.Groups) > 0 {
		fmt.Fprintln(w, "  Unknown keys can be silently ignored. Test old → new and new → old payloads and assert the decoded values.")
	}
	for i, issue := range scan.Issues {
		if i == 5 {
			fmt.Fprintf(w, "  %d more comparison issues. Use --format json.\n", len(scan.Issues)-i)
			break
		}
		fmt.Fprintf(w, "  [incomplete] %s  %s\n", issue.Location, issue.Message)
	}
	if len(scan.Groups) == 0 && len(scan.Issues) == 0 {
		fmt.Fprintf(w, "Go JSON review compared %d package(s). No matching field losses detected.\n", scan.Packages)
	}
}

func (scan *reviewWireScan) comparePackage(sites []wireSite, dir string, a, b map[string][]byte, unavailable bool) []wireSite {
	if unavailable {
		scan.Issues = append(scan.Issues, wire.Issue{Location: dir, Message: "Skipped package. Check tracked files and size limits (2 MiB per file, 32 MiB and 2048 files per package)."})
		return sites
	}
	if len(a) == 0 || len(b) == 0 {
		return sites
	}
	result := wire.Compare(a, b)
	scan.Packages++
	scan.Issues = append(scan.Issues, result.Issues...)
	for _, change := range result.Changes {
		sites = append(sites, wireSite{Change: change})
	}
	return sites
}
