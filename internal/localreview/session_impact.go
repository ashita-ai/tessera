package localreview

import (
	"bytes"
	"encoding/json"
	"io"
	"math"
	"unicode/utf8"
)

type exploreImpactRequest struct {
	file         string
	line, offset int
}

// This endpoint accepts just three scalar filters. Read the object directly
// so duplicate keys, case-insensitive aliases and explicit nulls cannot
// override a coordinate or silently turn a line lookup into a file lookup.
func decodeExploreImpact(body io.Reader) (exploreImpactRequest, bool) {
	const limit = 4 << 10
	var q exploreImpactRequest
	raw, err := io.ReadAll(io.LimitReader(body, limit+1))
	if err != nil || len(raw) > limit || !utf8.Valid(raw) {
		return q, false
	}
	d := json.NewDecoder(bytes.NewReader(raw))
	d.UseNumber()
	if start, err := d.Token(); err != nil || start != json.Delim('{') {
		return q, false
	}
	seen := map[string]bool{}
	for d.More() {
		key, err := d.Token()
		name, ok := key.(string)
		if err != nil || !ok || seen[name] {
			return q, false
		}
		seen[name] = true
		value, err := d.Token()
		if err != nil {
			return q, false
		}
		switch name {
		case "file":
			q.file, _ = value.(string)
			if !validImpactFile(q.file) {
				return q, false
			}
		case "line", "offset":
			number, ok := value.(json.Number)
			if !ok {
				return q, false
			}
			n, err := number.Int64()
			if err != nil || n < 0 || n > math.MaxInt32 || name == "line" && n == 0 {
				return q, false
			}
			if name == "line" {
				q.line = int(n)
			} else {
				q.offset = int(n)
			}
		default:
			return q, false
		}
	}
	if end, err := d.Token(); err != nil || end != json.Delim('}') {
		return q, false
	}
	_, err = d.Token()
	return q, err == io.EOF && seen["file"]
}
