package localreview

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"maps"
	"slices"
	"strconv"
	"strings"

	"github.com/ashita-ai/tessera/internal/discovery"
)

// A registration and one of its callers may change together without a
// contract diff. This is a hint to test mixed versions, never a gate.
func (r *Report) compareRouteCallers(ctx context.Context, dir string, base *discovery.RouteIndex) {
	edited := map[string]bool{}
	for _, e := range r.edits {
		// Ignore moves, mode-only changes and new files. A caller may be
		// deleted entirely, but the registration file must survive.
		if e.oldName == e.name && e.before != "" && e.before != e.after {
			edited[e.oldName] = e.after != ""
		}
	}
	routes := base.UnmatchedRouteCallers(r.RouteScan.Removed)
	lines := map[string][]int{}
	for _, route := range routes {
		file, _ := routeLocation(route.Location)
		if !edited[file] {
			continue
		}
		for _, caller := range route.Callers {
			name, line := routeLocation(caller.Evidence)
			if _, ok := edited[name]; ok && name != file {
				lines[name] = append(lines[name], line)
			}
		}
	}
	if len(lines) == 0 {
		return
	}
	changed, err := changedCallerLines(ctx, dir, r.BaseCommit, r.HeadCommit, lines, false)
	if err != nil {
		r.RouteScan.skippedCallers = true
		return
	}
	for _, route := range routes {
		file, _ := routeLocation(route.Location)
		if !edited[file] {
			continue
		}
		calls := route.Callers[:0]
		for _, caller := range route.Callers {
			if changed[caller.Evidence] {
				calls = append(calls, caller)
			}
		}
		if len(calls) > 0 {
			route.Callers = calls
			r.RouteScan.editedCallers = append(r.RouteScan.editedCallers, route)
		}
	}
}

func routeLocation(loc string) (string, int) {
	i := strings.LastIndexByte(loc, ':')
	if i <= 0 || !fs.ValidPath(loc[:i]) || loc[:i] == "." {
		return "", 0
	}
	n, err := strconv.Atoi(loc[i+1:])
	if err != nil || n < 1 {
		return "", 0
	}
	return loc[:i], n
}

// Compare only literal paths seen both in the tracked diff and in base
// source evidence. Select a side of zero-context hunks so insertions above
// an existing call do not mark that call as edited. Keep no patch text.
func changedCallerLines(ctx context.Context, dir, base, head string, lines map[string][]int, target bool) (map[string]bool, error) {
	if !reviewObjectID.MatchString(base) || head != "" && !reviewObjectID.MatchString(head) {
		return nil, errors.New("caller diff requires resolved commits")
	}
	args := []string{"--literal-pathspecs", "diff", "--no-ext-diff", "--no-textconv", "--no-color", "--no-renames",
		"--relative", "--src-prefix=a/", "--dst-prefix=b/", "-U0", "--inter-hunk-context=0", base}
	if head != "" {
		args = append(args, head)
	}
	args = append(args, "--")
	remaining := 64 << 10
	for _, name := range slices.Sorted(maps.Keys(lines)) {
		if !fs.ValidPath(name) || name == "." {
			return nil, errors.New("invalid caller path")
		}
		remaining -= len(name) + 1
		if remaining < 0 {
			return nil, errors.New("too many changed caller paths")
		}
		args = append(args, name)
		slices.Sort(lines[name])
	}
	header, prefix := "--- ", "a/"
	if target {
		header, prefix = "+++ ", "b/"
	}
	changed := map[string]bool{}
	err := snapshotGit(ctx, dir, args, nil, func(r *bufio.Reader) error {
		in := &io.LimitedReader{R: r, N: 8 << 20}
		scan := bufio.NewScanner(in)
		scan.Buffer(nil, 1<<20)
		var file string
		for scan.Scan() {
			line := scan.Text()
			switch {
			case strings.HasPrefix(line, "diff --git "):
				file = ""
			case file == "" && strings.HasPrefix(line, header):
				name := strings.TrimSuffix(line[4:], "\t")
				if strings.HasPrefix(name, `"`) {
					name, _ = strconv.Unquote(name)
				}
				file = strings.TrimPrefix(name, prefix)
				if lines[file] == nil {
					return errors.New("unexpected caller patch path")
				}
			case strings.HasPrefix(line, "@@ -"):
				span, rest, _ := strings.Cut(line[4:], " ")
				if target {
					next, _, _ := strings.Cut(rest, " ")
					span = strings.TrimPrefix(next, "+")
				}
				start, size, explicit := strings.Cut(span, ",")
				first, err := strconv.Atoi(start)
				count := 1
				if explicit && err == nil {
					count, err = strconv.Atoi(size)
				}
				if err != nil || file == "" {
					return errors.New("invalid caller hunk")
				}
				calls := lines[file]
				i, _ := slices.BinarySearch(calls, first)
				for ; i < len(calls) && calls[i]-first < count; i++ {
					changed[fmt.Sprintf("%s:%d", file, calls[i])] = true
				}
			}
		}
		if in.N == 0 {
			return errors.New("caller diff exceeds review limit")
		}
		return scan.Err()
	})
	return changed, err
}
