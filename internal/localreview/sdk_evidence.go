package localreview

import (
	"fmt"
	"strings"

	"github.com/ashita-ai/tessera/internal/discovery"
)

const requestNote = "Possible SDK requests match a local method and path. Verify the configured destination and application usage separately."

type SDKRequests struct {
	Sites   []discovery.SDKRequest `json:"sites"`
	Omitted int                    `json:"omitted,omitempty"`
}

func appendRequests(rows *SDKRequests, service string, sites []discovery.SDKRequest) *SDKRequests {
	for _, s := range sites {
		if !safeContextHit(ContextHit{Producer: service, Handler: s.Name, Declaration: s.File}) {
			continue
		}
		if rows == nil {
			rows = &SDKRequests{}
		}
		rows.Sites = append(rows.Sites, s)
	}
	return rows
}

func matchesSDKRequest(m discovery.SDKRequest, q string) bool {
	if strings.Contains(strings.ToLower(m.Name), q) {
		return true
	}
	file := strings.ToLower(m.File)
	if !strings.Contains(q, ":") {
		return strings.Contains(file, q)
	}
	return strings.Contains(fmt.Sprintf("%s:%d", file, m.Definition), q) || strings.Contains(fmt.Sprintf("%s:%d", file, m.Line), q)
}

func (s *SDKRequests) sample(matches func(discovery.SDKRequest) bool) *SDKRequests {
	const limit = 4
	if s == nil || len(s.Sites) <= limit {
		return s
	}
	out := &SDKRequests{Omitted: len(s.Sites) - limit}
	if matches == nil {
		out.Sites = s.Sites[:limit]
		return out
	}
	for _, preferred := range []bool{true, false} {
		for _, m := range s.Sites {
			if matches(m) == preferred {
				out.Sites = append(out.Sites, m)
			}
			if len(out.Sites) == limit {
				return out
			}
		}
	}
	return out
}

func (q impactQuery) sdkSite(m discovery.SDKRequest) bool {
	return q.file == m.File && (q.line == 0 || q.line == m.Line || q.line == m.Definition)
}
