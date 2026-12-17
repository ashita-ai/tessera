package localreview

import (
	"io/fs"

	"github.com/ashita-ai/tessera/internal/discovery"
)

// A type reference is a reason to test this operation. It does not prove
// that a request invokes a specific method or that any JSON key changed.
type codecLink struct {
	watch        WatchArguments
	registration string
}

// Reuse the impact index over the tracked candidate. A working-tree impact
// query may also contain untracked files and cannot establish a watch link.
func (scan *WireScan) linkCodecs(tree fs.FS, found *discovery.AutoDetectResult) {
	if scan == nil {
		return
	}
	var index *impactIndex
	for _, issue := range scan.Issues {
		if len(issue.Codecs) == 0 {
			continue
		}
		if index == nil {
			index = buildImpactIndex(tree, found, nil)
			scan.codecLinks = map[string][]codecLink{}
		}
		id := wireGapID(issue)
		file, line := splitFileLine(issue.Location)
		for _, d := range index.wireDefs[file] {
			if d.Kind != "wire_type" || d.Type != issue.Type || line < d.Start || line > d.End {
				continue
			}
			for _, op := range d.Ops {
				h := index.hits[op]
				if h == nil || len(h.Registrations) != 1 || !h.safe() {
					continue
				}
				hit := *h
				hit.prepare(impactQuery{file, line})
				if hit.Watch != nil {
					scan.codecLinks[id] = append(scan.codecLinks[id], codecLink{*hit.Watch, hit.Registrations[0].Location})
				}
			}
		}
	}
}

func (link codecLink) matches(r *Report, rule OperationWatch) bool {
	if rule.Service != link.watch.Service || rule.Operation != link.watch.Operation {
		return false
	}
	if rule.SpecPath != "" && !watchPathMatches(r, rule.SpecPath, link.watch.SpecPath) {
		return false
	}
	file, _ := routeLocation(link.registration)
	return rule.RegistrationFile == "" || watchPathMatches(r, rule.RegistrationFile, file)
}
