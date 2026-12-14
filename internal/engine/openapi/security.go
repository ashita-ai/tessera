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
type securityPolicy []map[string]securityRequirement

type securityRequirement struct {
	scheme securityScheme
	scopes map[string]bool
}

// Only model the credentials carried by the request. Descriptions, examples
// and bearerFormat do not change how clients authenticate.
type securityScheme struct {
	kind string
	in   string
	name string // API key name or HTTP authentication scheme
}

func (r *resolver) resolveSecurityScheme(name string) (securityScheme, error) {
	if cached, ok := r.schemes[name]; ok {
		return cached, nil
	}
	definitions := asMap(asMap(r.root["components"])["securitySchemes"])
	if r.swagger {
		definitions = asMap(r.root["securityDefinitions"])
	}
	raw, exists := definitions[name]
	if !exists {
		// Some partial contracts specify requirements without definitions.
		// Retain their existing name and scope comparison.
		return securityScheme{}, nil
	}
	def := r.resolve(asMap(raw))
	if r.err != nil {
		return securityScheme{}, fmt.Errorf("security scheme %q: %w", name, r.err)
	}
	var scheme securityScheme
	scheme.kind, _ = def["type"].(string)
	switch scheme.kind {
	case "apiKey":
		scheme.in, _ = def["in"].(string)
		scheme.name, _ = def["name"].(string)
		if scheme.name == "" || (scheme.in != "header" && scheme.in != "query" && scheme.in != "cookie") {
			return securityScheme{}, fmt.Errorf("API key scheme %q needs a name and a header, query or cookie location", name)
		}
	case "http":
		scheme.name, _ = def["scheme"].(string)
		if scheme.name == "" {
			return securityScheme{}, fmt.Errorf("HTTP security scheme %q needs a scheme", name)
		}
	case "basic":
		if r.swagger {
			scheme.kind, scheme.name = "http", "basic"
		}
	case "":
		return securityScheme{}, fmt.Errorf("security scheme %q needs a type", name)
	}
	if r.schemes == nil {
		r.schemes = make(map[string]securityScheme)
	}
	r.schemes[name] = scheme
	return scheme, nil
}

func (s securityScheme) matches(other securityScheme) bool {
	if s.kind == "" || other.kind == "" {
		return true // Unknown transport on at least one side.
	}
	if s.kind != other.kind || s.in != other.in {
		return false
	}
	if s.kind == "http" || s.in == "header" {
		return strings.EqualFold(s.name, other.name)
	}
	return s.name == other.name
}

func (s securityScheme) String() string {
	switch s.kind {
	case "apiKey":
		return fmt.Sprintf("apiKey %s %q", s.in, s.name)
	case "http":
		return "HTTP " + s.name
	default:
		return s.kind
	}
}

func (r *resolver) parseSecurity(raw any) (securityPolicy, error) {
	if raw == nil {
		return nil, nil
	}
	list, ok := raw.([]any)
	if !ok {
		return nil, fmt.Errorf("security must be a list of alternatives")
	}
	var policy securityPolicy
	anonymous := false
	for _, item := range list {
		obj := asMap(item)
		if obj == nil {
			return nil, fmt.Errorf("security alternative must be an object")
		}
		if len(obj) == 0 {
			anonymous = true
			continue
		}
		alternative := make(map[string]securityRequirement, len(obj))
		for _, name := range sortedKeys(obj) {
			scopes, ok := obj[name].([]any)
			if !ok {
				return nil, fmt.Errorf("security scheme %q requires a list of scopes", name)
			}
			scheme, err := r.resolveSecurityScheme(name)
			if err != nil {
				return nil, err
			}
			grants := make(map[string]bool, len(scopes))
			for _, item := range scopes {
				scope, ok := item.(string)
				if !ok {
					return nil, fmt.Errorf("security scheme %q requires string scopes", name)
				}
				grants[scope] = true
			}
			alternative[name] = securityRequirement{scheme: scheme, scopes: grants}
		}
		policy = append(policy, alternative)
	}
	if anonymous {
		return nil, nil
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
				if !ok || !required.scheme.matches(grants.scheme) {
					continue alternatives
				}
				for scope := range required.scopes {
					if !grants.scopes[scope] {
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
			if scopes := sortedKeys(alt[scheme].scopes); len(scopes) > 0 {
				term += "[" + strings.Join(scopes, ", ") + "]"
			}
			if transport := alt[scheme].scheme.String(); transport != "" {
				term += " (" + transport + ")"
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
