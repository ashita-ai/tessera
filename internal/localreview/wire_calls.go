package localreview

import (
	"cmp"
	"io/fs"
	"maps"
	"path"
	"slices"
	"strings"

	"github.com/ashita-ai/tessera/internal/discovery"
)

// A response traces a decoder back to its request. A handler match says
// only that a registered function contains the decoder. It may decode
// something besides the request body, e.g. a cached value.
type WireCall struct {
	Role         string `json:"role"`
	Operation    string `json:"operation"`
	Producer     string `json:"producer"`
	Consumer     string `json:"consumer,omitempty"`
	Call         string `json:"call,omitempty"`
	Registration string `json:"registration,omitempty"`
	Decode       string `json:"decode"`
	Helper       string `json:"helper,omitempty"`
	StrictAt     string `json:"strict_at,omitempty"`
}

func (scan *WireScan) hasDecoders() bool {
	if scan == nil {
		return false
	}
	for _, group := range scan.Groups {
		for _, change := range group.Changes {
			for _, use := range change.Uses {
				if use.Kind == "JSON decode" {
					return true
				}
			}
		}
	}
	return false
}

type handlerKey struct{ dir, symbol string }
type wireCallIndex struct {
	requests map[string]WireCall
	handlers map[handlerKey][]WireCall
}

func indexWireCalls(tree fs.FS, found *discovery.AutoDetectResult) *wireCallIndex {
	idx := &wireCallIndex{requests: map[string]WireCall{}, handlers: map[handlerKey][]WireCall{}}
	// A response decoder can identify an exact request. A handler decoder
	// can only name a caller or location when that attribution is unique.
	type origin struct{ consumer, location string }
	callers := map[reviewOperation]origin{}
	for _, d := range found.SourceCalls() {
		if d.Source != "code:http" || d.Evidence == "" {
			continue
		}
		op := reviewOperation{d.Producer, d.OperationKey}
		call := WireCall{Role: "response", Operation: d.OperationKey, Producer: d.Producer, Consumer: d.Consumer, Call: d.Evidence, Registration: found.RouteLocations[d.Producer][d.OperationKey]}
		from := origin{d.Consumer, d.Evidence}
		if prev, seen := callers[op]; seen && prev != from {
			from.location = ""
			if prev.consumer != from.consumer {
				from.consumer = ""
			}
		}
		callers[op] = from
		if prev, seen := idx.requests[d.Evidence]; seen && prev != call {
			// Multiple URL candidates from a loop or from two calls on one line.
			idx.requests[d.Evidence] = WireCall{}
		} else {
			idx.requests[d.Evidence] = call
		}
	}
	registrations := map[string][]WireCall{}
	for service, routes := range found.RouteLocations {
		for op, loc := range routes {
			if !strings.Contains(loc, ".go:") {
				continue
			}
			item := WireCall{Role: "handler", Operation: op, Producer: service, Registration: loc}
			from := callers[reviewOperation{service, op}]
			item.Consumer, item.Call = from.consumer, from.location
			registrations[loc] = append(registrations[loc], item)
		}
	}
	for loc, symbol := range discovery.GoRouteHandlers(tree, slices.Sorted(maps.Keys(registrations))) {
		if symbol == "" || len(registrations[loc]) != 1 {
			continue
		}
		k := handlerKey{path.Dir(loc), symbol}
		idx.handlers[k] = append(idx.handlers[k], registrations[loc][0])
	}
	return idx
}

func (idx *wireCallIndex) match(scan *WireScan, full bool) {
	for i := range scan.Groups {
		for j := range scan.Groups[i].Changes {
			site := &scan.Groups[i].Changes[j]
			var calls []WireCall
			for _, u := range site.Uses {
				if u.Kind != "JSON decode" {
					continue
				}
				if u.Request != "" {
					if c := idx.requests[u.Request]; c.Operation != "" {
						c.Decode, c.StrictAt, c.Helper = u.Location, u.StrictAt, u.Helper
						calls = append(calls, c)
					}
					continue
				}
				for _, c := range idx.handlers[handlerKey{path.Dir(u.Location), u.Symbol}] {
					c.Decode, c.StrictAt, c.Helper = u.Location, u.StrictAt, u.Helper
					calls = append(calls, c)
				}
			}
			slices.SortFunc(calls, func(a, b WireCall) int {
				return cmp.Or(strings.Compare(a.Decode, b.Decode), strings.Compare(a.Operation, b.Operation), strings.Compare(a.Producer, b.Producer), strings.Compare(a.Registration, b.Registration))
			})
			calls = slices.Compact(calls)
			if !full {
				calls = calls[:min(len(calls), 12)]
			}
			site.Calls = calls
		}
	}
}
