package discovery

import (
	"strings"

	"github.com/ashita-ai/tessera/internal/domain"
)

type composeDependency struct{ consumer, producer string }

type composeReference struct{ file, service string }

type composeEvidence struct {
	templates map[composeReference]bool
	forwarded []composeReference
	depends   []composeDependency
	databases map[string]bool
}

// Host-only client settings need both an engine-specific key and that
// engine's port. Never interpret credentials, URLs or substitutions here.
func composeDatabaseHost(env envEntry) string {
	if env.src != "docker-compose:env" {
		return ""
	}
	var port string
	switch env.key {
	case "MONGO_HOST", "MONGODB_HOST":
		port = ":27017"
	case "MYSQL_HOST", "MARIADB_HOST":
		port = ":3306"
	case "POSTGRES_HOST", "PGHOST":
		port = ":5432"
	case "REDIS_HOST":
		port = ":6379"
	default:
		return ""
	}
	host, ok := strings.CutSuffix(env.value, port)
	if !ok || strings.ContainsAny(host, "$@/:?# ") {
		return ""
	}
	return host
}

// Scope hints to one Compose document. A service can be corroborated by
// another container's database endpoint or its own server initialization.
func collectComposeDatabaseHints(hints map[string]bool, name string, env []envEntry) {
	keys := map[string]bool{}
	for _, e := range env {
		if host := composeDatabaseHost(e); host != "" && host != name {
			hints[host] = true
		}
		if e.value != "" {
			keys[e.key] = true
		}
	}
	if keys["MYSQL_DATABASE"] && keys["MYSQL_ROOT_PASSWORD"] ||
		keys["MARIADB_DATABASE"] && keys["MARIADB_ROOT_PASSWORD"] ||
		keys["MONGO_INITDB_ROOT_USERNAME"] && keys["MONGO_INITDB_ROOT_PASSWORD"] {
		hints[name] = true
	}
}

// A custom image must agree with a database-shaped service name. Require
// corroboration for every image declaration, regardless of traversal order.
func (c *composeEvidence) recordDatabase(name, image string, confirmed bool) {
	if name != "db" && name != "database" && !strings.HasSuffix(name, "-db") && !strings.HasSuffix(name, "-database") {
		return
	}
	if c.databases == nil {
		c.databases = map[string]bool{}
	}
	base := image[strings.LastIndexByte(image, '/')+1:]
	base, _, _ = strings.Cut(base, ":")
	base, _, _ = strings.Cut(base, "@")
	prior, seen := c.databases[name]
	c.databases[name] = confirmed && base == name && (!seen || prior)
}

func (c *composeEvidence) classifyDatabases(svcs map[string]*serviceRecord) {
	for name, confirmed := range c.databases {
		// Explicit manifests, local projects and builds retain ownership.
		rec := svcs[name]
		if confirmed && rec != nil && rec.kind == domain.NodeService && rec.imageOnly && !rec.hasExplicitR {
			rec.kind = domain.NodeDatabase
		}
	}
}
