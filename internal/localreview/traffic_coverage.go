package localreview

import (
	"strconv"
	"strings"

	"github.com/ashita-ai/tessera/internal/mcp"
)

// Count input records before any output filter or pagination. A service
// can have complete 2xx coverage and no usable declaration for its errors.
type ResponseCoverage map[string]ResponseClass

type ResponseClass struct {
	Records  int64 `json:"records"`
	Checked  int64 `json:"checked"`
	Unlisted int64 `json:"unlisted,omitempty"`
	Range    int64 `json:"range,omitempty"`
	Default  int64 `json:"default,omitempty"`
}

func (c *ResponseCoverage) count(row mcp.TrafficRow, selector string) {
	if *c == nil {
		*c = ResponseCoverage{}
	}
	key := strconv.Itoa(row.Status/100) + "xx"
	group := (*c)[key]
	group.Records += row.Count
	if selector != "" {
		group.Checked += row.Count
		switch {
		case selector == "unlisted":
			group.Unlisted += row.Count
		case selector == "default":
			group.Default += row.Count
		case strings.HasSuffix(selector, "XX"):
			group.Range += row.Count
		}
	}
	(*c)[key] = group
}

func (c TrafficChange) matchesResponse(filter string) bool {
	switch filter {
	case "":
		return true
	case "unchecked":
		return c.ResponseCheck == "" || c.ResponseCheck == "unverified"
	case "fallback":
		for _, selector := range c.statusMatches {
			if selector == "default" || strings.HasSuffix(selector, "XX") {
				return true
			}
		}
		return false
	default:
		return c.ResponseCheck == filter
	}
}
