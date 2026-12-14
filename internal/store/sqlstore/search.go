package sqlstore

import "strings"

// Escape LIKE metacharacters so service names, fields and URLs are literal
// substrings. Patterns stay bound parameters on both backends.
func searchPattern(query string) string {
	escaped := strings.NewReplacer("!", "!!", "%", "!%", "_", "!_").Replace(strings.TrimSpace(query))
	return "%" + strings.ToLower(escaped) + "%"
}

// Search reviewer values and interface names before pagination. Searching
// serialized JSON directly also matches property names and unrelated raw specs.
func (s *SQLStore) reviewSearch() string {
	values := `EXISTS (SELECT 1 FROM json_tree(c.affected_services) WHERE type = 'text' AND LOWER(atom) LIKE ? ESCAPE '!')
		OR EXISTS (SELECT 1 FROM json_each(c.changes) WHERE LOWER(json_extract(value, '$.interface_name')) LIKE ? ESCAPE '!')`
	if s.dialect == DialectPostgres {
		values = `EXISTS (SELECT 1 FROM jsonb_path_query(c.affected_services, 'strict $.**') AS entries(val)
			WHERE jsonb_typeof(val) = 'string' AND LOWER(val #>> '{}') LIKE ? ESCAPE '!')
			OR EXISTS (SELECT 1 FROM jsonb_array_elements(c.changes) AS interfaces(val)
			WHERE LOWER(val ->> 'interface_name') LIKE ? ESCAPE '!')`
	}
	return `(LOWER(c.id || ' ' || c.title || ' ' || c.description || ' ' || c.source_ref || ' ' || c.commit_sha || ' ' || c.proposed_by_actor || ' ' || COALESCE(s.name,'')) LIKE ? ESCAPE '!'
		OR ` + values + `)`
}
