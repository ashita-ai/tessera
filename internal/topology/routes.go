package topology

import (
	"slices"
	"strings"

	"github.com/ashita-ai/tessera/internal/domain"
)

// MatchContractOp returns the key to store for one inferred or observed
// call. A tie keeps the literals from all best matches, redacting any
// remaining request parameters. Thus GET /orders/42 can be grouped under
// GET /orders/{} without asserting either {id} or {orderId} was called.
func MatchContractOp(observed string, contracted map[string]domain.Operation) string {
	matches := MatchContractRoutes(observed, contracted)
	switch len(matches) {
	case 0:
		return ""
	case 1:
		return matches[0]
	}
	method, path, _ := strings.Cut(observed, " ")
	segments := strings.Split(strings.Trim(path, "/"), "/")
	for i := range segments {
		segments[i] = "{}"
	}
	for _, key := range matches {
		_, pattern, _ := strings.Cut(key, " ")
		for i, segment := range strings.Split(strings.Trim(pattern, "/"), "/") {
			if !routeParameter(segment) {
				segments[i] = segment
			}
		}
	}
	return method + " /" + strings.Join(segments, "/")
}

// MatchContractRoute reports ambiguity to callers requiring a unique
// route, such as declaration promotion. A tie has no unique key.
func MatchContractRoute[T any](observed string, contracted map[string]T) (key string, ambiguous bool) {
	matches := MatchContractRoutes(observed, contracted)
	if len(matches) == 1 {
		return matches[0], false
	}
	return "", len(matches) > 1
}

// MatchContractRoutes returns every equally specific match in key order.
// An exact operation, including an explicit route template, wins outright.
func MatchContractRoutes[T any](observed string, contracted map[string]T) []string {
	if _, ok := contracted[observed]; ok {
		return []string{observed}
	}
	method, path, ok := strings.Cut(observed, " ")
	if !ok || len(contracted) == 0 {
		return nil
	}
	segments := strings.Split(strings.Trim(path, "/"), "/")
	var matches []string
	specificity := -1
	for key := range contracted {
		verb, pattern, ok := strings.Cut(key, " ")
		if !ok || verb != method {
			continue
		}
		literals, match := routeSpecificity(segments, pattern)
		if !match || literals < specificity {
			continue
		}
		if literals > specificity {
			specificity = literals
			matches = matches[:0]
		}
		matches = append(matches, key)
	}
	slices.Sort(matches)
	return matches
}

func routeParameter(segment string) bool {
	return len(segment) > 2 && segment[0] == '{' && segment[len(segment)-1] == '}'
}

func routeSpecificity(observed []string, template string) (int, bool) {
	segments := strings.Split(strings.Trim(template, "/"), "/")
	if len(segments) != len(observed) {
		return 0, false
	}
	literals := 0
	for i, segment := range segments {
		if observed[i] != "" && routeParameter(segment) {
			continue
		}
		if segment != observed[i] {
			return 0, false
		}
		literals++
	}
	return literals, true
}
