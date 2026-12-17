package discovery

// NewResponseRead links an updated client to a key added by the same
// comparison. All coordinates here belong to the candidate, even if the
// registration and caller locations in ResponseMapChange refer to the base.
type NewResponseRead struct {
	Consumer string        `json:"consumer"`
	Call     string        `json:"call"`
	Read     ResponseRead  `json:"possible_read"`
	Key      GoResponseKey `json:"key"`
}

// Most comparisons add no keys. Build the candidate caller index lazily,
// using the same registration ownership and wildcard rules as removals.
type rolloutIndex map[calledOperation]RouteRemoval

func (idx *rolloutIndex) addedReads(base *RouteIndex, route RouteRemoval, target string, current *AutoDetectResult) []NewResponseRead {
	if len(current.ResponseReads) == 0 {
		return nil
	}
	before := base.responses[route.ServiceName][route.Route].literal
	updated := current.envelopes[route.ServiceName][target]
	added := map[string]GoResponseKey{}
	for field := range updated.literal.keys {
		if before.keys[field] == "" {
			added[field] = updated.responseKey(field)
		}
	}
	if len(added) == 0 {
		return nil
	}
	if *idx == nil {
		*idx = rolloutIndex{}
		for _, r := range NewRouteIndex(current).routes {
			if len(r.Callers) > 0 {
				(*idx)[calledOperation{r.ServiceName, r.Route}] = r
			}
		}
	}
	after, ok := (*idx)[calledOperation{route.ServiceName, target}]
	if !ok {
		return nil
	}
	// One example per consumer and field. A client already looking for
	// the key before this edit is not a newly introduced rollout risk.
	type usage struct{ consumer, field string }
	seen := map[usage]bool{}
	for _, caller := range route.Callers {
		for _, read := range base.reads[caller.Evidence] {
			seen[usage{caller.Consumer, read.Field}] = true
		}
	}
	var out []NewResponseRead
	for _, caller := range after.Callers {
		for _, read := range current.ResponseReads[caller.Evidence] {
			k := usage{caller.Consumer, read.Field}
			field, ok := added[read.Field]
			if !ok || seen[k] {
				continue
			}
			seen[k] = true
			out = append(out, NewResponseRead{Consumer: caller.Consumer, Call: caller.Evidence, Read: read, Key: field})
		}
	}
	return out
}
