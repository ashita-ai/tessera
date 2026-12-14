package openapi

import (
	"fmt"
	"sort"
	"strings"

	"github.com/ashita-ai/tessera/internal/domain"
	"github.com/ashita-ai/tessera/internal/engine"
)

// Security requirements are alternatives. Every scheme and scope inside a
// single alternative is mandatory. A nil policy permits anonymous access.
type securityPolicy []map[string]map[string]bool

func parseSecurity(raw any) (securityPolicy, error) {
	if raw == nil {
		return nil, nil
	}
	list, ok := raw.([]any)
	if !ok {
		return nil, fmt.Errorf("security must be a list of alternatives")
	}
	var policy securityPolicy
	for _, item := range list {
		obj := asMap(item)
		if obj == nil {
			return nil, fmt.Errorf("security alternative must be an object")
		}
		if len(obj) == 0 {
			return nil, nil
		}
		alternative := map[string]map[string]bool{}
		for _, name := range sortedKeys(obj) {
			scopes, ok := obj[name].([]any)
			if !ok {
				return nil, fmt.Errorf("security scheme %q requires a list of scopes", name)
			}
			alternative[name] = make(map[string]bool, len(scopes))
			for _, item := range scopes {
				scope, ok := item.(string)
				if !ok {
					return nil, fmt.Errorf("security scheme %q requires string scopes", name)
				}
				alternative[name][scope] = true
			}
		}
		policy = append(policy, alternative)
	}
	return policy, nil
}

// accepts reports whether every client satisfying the previous policy can
// still authenticate using the same credentials and grants.
func (p securityPolicy) accepts(previous securityPolicy) bool {
	if len(p) == 0 {
		return true
	}
	if len(previous) == 0 {
		return false
	}
	for _, credentials := range previous {
		covered := false
	alternatives:
		for _, alternative := range p {
			for scheme, required := range alternative {
				grants, ok := credentials[scheme]
				if !ok {
					continue alternatives
				}
				for scope := range required {
					if !grants[scope] {
						continue alternatives
					}
				}
			}
			covered = true
			break
		}
		if !covered {
			return false
		}
	}
	return true
}

func (p securityPolicy) String() string {
	if len(p) == 0 {
		return "anonymous"
	}
	var alternatives []string
	for _, alt := range p {
		var terms []string
		for _, scheme := range sortedKeys(alt) {
			term := scheme
			if scopes := sortedKeys(alt[scheme]); len(scopes) > 0 {
				term += "[" + strings.Join(scopes, ", ") + "]"
			}
			terms = append(terms, term)
		}
		alternatives = append(alternatives, strings.Join(terms, " AND "))
	}
	sort.Strings(alternatives)
	return strings.Join(alternatives, " OR ")
}

func diffSecurity(op string, old, next securityPolicy, mode domain.CompatibilityMode, changes *[]domain.DiffChange) {
	backward, forward := next.accepts(old), old.accepts(next)
	if backward && forward {
		return
	}
	code := "AUTH_REQUIREMENTS_CHANGED"
	if len(old) == 0 {
		code = "AUTH_REQUIREMENT_ADDED"
	}
	severity := domain.SeverityBreaking
	if backward || forward {
		severity = engine.DirectionalSeverity(mode, !backward)
	}
	*changes = append(*changes, domain.DiffChange{
		Code: code, Operation: op, Path: op + " security", Direction: "auth", Severity: severity,
		OldValue: old.String(), NewValue: next.String(),
		Message: fmt.Sprintf("Authentication on %s changed from %s to %s", op, old, next),
	})
}
