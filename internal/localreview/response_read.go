package localreview

import (
	"regexp"
	"slices"
	"strings"

	"github.com/ashita-ai/tessera/internal/discovery"
	"github.com/ashita-ai/tessera/internal/domain"
)

func safeResponseRead(read discovery.ResponseRead) bool {
	return read.Location != "" && safeContextHit(ContextHit{Producer: "local", Call: read.Location, Declaration: read.Body, Registration: read.ClientCall})
}

var jsonBody = regexp.MustCompile(`^2([0-9]{2}|XX)\.body\.([a-zA-Z_$][a-zA-Z_$0-9]*)$`)

func (file File) possibleRead(d domain.InferredDepInfo, ch domain.DiffChange) discovery.ResponseRead {
	var read discovery.ResponseRead
	for _, candidate := range file.reads[d.Evidence] {
		if candidate.Field == ch.FieldPath {
			read = candidate
			break
		}
	}
	if read.Location == "" || d.Source != "code:http" || ch.Direction != "response" || d.OperationKey != ch.Operation || len(ch.AffectedOperations) > 1 {
		return discovery.ResponseRead{}
	}
	switch ch.Code {
	case "RESPONSE_FIELD_REMOVED", "RESPONSE_FIELD_MADE_OPTIONAL", "RESPONSE_TYPE_CHANGED", "RESPONSE_MADE_NULLABLE", "RESPONSE_ENUM_REMOVED":
	default:
		return discovery.ResponseRead{}
	}
	// Do not match a same-named error field, nested key, variant or array element.
	path, ok := strings.CutPrefix(ch.Path, ch.Operation+".response.")
	match := jsonBody.FindStringSubmatch(path)
	if !ok || match == nil || match[1] == "04" || match[1] == "05" || match[2] != read.Field {
		return discovery.ResponseRead{}
	}
	return read
}

func (c *AgentCall) addClientCalls(sites []string) {
	for _, site := range sites {
		if site != "" && safeContextHit(ContextHit{Producer: "local", Call: site}) {
			c.ClientCalls = append(c.ClientCalls, site)
		}
	}
}

func (c *AgentCall) addReads(reads []discovery.ResponseRead) {
	for _, read := range reads {
		if !safeResponseRead(read) {
			continue
		}
		if c.Read.Location == "" {
			c.Read = read
		} else {
			c.AdditionalReads = append(c.AdditionalReads, read)
		}
	}
}

// Preserve the primary possible_read for older clients. Keep the queried
// reader first even when the same wrapper is called from many components.
func (c *AgentCall) focusReads(q impactQuery, keys []discovery.GoResponseKey) {
	if len(c.ClientCalls) > 0 {
		// This slice is shared across the location queries in a batch.
		sites := slices.Clone(c.ClientCalls)
		if q.file != "" {
			slices.SortStableFunc(sites, func(a, b string) int {
				if q.matches(a) == q.matches(b) {
					return 0
				}
				if q.matches(a) {
					return -1
				}
				return 1
			})
		}
		c.ClientCalls = sites[:min(4, len(sites))]
		c.OmittedClientCalls = len(sites) - len(c.ClientCalls)
	}
	if len(c.AdditionalReads) == 0 {
		return
	}
	score := func(read discovery.ResponseRead) int {
		switch {
		case q.file != "" && q.matches(read.Location):
			return 0
		case q.file != "" && (q.matches(read.ClientCall) || q.matches(read.Body)):
			return 1
		case slices.ContainsFunc(keys, func(k discovery.GoResponseKey) bool { return k.Field == read.Field }):
			return 2
		}
		return 3
	}
	reads := append([]discovery.ResponseRead{c.Read}, c.AdditionalReads...)
	slices.SortStableFunc(reads, func(a, b discovery.ResponseRead) int { return score(a) - score(b) })
	const limit = 4
	c.Read = reads[0]
	c.AdditionalReads = reads[1:min(len(reads), limit)]
	c.OmittedReads = max(len(reads)-limit, 0)
}
