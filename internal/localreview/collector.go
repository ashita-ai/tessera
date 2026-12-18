package localreview

import (
	"cmp"
	"slices"
	"strings"

	"github.com/ashita-ai/tessera/internal/discovery"
)

// CollectorHints are possible signal exports. Keep them outside Calls,
// consumer counts and release decisions. Never load endpoint variables.
type CollectorHints struct {
	Sites   []discovery.CollectorExport `json:"sites"`
	Omitted int                         `json:"omitted,omitempty"`
	Check   string                      `json:"check"`
}

func collectorHints(found *discovery.AutoDetectResult) map[reviewOperation]*CollectorHints {
	if len(found.CollectorExports) == 0 {
		return nil
	}
	out := map[reviewOperation]*CollectorHints{}
	for op, sites := range found.CollectorExports {
		var producers []string
		for name, routes := range found.RouteLocations {
			if routes[op] != "" {
				producers = append(producers, name)
			}
		}
		for _, producer := range producers {
			hints := &CollectorHints{Check: "Verify deployment, base URL and receiver support for encoding and compression. Check exporter defaults for unset options. Paths alone cannot identify a caller."}
			for _, site := range sites {
				if site.MayTarget(producer, len(producers) == 1) && validImpactFile(site.File) {
					hints.Sites = append(hints.Sites, site)
				}
			}
			if len(hints.Sites) == 0 {
				continue
			}
			slices.SortFunc(hints.Sites, func(a, b discovery.CollectorExport) int {
				return cmp.Or(strings.Compare(a.File, b.File), cmp.Compare(a.PipelineLine, b.PipelineLine), cmp.Compare(a.EndpointLine, b.EndpointLine))
			})
			// Show a site from each file before repeat uses of an exporter.
			hints.Sites = slices.Compact(hints.Sites)
			var repeats []discovery.CollectorExport
			unique := hints.Sites[:0]
			for _, site := range hints.Sites {
				if len(unique) > 0 && unique[len(unique)-1].File == site.File {
					repeats = append(repeats, site)
				} else {
					unique = append(unique, site)
				}
			}
			hints.Sites = append(unique, repeats...)
			out[reviewOperation{producer, op}] = hints
		}
	}
	return out
}

func (q impactQuery) collectorSite(site discovery.CollectorExport) bool {
	return q.file == site.File && (q.line == 0 || q.line == site.PipelineLine || q.line == site.EndpointLine ||
		q.line == site.EncodingLine || q.line == site.CompressionLine)
}

// Include the queried line even when it is outside the first sample.
func (h *CollectorHints) sample(matches func(discovery.CollectorExport) bool) *CollectorHints {
	const limit = 4
	if h == nil || len(h.Sites) <= limit {
		return h
	}
	r := *h
	r.Sites = slices.Clone(h.Sites[:limit])
	r.Omitted = len(h.Sites) - limit
	if matches != nil && !slices.ContainsFunc(r.Sites, matches) {
		if i := slices.IndexFunc(h.Sites[limit:], matches); i >= 0 {
			r.Sites[limit-1] = h.Sites[limit+i]
		}
	}
	return &r
}
