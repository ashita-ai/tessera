package discovery

import (
	"context"
	"encoding/json"
	"fmt"
	"io/fs"
	"maps"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strings"
	"time"

	"github.com/ashita-ai/tessera/internal/domain"
	"github.com/ashita-ai/tessera/internal/gosource"
)

// AutoDetectOptions controls how AutoDetect scans a repository or directory.
type AutoDetectOptions struct {
	SpecPaths           []string
	SynthesizeContracts bool
	reviewProbes        probeIndex
}

// codeSignals accumulates everything detected from source code and config files for one service.
type codeSignals struct {
	goRoutes      *goRouteIndex
	responses     goResponses
	python        pythonRoutes
	language      string
	routes        map[string]bool
	locations     map[string]string
	calls         []httpCall
	sdkOperations map[string]bool // generated SDK surface, never evidence of a call
	envVars       map[string]bool
	databases     map[string]bool
	configuredDB  map[string]string // environment lookup -> database technology
	opaqueOrigins map[string]bool   // destinations whose base path cannot be inferred
	explicitInfra map[string]bool   // technologies already addressed by a deployment
	queues        map[string]bool
	externalAPIs  map[string]bool
	calledHosts   map[string]string // host -> evidence
	calledEnvRef  map[string]string // envKey -> evidence
	callsLocalAPI bool
}

func newCodeSignals() *codeSignals {
	return &codeSignals{
		routes:        map[string]bool{},
		locations:     map[string]string{},
		envVars:       map[string]bool{},
		databases:     map[string]bool{},
		opaqueOrigins: map[string]bool{},
		explicitInfra: map[string]bool{},
		queues:        map[string]bool{},
		externalAPIs:  map[string]bool{},
		calledHosts:   map[string]string{},
		calledEnvRef:  map[string]string{},
	}
}

// Route extraction patterns
var (
	reGoFramework = regexp.MustCompile(`\.(GET|POST|PUT|PATCH|DELETE|Get|Post|Put|Patch|Delete)\(\s*"(/[^"\s]*)"`)
	reGoGRPCReg   = regexp.MustCompile(`Register([A-Z][A-Za-z0-9_]+)Server\(`)

	reJSRoute       = regexp.MustCompile(`\b(?:app|router|server|fastify|hono|api)\.(get|post|put|patch|delete)\(\s*['"\x60](/[^'"\x60\s]*)['"\x60]`)
	reNextJSHandler = regexp.MustCompile(`export\s+(?:async\s+)?(?:function|const)\s+(GET|POST|PUT|PATCH|DELETE|HEAD|OPTIONS)\b`)

	reColonParam = regexp.MustCompile(`/:([A-Za-z_][A-Za-z0-9_]*)`)
	reFlaskParam = regexp.MustCompile(`<(?:[a-zA-Z_]+:)?([A-Za-z_][A-Za-z0-9_]*)>`)
	reNextParam  = regexp.MustCompile(`\[(?:\.\.\.)?([A-Za-z_][A-Za-z0-9_]*)\]`)
	reBraceParam = regexp.MustCompile(`\{([A-Za-z_][A-Za-z0-9_]*)\}`)
)

// Env var extraction patterns
var (
	reGoEnv     = regexp.MustCompile(`(?:os\.Getenv|os\.LookupEnv|envOr)\(\s*"([A-Z][A-Z0-9_]{1,})"`)
	reJSEnvDot  = regexp.MustCompile(`(?:process\.env|import\.meta\.env)\.([A-Z][A-Z0-9_]{1,})\b`)
	reJSEnvIdx  = regexp.MustCompile(`process\.env\[\s*['"]([A-Z][A-Z0-9_]{1,})['"]\s*\]`)
	rePyEnv     = regexp.MustCompile(`(?:os\.getenv|os\.environ\.get)\(\s*['"]([A-Z][A-Z0-9_]{1,})['"]`)
	rePyEnvIdx  = regexp.MustCompile(`os\.environ\[\s*['"]([A-Z][A-Z0-9_]{1,})['"]\s*\]`)
	reDotEnvKey = regexp.MustCompile(`(?m)^(?:export\s+)?([A-Z][A-Z0-9_]{1,})\s*=`)

	reJSImportLine = regexp.MustCompile(`(?m)(?:from\s+|require\(\s*)['"]([^'"]+)['"]`)
	rePyImportLine = regexp.MustCompile(`(?m)^\s*(?:from\s+([a-zA-Z0-9_.]+)\s+import|import\s+([a-zA-Z0-9_.,\s]+))`)

	rePyProjName = regexp.MustCompile(`(?m)^name\s*=\s*["']([^"']+)["']`)

	reSourceScheme     = regexp.MustCompile(`(?i)\b(?:https?|grpcs?|postgres|postgresql|sqlite|redis|rediss|mysql|mongodb\+srv|mongodb|clickhouse|amqp|amqps|nats)$`)
	reSourceHost       = regexp.MustCompile(`(?i)^[a-z0-9][a-z0-9._-]*`)
	reConnectionTarget = regexp.MustCompile(`^[^\s"'\x60,;)]+`)
	reFrontendAPI      = regexp.MustCompile(`(?:fetch\(\s*['"\x60]/(api|v1)/|proxy\s*:\s*\{)`)
)

var ignoredEnvVars = map[string]bool{
	"PATH": true, "HOME": true, "USER": true, "PWD": true, "SHELL": true,
	"TERM": true, "LANG": true, "TZ": true, "CI": true, "DEBUG": true,
	"HOSTNAME": true, "TMPDIR": true, "TEMP": true, "TMP": true,
	"GIT_TERMINAL_PROMPT": true,
}

var ignoredMarkerDirs = map[string]bool{
	"testdata": true, "test": true, "tests": true, "__tests__": true,
	"examples": true, "example": true, "docs": true, "doc": true,
	"scripts": true, "migrations": true, "e2e": true, "fixtures": true,
	"charts": true, "site": true, "docker": true, "prompts": true, "adrs": true,
	"sdk": true, "sdks": true, "clients": true,
}

type infraPattern struct {
	name          string
	kind          domain.NodeKind
	packages      []string
	uris          []string
	envPrefixes   []string
	exactEnvs     []string
	urlSubstrings []string
}

var dbPatterns = []infraPattern{
	{
		name:        "postgres",
		kind:        domain.NodeDatabase,
		packages:    []string{"github.com/jackc/pgx", "github.com/lib/pq", "gorm.io/driver/postgres", "pg", "postgres", "pg-promise", "@prisma/client", "prisma", "psycopg2", "psycopg", "asyncpg", "pg8000", "pgvector"},
		uris:        []string{"postgres://", "postgresql://"},
		envPrefixes: []string{"POSTGRES_", "PGHOST", "PGDATABASE", "PGUSER", "TIMESCALE_"},
		exactEnvs:   []string{"DATABASE_URL"},
	},
	{
		name:        "qdrant",
		kind:        domain.NodeDatabase,
		packages:    []string{"github.com/qdrant/go-client", "@qdrant/js-client-rest", "qdrant-client", "qdrant_client"},
		envPrefixes: []string{"QDRANT_"},
	},
	{
		name:     "sqlite",
		kind:     domain.NodeDatabase,
		packages: []string{"modernc.org/sqlite", "github.com/mattn/go-sqlite3", "better-sqlite3", "sqlite3", "aiosqlite"},
		uris:     []string{"sqlite://"},
	},
	{
		name:        "redis",
		kind:        domain.NodeDatabase,
		packages:    []string{"github.com/redis/go-redis", "github.com/go-redis/redis", "github.com/gomodule/redigo", "ioredis", "redis", "aioredis"},
		uris:        []string{"redis://", "rediss://"},
		envPrefixes: []string{"REDIS_"},
	},
	{
		name:        "mysql",
		kind:        domain.NodeDatabase,
		packages:    []string{"github.com/go-sql-driver/mysql", "mysql2", "mysql", "pymysql", "mysqlclient", "aiomysql"},
		uris:        []string{"mysql://"},
		envPrefixes: []string{"MYSQL_"},
	},
	{
		name:        "mongodb",
		kind:        domain.NodeDatabase,
		packages:    []string{"go.mongodb.org/mongo-driver", "mongoose", "mongodb", "pymongo", "motor"},
		uris:        []string{"mongodb://", "mongodb+srv://"},
		envPrefixes: []string{"MONGO_", "MONGODB_"},
	},
	{
		name:        "clickhouse",
		kind:        domain.NodeDatabase,
		packages:    []string{"github.com/ClickHouse/clickhouse-go", "@clickhouse/client", "clickhouse-connect", "clickhouse-driver"},
		uris:        []string{"clickhouse://"},
		envPrefixes: []string{"CLICKHOUSE_"},
	},
	{
		name:        "dynamodb",
		kind:        domain.NodeDatabase,
		packages:    []string{"aws-sdk-go-v2/service/dynamodb", "aws-sdk-go/service/dynamodb", "@aws-sdk/client-dynamodb"},
		envPrefixes: []string{"DYNAMODB_"},
	},
}

var queuePatterns = []infraPattern{
	{
		name:        "kafka",
		kind:        domain.NodeQueue,
		packages:    []string{"github.com/twmb/franz-go", "github.com/segmentio/kafka-go", "github.com/IBM/sarama", "github.com/Shopify/sarama", "kafkajs", "confluent-kafka", "confluent_kafka", "aiokafka", "kafka-python"},
		envPrefixes: []string{"KAFKA_"},
	},
	{
		name:        "rabbitmq",
		kind:        domain.NodeQueue,
		packages:    []string{"github.com/rabbitmq/amqp091-go", "github.com/streadway/amqp", "amqplib", "pika", "aio_pika", "aio-pika"},
		uris:        []string{"amqp://", "amqps://"},
		envPrefixes: []string{"RABBITMQ_", "AMQP_"},
	},
	{
		name:        "nats",
		kind:        domain.NodeQueue,
		packages:    []string{"github.com/nats-io/nats.go", "nats", "nats-py"},
		uris:        []string{"nats://"},
		envPrefixes: []string{"NATS_"},
	},
	{
		name:        "sqs",
		kind:        domain.NodeQueue,
		packages:    []string{"aws-sdk-go-v2/service/sqs", "aws-sdk-go/service/sqs", "@aws-sdk/client-sqs"},
		envPrefixes: []string{"SQS_"},
	},
	{
		name:        "pubsub",
		kind:        domain.NodeQueue,
		packages:    []string{"cloud.google.com/go/pubsub", "@google-cloud/pubsub", "google-cloud-pubsub", "google.cloud.pubsub"},
		envPrefixes: []string{"PUBSUB_"},
	},
}

var externalPatterns = []infraPattern{
	{
		name:          "stripe-api",
		kind:          domain.NodeExternal,
		packages:      []string{"github.com/stripe/stripe-go", "stripe"},
		envPrefixes:   []string{"STRIPE_"},
		urlSubstrings: []string{"api.stripe.com"},
	},
	{
		name:          "openai-api",
		kind:          domain.NodeExternal,
		packages:      []string{"github.com/sashabaranov/go-openai", "github.com/openai/openai-go", "openai"},
		envPrefixes:   []string{"OPENAI_"},
		urlSubstrings: []string{"api.openai.com"},
	},
	{
		name:          "anthropic-api",
		kind:          domain.NodeExternal,
		packages:      []string{"github.com/anthropics/anthropic-sdk-go", "@anthropic-ai/sdk", "anthropic"},
		envPrefixes:   []string{"ANTHROPIC_"},
		urlSubstrings: []string{"api.anthropic.com"},
	},
	{
		name:          "github-api",
		kind:          domain.NodeExternal,
		packages:      []string{"github.com/google/go-github", "@octokit/rest", "@octokit/core", "octokit", "pygithub"},
		envPrefixes:   []string{"GITHUB_TOKEN", "GITHUB_API_"},
		urlSubstrings: []string{"api.github.com"},
	},
	{
		name:          "slack-api",
		kind:          domain.NodeExternal,
		packages:      []string{"github.com/slack-go/slack", "@slack/web-api", "@slack/bolt", "slack_sdk", "slack-sdk"},
		envPrefixes:   []string{"SLACK_WEBHOOK", "SLACK_BOT_TOKEN", "SLACK_TOKEN"},
		urlSubstrings: []string{"hooks.slack.com", "slack.com/api"},
	},
	{
		name:          "twilio-api",
		kind:          domain.NodeExternal,
		packages:      []string{"github.com/twilio/twilio-go", "twilio"},
		envPrefixes:   []string{"TWILIO_"},
		urlSubstrings: []string{"api.twilio.com"},
	},
	{
		name:          "sendgrid-api",
		kind:          domain.NodeExternal,
		packages:      []string{"github.com/sendgrid/sendgrid-go", "@sendgrid/mail", "sendgrid"},
		envPrefixes:   []string{"SENDGRID_"},
		urlSubstrings: []string{"api.sendgrid.com"},
	},
	{
		name:          "aws-s3",
		kind:          domain.NodeExternal,
		packages:      []string{"aws-sdk-go-v2/service/s3", "aws-sdk-go/service/s3", "@aws-sdk/client-s3"},
		envPrefixes:   []string{"S3_BUCKET", "AWS_S3_"},
		urlSubstrings: []string{"s3.amazonaws.com"},
	},
	{
		name:        "ollama",
		kind:        domain.NodeExternal,
		packages:    []string{"github.com/ollama/ollama", "ollama"},
		envPrefixes: []string{"OLLAMA_"},
	},
	{
		name:          "betterstack",
		kind:          domain.NodeExternal,
		envPrefixes:   []string{"BETTER_STACK_", "BETTERSTACK_"},
		urlSubstrings: []string{"betterstack.com", "betterstackdata.com", "logtail.com"},
	},
	{
		name:          "infisical",
		kind:          domain.NodeExternal,
		packages:      []string{"@infisical/sdk", "github.com/infisical/go-sdk"},
		envPrefixes:   []string{"INFISICAL_"},
		urlSubstrings: []string{"infisical.com"},
	},
	{
		name:          "supabase",
		kind:          domain.NodeExternal,
		packages:      []string{"@supabase/supabase-js", "@supabase/ssr", "supabase"},
		envPrefixes:   []string{"SUPABASE_"},
		urlSubstrings: []string{"supabase.co"},
	},
	{
		name:          "posthog",
		kind:          domain.NodeExternal,
		packages:      []string{"posthog-js", "posthog-node", "github.com/posthog/posthog-go"},
		envPrefixes:   []string{"POSTHOG_"},
		urlSubstrings: []string{"posthog.com"},
	},
	{
		name:          "aws",
		kind:          domain.NodeExternal,
		packages:      []string{"github.com/aws/aws-sdk-go-v2", "github.com/aws/aws-sdk-go", "@aws-sdk/"},
		envPrefixes:   []string{"AWS_ACCOUNT_", "AWS_REGION", "AWS_ACCESS_KEY", "AWS_SECRET_", "ROUTE53_"},
		urlSubstrings: []string{"amazonaws.com"},
	},
	{
		name:        "autumn",
		kind:        domain.NodeExternal,
		packages:    []string{"autumn-js", "useautumn"},
		envPrefixes: []string{"AUTUMN_"},
	},
	{
		name:          "sentry",
		kind:          domain.NodeExternal,
		packages:      []string{"@sentry/", "github.com/getsentry/sentry-go", "sentry-sdk"},
		envPrefixes:   []string{"SENTRY_"},
		urlSubstrings: []string{"sentry.io"},
	},
	{
		name:          "datadog",
		kind:          domain.NodeExternal,
		envPrefixes:   []string{"DD_API_KEY", "DATADOG_"},
		urlSubstrings: []string{"datadoghq.com"},
	},
	{
		name:        "clerk",
		kind:        domain.NodeExternal,
		packages:    []string{"@clerk/"},
		envPrefixes: []string{"CLERK_"},
	},
	{
		name:          "resend",
		kind:          domain.NodeExternal,
		packages:      []string{"resend", "github.com/resend/resend-go"},
		envPrefixes:   []string{"RESEND_"},
		urlSubstrings: []string{"api.resend.com"},
	},
}

// isOneShotComposeHelper returns true for short-lived init/keygen containers
// (e.g. restart: "no" with alpine/busybox/curl image).
func isOneShotComposeHelper(image, restart string) bool {
	r := strings.ToLower(strings.TrimSpace(restart))
	if r != "no" && r != "never" {
		return false
	}
	lower := strings.ToLower(strings.TrimSpace(image))
	if idx := strings.IndexAny(lower, ":@"); idx > 0 {
		lower = lower[:idx]
	}
	if idx := strings.LastIndexByte(lower, '/'); idx >= 0 {
		lower = lower[idx+1:]
	}
	switch lower {
	case "alpine", "busybox", "debian", "ubuntu", "curl", "curlimages":
		return true
	}
	return false
}

// isComposeFile reports whether a filename matches docker-compose*.yml/yaml or compose*.yml/yaml.
func isComposeFile(lowerBase string) bool {
	if !strings.HasSuffix(lowerBase, ".yml") && !strings.HasSuffix(lowerBase, ".yaml") {
		return false
	}
	return strings.HasPrefix(lowerBase, "docker-compose") ||
		lowerBase == "compose.yml" ||
		lowerBase == "compose.yaml" ||
		strings.HasPrefix(lowerBase, "compose.") ||
		strings.HasPrefix(lowerBase, "compose-")
}

// classifyImageKind determines whether a container image represents a database, queue, or application service.
// Returns (kind, skip): skip=true only for local observability/dev sidecars (jaeger, prometheus, grafana, mailhog).
func classifyImageKind(image string) (domain.NodeKind, bool) {
	if strings.TrimSpace(image) == "" {
		return domain.NodeService, false
	}
	lower := strings.ToLower(strings.TrimSpace(image))
	// Strip registry prefixes
	for _, pref := range []string{"docker.io/library/", "docker.io/", "ghcr.io/", "public.ecr.aws/", "gcr.io/", "quay.io/"} {
		lower = strings.TrimPrefix(lower, pref)
	}
	// Strip tag or digest
	if idx := strings.IndexAny(lower, ":@"); idx > 0 {
		lower = lower[:idx]
	}
	// Match against final image segment as well as full repo path
	base := lower
	if idx := strings.LastIndexByte(lower, '/'); idx >= 0 {
		base = lower[idx+1:]
	}

	// Skip pure local dev/observability plumbing sidecars
	for _, skip := range []string{"jaeger", "all-in-one", "otel-collector", "prometheus", "grafana", "mailhog", "zookeeper"} {
		if base == skip || strings.Contains(lower, "jaegertracing/") || strings.Contains(lower, "otel/") || strings.Contains(lower, "prom/prometheus") || strings.Contains(lower, "grafana/") {
			return domain.NodeService, true
		}
	}

	for _, db := range []string{"postgres", "postgis", "timescaledb", "timescale", "pgvector", "qdrant", "weaviate", "milvus", "chroma", "mysql", "mariadb", "mongo", "redis", "valkey", "memcached", "sqlite", "clickhouse", "elasticsearch", "opensearch", "dynamodb", "cockroach", "cassandra", "scylladb", "neo4j"} {
		if base == db || strings.HasPrefix(base, db+"-") || strings.Contains(base, db) || strings.Contains(lower, db) {
			return domain.NodeDatabase, false
		}
	}
	for _, q := range []string{"kafka", "cp-kafka", "redpanda", "rabbitmq", "nats", "localstack", "pulsar", "activemq", "nsq"} {
		if base == q || strings.HasPrefix(base, q+"-") || strings.Contains(base, q) {
			return domain.NodeQueue, false
		}
	}
	return domain.NodeService, false
}

// discoverCodeMarkerServices inspects directories for go.mod, package.json, pyproject.toml,
// requirements.txt, and Dockerfile to detect services and languages even with zero tessera.yaml/compose/openapi.
func discoverCodeMarkerServices(root fs.FS, absRoot string, svcs map[string]*serviceRecord, ensureSvc func(name, rootPath, source string, kind domain.NodeKind) *serviceRecord, specDirs []string) map[string]bool {
	entryDirs := map[string]bool{}
	var rootMain, cmdMain bool
	unclaimed := map[string]bool{}
	markers := map[string]*projectMarker{}
	getMarker := func(relDir string) *projectMarker {
		relDir = normalizeRelPath(relDir)
		m, ok := markers[relDir]
		if !ok {
			m = &projectMarker{}
			markers[relDir] = m
		}
		return m
	}

	_ = fs.WalkDir(root, ".", func(rel string, d fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return nil
		}
		if d.IsDir() {
			name := d.Name()
			if skipDirs[name] || (strings.HasPrefix(name, ".") && rel != ".") {
				return fs.SkipDir
			}
			if rel != "." && ignoredMarkerDirs[strings.ToLower(name)] {
				return fs.SkipDir
			}
			// Keep marker scan shallow (depth <= 3)
			if rel != "." && strings.Count(rel, "/") >= 3 {
				return fs.SkipDir
			}
			return nil
		}

		if !d.Type().IsRegular() {
			return nil
		}
		base := d.Name()
		lower := strings.ToLower(base)
		relDir := normalizeRelPath(filepath.Dir(rel))

		switch lower {
		case "go.mod":
			m := getMarker(relDir)
			m.hasGoMod = true
			if m.lang == "" {
				m.lang = "go"
			}
			if data, ok := readCandidate(root, rel, 1<<20); ok {
				if mod := gosource.ModuleAt(path.Dir(rel), string(data)); mod.Name != "" {
					if name := deriveGoModuleServiceName(mod.Name); name != "" {
						m.inferredSvc = name
					}
				}
			}
		case "package.json":
			m := getMarker(relDir)
			data, _ := readCandidate(root, rel, 1<<20)
			m.nodePackage(data)
			if m.lang == "" {
				if _, err := fs.Stat(root, joinRel(relDir, "tsconfig.json")); err == nil {
					m.lang = "typescript"
				} else {
					m.lang = "javascript"
				}
			}
		case "pyproject.toml", "requirements.txt":
			data, _ := readCandidate(root, rel, 1<<20)
			getMarker(relDir).pythonPackage(data, lower == "pyproject.toml")
		case "pom.xml", "build.gradle", "build.gradle.kts":
			// A build file can locate an existing workload. A JVM library
			// alone does not imply a separately deployed service.
			if workloadProject(svcs, relDir) != nil {
				if m := getMarker(relDir); m.lang == "" {
					m.lang = "java"
				}
			}
		case "dockerfile":
			getMarker(relDir).docker = true
		default:
			if (!entryDirs[relDir] || lower == "main.go") && markerEntry(root, rel, lower) {
				entryDirs[relDir] = true
				switch rel {
				case "main.go":
					rootMain = true
				case "cmd/main.go":
					cmdMain = true
				}
			}
		}
		return nil
	})
	// Retain packages with a contract, even where they are hosted by
	// another process. Attribute each entry point or document to the
	// closest package, never a sibling or an enclosing workspace.
	nearest := func(dir string) *projectMarker {
		for dir != "" {
			if m := markers[dir]; m != nil {
				return m
			}
			dir = normalizeRelPath(filepath.Dir(dir))
		}
		return nil
	}
	for _, dir := range specDirs {
		if m := nearest(dir); m != nil {
			m.contract = true
		}
	}
	for dir := range entryDirs {
		if m := nearest(dir); m != nil {
			m.launch = true
		}
	}
	alignWorkloadProjects(svcs, markers, unclaimed)

	// Skip image-only compose services (like ollama) when checking code-marker language enrichment
	for _, rec := range svcs {
		if rec.kind != domain.NodeService || rec.imageOnly {
			continue
		}
		if m, ok := markers[rec.rootPath]; ok && m.lang != "" {
			rec.language = m.lang
		} else if strings.HasPrefix(rec.rootPath, "cmd/") {
			if rootM, ok := markers[""]; ok && rootM.hasGoMod {
				rec.language = "go"
			}
		}
	}

	// Build lookup of already-claimed rootPaths
	claimedRoots := map[string]*serviceRecord{}
	appServiceCount := 0
	hasRoot := false
	for _, rec := range svcs {
		if rec.kind == domain.NodeService && !rec.imageOnly {
			appServiceCount++
			if rec.rootPath != "" {
				claimedRoots[rec.rootPath] = rec
			} else {
				hasRoot = true
			}
		}
	}

	// 2. Register subdirectory code-marker services (skip root "" for now)
	for _, dir := range sortedKeys(markers) {
		if dir == "" {
			continue
		}
		m := markers[dir]
		if existing, ok := claimedRoots[dir]; ok {
			if existing.language == "" && m.lang != "" {
				existing.language = m.lang
			}
			continue
		}
		if unclaimed[dir] || !m.runnable(dir) {
			unclaimed[dir] = true
			continue
		}
		// Skip nested subdirs inside an already claimed service root
		insideClaimed := false
		for cr := range claimedRoots {
			if strings.HasPrefix(dir, cr+"/") {
				if parent := markers[cr]; parent != nil && parent.workspace && claimedRoots[cr].source == "code-marker" {
					continue
				}
				insideClaimed = true
				break
			}
		}
		if insideClaimed {
			continue
		}

		name := filepath.Base(dir)
		if m.inferredSvc != "" && isSimpleDirName(name) {
			name = m.inferredSvc
		} else if name == "src" && m.docker {
			// A nested build context commonly lives at <service>/src.
			// Do not create a second service literally named "src".
			parent := filepath.Base(filepath.Dir(dir))
			if rec := svcs[parent]; rec != nil && rec.kind == domain.NodeService {
				name = parent
			}
		}
		rec := ensureSvc(name, dir, "code-marker", domain.NodeService)
		if rec != nil {
			if rec.language == "" {
				rec.language = m.lang
			}
			claimedRoots[dir] = rec
			appServiceCount++
		}
	}

	// Infer a root service only when there is application evidence. A directory
	// alone is not a service. Standalone specs are assigned in the next pass.
	rootM := markers[""]
	// A flat cmd/main.go belongs to the enclosing module unless cmd has
	// its own project. Named cmd/<service> binaries remain independent.
	rootGo := rootM != nil && rootM.hasGoMod && (rootMain ||
		cmdMain && markers["cmd"] == nil && claimedRoots["cmd"] == nil)
	if appServiceCount == 0 || (!hasRoot && rootM != nil && (entryDirs[""] || rootGo)) {
		svcName := filepath.Base(absRoot)
		lang := ""
		if rootM != nil {
			if rootM.inferredSvc != "" {
				svcName = rootM.inferredSvc
			}
			lang = rootM.lang
		}
		if rootGo && rootM.inferredSvc != "" {
			if rec := uniqueModuleImage(svcs, rootM.inferredSvc); rec != nil {
				rec.imageOnly, rec.language = false, "go"
				return unclaimed
			}
		}
		if lang == "" {
			lang = detectLanguageOutside(root, ".", unclaimed)
		}
		if rootM == nil && lang == "" {
			return unclaimed
		}
		if svcName != "" && svcName != "." && svcName != "/" {
			rec := ensureSvc(svcName, "", "code-marker", domain.NodeService)
			if rec != nil && rec.language == "" {
				rec.language = lang
			}
		}
	} else if rootM != nil && rootM.hasGoMod {
		// If root has go.mod and there is exactly 1 Go cmd/<name> service, ensure its language is "go"
		for _, rec := range svcs {
			if rec.kind == domain.NodeService && strings.HasPrefix(rec.rootPath, "cmd/") && rec.language == "" {
				rec.language = "go"
			}
		}
	}
	return unclaimed
}

// analyzeCodebase performs deep static analysis of source files, manifests, and config files
// to extract exposed routes, required env vars, databases, queues, external APIs, outgoing
// service calls, git contributors, and synthesized draft OpenAPI specs.
func analyzeCodebase(
	root fs.FS,
	svcs map[string]*serviceRecord,
	ensureSvc func(name, rootPath, source string, kind domain.NodeKind) *serviceRecord,
	addDep func(domain.InferredDepInfo),
	res *AutoDetectResult,
	synthesizeContracts bool,
	unclaimed map[string]bool,
	readOwners func(string) ([]string, error),
) {
	absRoot := res.RootDir
	signalsBySvc := map[string]*codeSignals{}
	appServices := []*serviceRecord{}
	goServices := []*serviceRecord{}
	byDir := map[string][]string{}

	goRoutes := &goRouteIndex{root: root}
	for _, rec := range svcs {
		if rec.kind == domain.NodeService && !rec.imageOnly {
			signalsBySvc[rec.name] = newCodeSignals()
			signalsBySvc[rec.name].goRoutes = goRoutes
			appServices = append(appServices, rec)
			if rec.language == "go" || strings.HasPrefix(rec.rootPath, "cmd/") {
				goServices = append(goServices, rec)
			}
			byDir[rec.rootPath] = append(byDir[rec.rootPath], rec.name)
		}
	}
	// Resolve shared roots once. Without a unique owner, avoid assigning
	// every source file to the alphabetically first worker.
	ownerByDir := map[string]*serviceRecord{}
	for dir, names := range byDir {
		hint := filepath.Base(dir)
		if dir == "" {
			hint = filepath.Base(absRoot)
		}
		owner := projectOwner(names, svcs, hint)
		if owner == "" {
			var identified []string
			for _, name := range names {
				if len(svcs[name].ifaces) > 0 {
					identified = append(identified, name)
				}
			}
			if len(identified) == 1 {
				owner = identified[0]
			}
		}
		ownerByDir[dir] = svcs[owner]
	}
	// Deterministic ordering for appServices
	sort.Slice(appServices, func(i, j int) bool { return appServices[i].name < appServices[j].name })
	if len(appServices) == 0 {
		return
	}

	// Seed env vars already parsed from docker-compose & k8s into each service's signals
	for _, rec := range appServices {
		sig := signalsBySvc[rec.name]
		// Deployment endpoints were resolved in their namespace. Reuse
		// infrastructure hints without adding unscoped host or key guesses.
		for _, ev := range rec.envVars {
			key := strings.TrimSpace(ev.key)
			if key == "" || ignoredEnvVars[key] {
				continue
			}
			sig.envVars[key] = true
			upper := strings.ToUpper(key)
			if _, explicit := rec.destinations[upper]; !explicit {
				checkEnvKeyAndValue(sig, key, ev.value)
				continue
			}
			infra := newCodeSignals()
			checkEnvKeyAndValue(infra, key, ev.value)
			maps.Copy(sig.databases, infra.databases)
			maps.Copy(sig.queues, infra.queues)
			maps.Copy(sig.externalAPIs, infra.externalAPIs)
			_, host, url := strings.Cut(ev.value, "://")
			if !url {
				host = ev.value
			}
			if addressKey.MatchString(upper) || upper == "PGHOST" || url {
				maps.Copy(sig.explicitInfra, infra.databases)
				maps.Copy(sig.explicitInfra, infra.queues)
				if strings.ContainsAny(strings.TrimRight(host, "/"), "/?#") {
					sig.opaqueOrigins[upper] = true
				}
			}
		}
	}

	// Assign a file path to its owning application service
	assignFileToService := func(relPath string) *serviceRecord {
		for dir := normalizeRelPath(filepath.Dir(relPath)); dir != ""; dir = normalizeRelPath(filepath.Dir(dir)) {
			if owner, ok := ownerByDir[dir]; ok {
				return owner
			}
			if unclaimed[dir] {
				return nil
			}
		}
		if owner, ok := ownerByDir[""]; ok {
			return owner
		}
		if workspace, ok := root.(workspaceFS); ok {
			return workspace.fallbackOwner(relPath)
		}
		ext := strings.ToLower(filepath.Ext(relPath))
		base := strings.ToLower(filepath.Base(relPath))
		if (ext == ".go" || base == "go.mod") && len(goServices) == 1 {
			return goServices[0]
		}
		if len(appServices) == 1 {
			return appServices[0]
		}
		return nil
	}

	grpcCalls := newGRPCCalls(res.Specs, svcs)
	// Walk files for deep code & config analysis
	_ = fs.WalkDir(root, ".", func(rel string, d fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return nil
		}

		if d.IsDir() {
			name := d.Name()
			if skipDirs[name] || (strings.HasPrefix(name, ".") && rel != ".") {
				return fs.SkipDir
			}
			if rel != "." && (name == "testdata" || name == "test" || name == "tests" || name == "__tests__" || name == "fixtures" || name == "examples") {
				return fs.SkipDir
			}
			return nil
		}

		if !d.Type().IsRegular() {
			return nil
		}
		base := d.Name()
		lowerBase := strings.ToLower(base)
		ext := strings.ToLower(filepath.Ext(base))

		// Skip test files for source analysis
		if isTestFile(lowerBase) {
			return nil
		}

		isManifest := lowerBase == "go.mod" || lowerBase == "package.json" || lowerBase == "pyproject.toml" || lowerBase == "requirements.txt"
		isDotEnv := lowerBase == ".env.example" || lowerBase == ".env.sample" || lowerBase == ".env.template" || lowerBase == ".env.local.example"
		isCode := ext == ".go" || ext == ".ts" || ext == ".tsx" || ext == ".js" || ext == ".jsx" || ext == ".mjs" || ext == ".cjs" || ext == ".py" || ext == ".java"

		if !isManifest && !isDotEnv && !isCode {
			return nil
		}

		rec := assignFileToService(rel)
		if rec == nil {
			return nil
		}
		sig := signalsBySvc[rec.name]

		rawBytes, ok := readCandidate(root, rel, 1<<20)
		if !ok {
			return nil
		}
		content := string(rawBytes)
		if isCode {
			grpcCalls.observe(rec.name, rel, content)
		}

		switch {
		case lowerBase == "go.mod":
			if rec.language == "" {
				rec.language = "go"
			}
			analyzeGoMod(sig, content)
			sig.responses.module(rel, content)
		case lowerBase == "package.json":
			analyzePackageJSON(sig, rec, rawBytes)
		case lowerBase == "pyproject.toml" || lowerBase == "requirements.txt":
			if rec.language == "" {
				rec.language = "python"
			}
			analyzePythonManifest(sig, content)
		case isDotEnv:
			analyzeDotEnv(sig, content)
		case ext == ".go":
			if rec.language == "" {
				rec.language = "go"
			}
			analyzeGoSource(sig, rel, content)
		case ext == ".ts" || ext == ".tsx" || ext == ".js" || ext == ".jsx" || ext == ".mjs" || ext == ".cjs":
			if rec.language == "" {
				if ext == ".ts" || ext == ".tsx" {
					rec.language = "typescript"
				} else {
					rec.language = "javascript"
				}
			}
			analyzeJSSource(sig, rel, content)
		case ext == ".py":
			if rec.language == "" {
				rec.language = "python"
			}
			observePythonSDK(sig, rel, content)
			analyzePythonSource(sig, rel, content)
		case ext == ".java":
			if rec.language == "" {
				rec.language = "java"
			}
			analyzeJavaRoutes(sig, rel, content)
		}
		if isCode && len(rec.configs) > 0 {
			rec.readConfiguredTargets(sig, res.serviceBindings, rel, content)
		}
		return nil
	})

	for _, rec := range appServices {
		sig := signalsBySvc[rec.name]
		sig.python.resolve(sig, rec.name, res.Specs)
	}
	grpcCalls.addDependencies(addDep)
	// Use the configured database instance before generic driver signals.
	// Resolving one app's connection never identifies another app's host.
	for _, rec := range appServices {
		sig := signalsBySvc[rec.name]
		for _, key := range sortedKeys(sig.configuredDB) {
			hosts := rec.destinations[key]
			if len(hosts) != 1 {
				continue
			}
			db := svcs[hosts[0]]
			if db == nil {
				continue
			}
			if db.kind == domain.NodeService && db.source == "kubernetes" && !db.hasExplicitR &&
				len(db.ifaces) == 0 && (signalsBySvc[db.name] == nil || len(signalsBySvc[db.name].routes) == 0) {
				db.kind = domain.NodeDatabase
			}
			if db.kind != domain.NodeDatabase {
				continue
			}
			addDep(domain.InferredDepInfo{
				Consumer: rec.name, Producer: db.name, OperationKey: "*",
				Source: "code:database", Evidence: sig.calledEnvRef[key],
			})
			delete(sig.calledEnvRef, key)
			delete(sig.databases, sig.configuredDB[key])
		}
	}

	// A driver or environment key identifies a technology, not an instance.
	// Keep ambiguous requirements on the consumer without choosing a peer.
	// Explicit Compose, manifest and URL references remain independent.
	instances := map[string][]string{}
	patterns := slices.Concat(dbPatterns, queuePatterns)
	for name, rec := range svcs {
		if rec.kind != domain.NodeDatabase && rec.kind != domain.NodeQueue {
			continue
		}
		lower, image := strings.ToLower(name), strings.ToLower(rec.image)
		for _, p := range patterns {
			if rec.kind == p.kind && (strings.Contains(lower, p.name) || strings.Contains(image, p.name)) {
				instances[p.name] = append(instances[p.name], name)
			}
		}
	}

	appServices = alignRootDocument(res, signalsBySvc, svcs, appServices)
	hosts := indexServiceHosts(svcs)
	specs := classifyOpenAPI(res, signalsBySvc, svcs)
	for _, snapshot := range res.ClientSnapshots {
		addDep(domain.InferredDepInfo{Consumer: snapshot.Consumer, Producer: snapshot.Producer, OperationKey: "*", Source: "code:client-snapshot", Evidence: snapshot.RelPath + " → " + snapshot.ProducerPath})
	}

	// Track which services already have an explicit OpenAPI spec
	hasOpenAPI := map[string]bool{}
	for _, sp := range res.Specs {
		if sp.Protocol == domain.ProtocolOpenAPI {
			hasOpenAPI[sp.ServiceName] = true
		}
	}

	var contributors map[string][]string
	if readOwners != nil {
		contributors = collectGitOwners(byDir, readOwners)
	}

	// Finalize RuntimeNeeds, create infra nodes + static edges, infer owners, and synthesize draft OpenAPI
	for _, rec := range appServices {
		sig := signalsBySvc[rec.name]

		// Only source and configuration signals can produce code evidence.
		// Explicit edges also populate runtime needs, but feeding them back
		// into inference would manufacture an extra source for each edge.
		codeDatabases := sortedKeys(sig.databases)
		codeQueues := sortedKeys(sig.queues)
		codeExternal := sortedKeys(sig.externalAPIs)
		for depName := range rec.deps {
			if target, ok := svcs[depName]; ok {
				switch target.kind {
				case domain.NodeDatabase:
					sig.databases[target.name] = true
				case domain.NodeQueue:
					sig.queues[target.name] = true
				case domain.NodeExternal:
					sig.externalAPIs[target.name] = true
				}
			}
		}

		connectInfra := func(needs []string, kind domain.NodeKind) {
			for _, technology := range needs {
				// A driver, username or port is weaker evidence than a
				// deployment endpoint, including an off-cluster address.
				if sig.explicitInfra[technology] {
					continue
				}
				name := technology
				switch names := instances[technology]; len(names) {
				case 0:
					if target := svcs[name]; target != nil && target.kind != kind {
						continue
					}
					ensureSvc(name, "", "code-analysis", kind)
				case 1:
					name = names[0]
					if !svcs[name].matchesCallerNamespace(name, rec) {
						continue
					}
				default:
					continue
				}
				addDep(domain.InferredDepInfo{
					Consumer: rec.name, Producer: name, OperationKey: "*",
					Source: "code:" + string(kind), Evidence: string(kind) + " dependency: " + technology,
				})
			}
		}
		connectInfra(codeDatabases, domain.NodeDatabase)
		connectInfra(codeQueues, domain.NodeQueue)

		// Wire External APIs
		for _, extName := range codeExternal {
			if _, exists := svcs[extName]; !exists {
				ensureSvc(extName, "", "code-analysis", domain.NodeExternal)
			}
			addDep(domain.InferredDepInfo{
				Consumer:     rec.name,
				Producer:     extName,
				OperationKey: "*",
				Source:       "code:external",
				Evidence:     "external API dependency: " + extName,
			})
		}

		// Wire outgoing service-to-service calls inferred from source code URLs & *_SERVICE_URL env vars
		for _, host := range sortedKeys(sig.calledHosts) {
			ev := sig.calledHosts[host]
			target, resolved := res.serviceBindings.forCaller(host, rec)
			if !resolved {
				if dest := serviceHost(host, "", hosts); dest != nil && dest.matchesCallerNamespace(host, rec) {
					target = dest.name
				}
			}
			if target != "" && target != rec.name {
				addDep(domain.InferredDepInfo{
					Consumer:     rec.name,
					Producer:     target,
					OperationKey: "*",
					Source:       "code:http",
					Evidence:     ev,
				})
			}
		}
		for _, envKey := range sortedKeys(sig.calledEnvRef) {
			ev := sig.calledEnvRef[envKey]
			for _, target := range rec.envServices(envKey, svcs) {
				// A frontend origin is frequently only a redirect or CORS
				// target. Keep actual HTTP calls, not a name-only guess.
				if target == rec.name || (isFrontendService(svcs[target]) && strings.HasSuffix(envKey, "FRONTEND_URL")) || (rec.source == "kubernetes" && rec.name == target+"-api") {
					continue
				}
				addDep(domain.InferredDepInfo{
					Consumer:     rec.name,
					Producer:     target,
					OperationKey: "*",
					Source:       "code:env",
					Evidence:     ev,
				})
			}
		}

		// Wire frontend/UI apps (vite proxy or relative /api /v1 fetch) to the primary backend service
		if sig.callsLocalAPI && isFrontendService(rec) {
			if backend := findPrimaryBackendService(absRoot, rec.name, appServices); backend != "" {
				addDep(domain.InferredDepInfo{
					Consumer:     rec.name,
					Producer:     backend,
					OperationKey: "*",
					Source:       "code:http",
					Evidence:     "frontend proxy / relative API calls",
				})
			}
		}

		// Infer real owners from CODEOWNERS + git log
		owners := []string{}
		ownerSeen := map[string]bool{}
		addOwner := func(o string) {
			o = strings.TrimSpace(o)
			if o == "" || ownerSeen[o] {
				return
			}
			ownerSeen[o] = true
			owners = append(owners, o)
		}
		if len(res.CodeOwners) > 0 {
			if co := matchCodeOwner(rec.rootPath, rec.name, res.Specs, res.CodeOwners); co != "" {
				addOwner(co)
			}
		}
		for _, contrib := range contributors[rec.rootPath] {
			addOwner(contrib)
		}

		res.RouteLocations[rec.name] = sig.locations
		for key, location := range sig.locations {
			env := sig.responses.envelope(location)
			if len(env.fields) > 0 {
				if res.envelopes[rec.name] == nil {
					res.envelopes[rec.name] = map[string]responseEnvelope{}
				}
				res.envelopes[rec.name][key] = env
			}
		}
		routes := sortedKeys(sig.routes)
		envVars := sortedKeys(sig.envVars)
		dbs := sortedKeys(sig.databases)
		queues := sortedKeys(sig.queues)
		exts := sortedKeys(sig.externalAPIs)

		if len(routes) > 0 || len(envVars) > 0 || len(dbs) > 0 || len(queues) > 0 || len(exts) > 0 || len(owners) > 0 {
			rec.runtimeNeeds = &domain.RuntimeNeeds{
				EnvVars:        envVars,
				Databases:      dbs,
				Queues:         queues,
				ExternalAPIs:   exts,
				InferredOwners: owners,
				ExposedRoutes:  routes,
				RouteLocations: sig.locations,
			}
		}

		// Synthesize a clean draft OpenAPI 3.0.3 spec when service exposes HTTP routes and has no explicit OpenAPI spec
		if synthesizeContracts && !hasOpenAPI[rec.name] && len(routes) > 0 {
			if specYAML := SynthesizeOpenAPISpec(rec.name, routes); specYAML != "" {
				ifaceName := "inferred-http"
				rec.ifaces[ifaceName] = true
				res.Specs = append(res.Specs, AutoDetectSpec{
					ServiceName:   rec.name,
					InterfaceName: ifaceName,
					RelPath:       fmt.Sprintf("inferred:%s/openapi.yaml", rec.name),
					Protocol:      domain.ProtocolOpenAPI,
					Content:       specYAML,
				})
			}
		}
	}
	addHTTPDependencies(appServices, svcs, signalsBySvc, specs, res, addDep)
}

func analyzeGoMod(sig *codeSignals, content string) {
	for _, line := range strings.Split(content, "\n") {
		fields := strings.Fields(strings.TrimSpace(line))
		if len(fields) == 0 {
			continue
		}
		mod := fields[0]
		if mod == "require" && len(fields) >= 2 {
			mod = fields[1]
		}
		matchPackageToInfra(sig, mod)
	}
}

func analyzePackageJSON(sig *codeSignals, rec *serviceRecord, raw []byte) {
	var pkg struct {
		Dependencies    map[string]string `json:"dependencies"`
		DevDependencies map[string]string `json:"devDependencies"`
	}
	if json.Unmarshal(raw, &pkg) != nil {
		return
	}
	if rec.language == "" {
		if _, ok := pkg.DevDependencies["typescript"]; ok {
			rec.language = "typescript"
		} else if _, ok := pkg.Dependencies["typescript"]; ok {
			rec.language = "typescript"
		} else {
			rec.language = "javascript"
		}
	}
	for dep := range pkg.Dependencies {
		matchPackageToInfra(sig, dep)
	}
	for dep := range pkg.DevDependencies {
		if dep == "prisma" {
			matchPackageToInfra(sig, dep)
		}
	}
}

func analyzePythonManifest(sig *codeSignals, content string) {
	for _, line := range strings.Split(content, "\n") {
		line = strings.TrimSpace(line)
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		// Handle requirements.txt ("psycopg2-binary>=2.9") and pyproject.toml ("\"redis>=5.0\",")
		cleaned := strings.Trim(line, "\"',[] ")
		pkg := strings.FieldsFunc(cleaned, func(r rune) bool {
			return r == '=' || r == '>' || r == '<' || r == '~' || r == '!' || r == '[' || r == ' ' || r == ';'
		})
		if len(pkg) > 0 {
			matchPackageToInfra(sig, strings.ToLower(pkg[0]))
		}
	}
}

func analyzeDotEnv(sig *codeSignals, content string) {
	for _, line := range strings.Split(content, "\n") {
		line = strings.TrimSpace(line)
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		line = strings.TrimPrefix(line, "export ")
		k, v, ok := strings.Cut(line, "=")
		if !ok {
			continue
		}
		k = strings.TrimSpace(k)
		v = strings.Trim(strings.TrimSpace(v), `"'`)
		if k != "" && reDotEnvKey.MatchString(k+"=") && !ignoredEnvVars[k] {
			sig.envVars[k] = true
			checkEnvKeyAndValue(sig, k, v)
		}
	}
}

func scanEnvKeys(sig *codeSignals, content string, patterns ...*regexp.Regexp) {
	for _, pattern := range patterns {
		for _, match := range pattern.FindAllStringSubmatch(content, -1) {
			if key := match[1]; !ignoredEnvVars[key] {
				sig.envVars[key] = true
				checkEnvKeyAndValue(sig, key, "")
			}
		}
	}
}

func analyzeGoSource(sig *codeSignals, relPath, content string) {
	content = analyzeGoHTTP(sig, relPath, content)
	for _, m := range reGoGRPCReg.FindAllStringSubmatch(content, -1) {
		if len(m) > 1 && m[1] != "" {
			sig.routes["GRPC "+m[1]] = true
		}
	}

	if strings.Contains(content, "os.Getenv") || strings.Contains(content, "os.LookupEnv") || strings.Contains(content, "envOr(") {
		scanEnvKeys(sig, content, reGoEnv)
	}

	// Connection URIs & External/Internal URLs
	scanURIsAndURLs(sig, content)
}

func analyzeJSSource(sig *codeSignals, relPath, content string) {
	content = analyzeJSHTTP(sig, relPath, content)
	// Next.js App Router: app/api/.../route.{ts,tsx,js,mjs}
	lowerRel := strings.ToLower(relPath)
	base := filepath.Base(lowerRel)
	if (base == "route.ts" || base == "route.tsx" || base == "route.js" || base == "route.mjs") &&
		(strings.Contains(lowerRel, "/app/api/") || strings.HasPrefix(lowerRel, "app/api/") || strings.Contains(lowerRel, "/src/app/api/")) {
		idx := strings.Index(lowerRel, "app/api/")
		apiPath := "/" + strings.TrimPrefix(filepath.ToSlash(filepath.Dir(relPath[idx:])), "app/")
		apiPath = normalizeRoutePath(apiPath)
		for _, m := range reNextJSHandler.FindAllStringSubmatchIndex(content, -1) {
			sig.addRoute(content[m[2]:m[3]], apiPath, relPath, strings.Count(content[:m[0]], "\n")+1)
		}
	}

	if strings.Contains(content, ".env") {
		scanEnvKeys(sig, content, reJSEnvDot, reJSEnvIdx)
	}

	// Imports -> DB / Queue / External SDKs
	for _, m := range reJSImportLine.FindAllStringSubmatch(content, -1) {
		matchPackageToInfra(sig, m[1])
	}

	if reFrontendAPI.MatchString(content) {
		sig.callsLocalAPI = true
	}

	scanURIsAndURLs(sig, content)
}

func analyzePythonSource(sig *codeSignals, relPath, content string) {
	analyzePythonHTTP(sig, relPath, content)
	sig.python.read(sig, relPath, content)

	masked := maskPythonCommentsAndDocstrings(content)
	if strings.Contains(masked, "os.") {
		scanEnvKeys(sig, masked, rePyEnv, rePyEnvIdx)
	}

	// Imports
	for _, m := range rePyImportLine.FindAllStringSubmatch(masked, -1) {
		if m[1] != "" {
			matchPackageToInfra(sig, strings.TrimSpace(m[1]))
		}
		if m[2] != "" {
			for _, part := range strings.Split(m[2], ",") {
				pkg := strings.Fields(strings.TrimSpace(part))
				if len(pkg) > 0 {
					matchPackageToInfra(sig, pkg[0])
				}
			}
		}
	}

	scanURIsAndURLs(sig, masked)
}

func matchPackageToInfra(sig *codeSignals, pkg string) {
	p := strings.ToLower(strings.TrimSpace(pkg))
	if p == "" || strings.HasPrefix(p, ".") {
		return
	}
	match := func(patterns []infraPattern, dest map[string]bool) {
		for _, pat := range patterns {
			for _, candidate := range pat.packages {
				c := strings.ToLower(candidate)
				if tail, ok := strings.CutPrefix(p, c); ok && (tail == "" || tail[0] == '/' || tail[0] == '.' || tail[0] == '-') {
					dest[pat.name] = true
					return
				}
			}
		}
	}
	match(dbPatterns, sig.databases)
	match(queuePatterns, sig.queues)
	match(externalPatterns, sig.externalAPIs)
}

func stripFrontendEnvPrefix(upperKey string) string {
	for _, pref := range []string{"NEXT_PUBLIC_", "VITE_", "REACT_APP_", "NUXT_PUBLIC_"} {
		if strings.HasPrefix(upperKey, pref) {
			return strings.TrimPrefix(upperKey, pref)
		}
	}
	return upperKey
}

func checkEnvKeyAndValue(sig *codeSignals, key, value string) {
	upperKey := strings.ToUpper(strings.TrimSpace(key))
	strippedKey := stripFrontendEnvPrefix(upperKey)
	lowerVal := strings.ToLower(strings.TrimSpace(value))

	// First check explicit URI schemes in value
	if lowerVal != "" {
		scanURIsAndURLs(sig, value)
	}

	// Recognize prefixed database config keys (e.g. APP_DATABASE_POOL_MAX_CONNS, APP_DB_DSN)
	if (strings.Contains(strippedKey, "_DATABASE_") || strings.HasSuffix(strippedKey, "_DB_DSN") || strings.HasSuffix(strippedKey, "_DATABASE_URL")) &&
		!strings.HasPrefix(lowerVal, "sqlite:") && !strings.HasPrefix(lowerVal, "mysql:") && !strings.HasPrefix(lowerVal, "mongodb") {
		sig.databases["postgres"] = true
	}

	// Match env var prefixes / exact keys to infra patterns
	checkPatterns := func(patterns []infraPattern, dest map[string]bool) {
		for _, pat := range patterns {
			for _, pref := range pat.envPrefixes {
				if strings.HasPrefix(upperKey, pref) || strings.HasPrefix(strippedKey, pref) {
					dest[pat.name] = true
					return
				}
			}
			for _, exact := range pat.exactEnvs {
				if upperKey == exact || strippedKey == exact {
					// If DATABASE_URL explicitly points to sqlite/mysql/mongo, don't also force postgres
					if exact == "DATABASE_URL" && (strings.HasPrefix(lowerVal, "sqlite:") || strings.HasPrefix(lowerVal, "mysql:") || strings.HasPrefix(lowerVal, "mongodb")) {
						continue
					}
					dest[pat.name] = true
					return
				}
			}
		}
	}
	checkPatterns(dbPatterns, sig.databases)
	checkPatterns(queuePatterns, sig.queues)
	checkPatterns(externalPatterns, sig.externalAPIs)

	// Record *_SERVICE_URL / *_API_URL / *_ENDPOINT / *_GRPC_ADDR env vars for service-to-service matching
	for _, suf := range []string{"_SERVICE_URL", "_API_URL", "_BASE_URL", "_ENDPOINT", "_GRPC_ADDR", "_SVC_URL", "_URL", "_ADDR", "_HOST"} {
		if strings.HasSuffix(upperKey, suf) {
			if sig.calledEnvRef[upperKey] == "" {
				sig.calledEnvRef[upperKey] = "env:" + upperKey
			}
			break
		}
	}
}

func scanURIsAndURLs(sig *codeSignals, content string) {
	// Search for the literal delimiter first. Inspect only a short suffix
	// before it (including the word boundary) and the host after it. A URL
	// in one line should not require regex matching the entire source file.
	search, connectionEnd, hostEnd := 0, 0, 0
	for {
		delta := strings.Index(content[search:], "://")
		if delta < 0 {
			return
		}
		sep := search + delta
		search = sep + 3
		rawScheme := reSourceScheme.FindString(content[max(0, sep-40):sep])
		scheme := strings.ToLower(rawScheme)
		if scheme == "" {
			continue
		}
		switch scheme {
		case "http", "https", "grpc", "grpcs":
			if sep-len(rawScheme) < hostEnd {
				continue
			}
			rawHost := reSourceHost.FindString(content[search:])
			hostEnd = search + len(rawHost)
			host := strings.ToLower(rawHost)
			if host != "" {
				recordSourceHost(sig, host)
			}
		default:
			// A second database URI inside an existing connection string
			// is part of its payload, not an independent endpoint.
			if sep-len(rawScheme) < connectionEnd {
				continue
			}
			target := reConnectionTarget.FindString(content[search:])
			if target == "" {
				continue
			}
			connectionEnd = search + len(target)
			uri := scheme + "://"
			for _, pat := range dbPatterns {
				if slices.Contains(pat.uris, uri) {
					sig.databases[pat.name] = true
				}
			}
			for _, pat := range queuePatterns {
				if slices.Contains(pat.uris, uri) {
					sig.queues[pat.name] = true
				}
			}
		}
	}
}

func recordSourceHost(sig *codeSignals, host string) {
	matched := false
	for _, pat := range externalPatterns {
		for _, sub := range pat.urlSubstrings {
			if host == sub || strings.HasSuffix(host, "."+sub) {
				sig.externalAPIs[pat.name] = true
				matched = true
			}
		}
	}
	if !matched && host != "localhost" && host != "127.0.0.1" && host != "0.0.0.0" {
		sig.calledHosts[host] = "url://" + host
	}
}

func (rec *serviceRecord) envServices(envKey string, svcs map[string]*serviceRecord) []string {
	if rec != nil {
		if targets, ok := rec.destinations[strings.ToUpper(envKey)]; ok {
			return targets
		}
	}
	upper := stripFrontendEnvPrefix(strings.ToUpper(strings.TrimSpace(envKey)))
	stem := ""
	for _, suf := range []string{"_SERVICE_URL", "_API_URL", "_BASE_URL", "_SVC_URL", "_ENDPOINT", "_GRPC_ADDR", "_URL", "_ADDR", "_HOST"} {
		if strings.HasSuffix(upper, suf) {
			stem = strings.TrimSuffix(upper, suf)
			break
		}
	}
	if stem == "" || stem == "DATABASE" || stem == "REDIS" || stem == "KAFKA" || stem == "RABBITMQ" || stem == "AMQP" || stem == "MONGO" || stem == "MONGODB" || stem == "MYSQL" || stem == "POSTGRES" || stem == "NATS" || stem == "SLACK_WEBHOOK" || stem == "BASE" || stem == "PUBLIC" || stem == "SITE" || stem == "APP" || stem == "SERVER" || stem == "API" || stem == "HTTP" || stem == "OTLP" || stem == "OTLP_GRPC" || stem == "TESSERA" || stem == "SUPABASE" || stem == "POSTHOG" || stem == "BETTER_STACK_INGESTING" || stem == "BETTER_STACK_QUERY" {
		return nil
	}
	normStem := strings.ToLower(strings.ReplaceAll(stem, "_", "-"))
	// A project may contain a service plus several deployment targets.
	// Prefer an exact service identity over all fuzzy aliases.
	full := strings.ToLower(strings.ReplaceAll(strings.TrimSuffix(upper, "_URL"), "_", "-"))
	for _, name := range []string{full, normStem} {
		if rec := svcs[name]; rec != nil && rec.kind == domain.NodeService {
			return []string{name}
		}
	}
	found := map[string]bool{}
	for name, rec := range svcs {
		if rec.kind != domain.NodeService {
			continue
		}
		ln := strings.ToLower(name)
		if ln == normStem ||
			ln == normStem+"-api" ||
			ln == normStem+"-svc" ||
			ln == normStem+"-service" ||
			ln == normStem+"-worker" ||
			(len(normStem) >= 5 && strings.HasSuffix(ln, "-"+normStem)) ||
			strings.TrimSuffix(strings.TrimSuffix(strings.TrimSuffix(ln, "-api"), "-svc"), "-service") == normStem {
			found[name] = true
		}
	}
	return sortedKeys(found)
}

// SynthesizeOpenAPISpec generates a valid OpenAPI 3.0.3 YAML contract from extracted HTTP routes
// so services without explicit openapi.yaml files immediately have an inspectable contract catalog.
func SynthesizeOpenAPISpec(serviceName string, routes []string) string {
	type routeEntry struct {
		method string
		path   string
	}
	byPath := map[string][]string{}
	for _, r := range routes {
		parts := strings.SplitN(strings.TrimSpace(r), " ", 2)
		if len(parts) != 2 {
			continue
		}
		method := strings.ToUpper(parts[0])
		switch method {
		case "GET", "POST", "PUT", "PATCH", "DELETE", "HEAD", "OPTIONS":
		default:
			continue
		}
		path := normalizeRoutePath(parts[1])
		if path == "" || !strings.HasPrefix(path, "/") {
			continue
		}
		byPath[path] = append(byPath[path], strings.ToLower(method))
	}
	if len(byPath) == 0 {
		return ""
	}

	paths := make([]string, 0, len(byPath))
	for p := range byPath {
		paths = append(paths, p)
	}
	sort.Strings(paths)

	var b strings.Builder
	b.WriteString("openapi: 3.0.3\n")
	b.WriteString("info:\n")
	fmt.Fprintf(&b, "  title: %q\n", serviceName+" (Inferred API)")
	b.WriteString("  version: \"0.1.0-inferred\"\n")
	b.WriteString("  description: \"Automatically synthesized draft contract from source code routes.\"\n")
	b.WriteString("paths:\n")
	for _, p := range paths {
		fmt.Fprintf(&b, "  %q:\n", p)
		methods := uniqueSorted(byPath[p])
		paramMatches := reBraceParam.FindAllStringSubmatch(p, -1)
		for _, m := range methods {
			fmt.Fprintf(&b, "    %s:\n", m)
			fmt.Fprintf(&b, "      summary: %q\n", fmt.Sprintf("Inferred %s %s", strings.ToUpper(m), p))
			if len(paramMatches) > 0 {
				b.WriteString("      parameters:\n")
				seenParam := map[string]bool{}
				for _, pm := range paramMatches {
					if seenParam[pm[1]] {
						continue
					}
					seenParam[pm[1]] = true
					fmt.Fprintf(&b, "        - name: %q\n", pm[1])
					b.WriteString("          in: path\n")
					b.WriteString("          required: true\n")
					b.WriteString("          schema:\n")
					b.WriteString("            type: string\n")
				}
			}
			b.WriteString("      responses:\n")
			b.WriteString("        \"200\":\n")
			b.WriteString("          description: OK\n")
		}
	}
	return b.String()
}

func normalizeRoutePath(p string) string {
	p = strings.TrimSpace(p)
	if p == "" {
		return ""
	}
	if idx := strings.IndexByte(p, '?'); idx >= 0 {
		p = p[:idx]
	}
	if !strings.HasPrefix(p, "/") {
		return ""
	}
	p = reColonParam.ReplaceAllString(p, "/{$1}")
	p = reFlaskParam.ReplaceAllString(p, "{$1}")
	p = reNextParam.ReplaceAllString(p, "{$1}")
	// Collapse duplicate slashes
	for strings.Contains(p, "//") {
		p = strings.ReplaceAll(p, "//", "/")
	}
	if len(p) > 1 {
		p = strings.TrimRight(p, "/")
	}
	return p
}

// Services built from the same directory share its history. Retry one failed
// lookup per scan so a transient Git failure need not drop a contributor.
// A persistently unavailable repository costs at most one extra invocation.
func collectGitOwners(byDir map[string][]string, read func(string) ([]string, error)) map[string][]string {
	owners := make(map[string][]string, len(byDir))
	retried := false
	for _, dir := range sortedKeys(byDir) {
		names, err := read(dir)
		if err != nil && !retried {
			retried = true
			names, err = read(dir)
		}
		if err == nil {
			owners[dir] = names
		}
	}
	return owners
}

func inferGitOwners(absRoot, rootPath string) ([]string, error) {
	const maxOwners = 3
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()

	args := []string{"--literal-pathspecs", "log", "-n", "50", "--format=%an"}
	if rootPath != "" {
		args = append(args, "--", rootPath)
	}
	cmd := exec.CommandContext(ctx, "git", args...)
	cmd.Dir = absRoot
	cmd.Env = append(os.Environ(), "GIT_TERMINAL_PROMPT=0")
	out, err := cmd.Output()
	if err != nil {
		return nil, err
	}
	counts := map[string]int{}
	for _, line := range strings.Split(string(out), "\n") {
		author := strings.TrimSpace(line)
		if author != "" {
			counts[author]++
		}
	}
	if len(counts) == 0 {
		return nil, nil
	}
	type authorCount struct {
		name  string
		count int
	}
	list := make([]authorCount, 0, len(counts))
	for name, c := range counts {
		list = append(list, authorCount{name: name, count: c})
	}
	sort.Slice(list, func(i, j int) bool {
		if list[i].count != list[j].count {
			return list[i].count > list[j].count
		}
		return list[i].name < list[j].name
	})
	if len(list) > maxOwners {
		list = list[:maxOwners]
	}
	res := make([]string, 0, len(list))
	for _, item := range list {
		res = append(res, item.name)
	}
	return res, nil
}

func deriveGoModuleServiceName(mod string) string {
	parts := strings.Split(strings.TrimSpace(mod), "/")
	for i := len(parts) - 1; i >= 0; i-- {
		seg := strings.TrimSpace(parts[i])
		if seg == "" {
			continue
		}
		// Skip semver major suffix like /v2
		if len(seg) >= 2 && seg[0] == 'v' && seg[1] >= '0' && seg[1] <= '9' {
			continue
		}
		return seg
	}
	return ""
}

func cleanPkgName(name string) string {
	name = strings.TrimSpace(name)
	if name == "" {
		return ""
	}
	if idx := strings.LastIndexByte(name, '/'); idx >= 0 && idx+1 < len(name) {
		name = name[idx+1:]
	}
	return strings.TrimPrefix(name, "@")
}

func isSimpleDirName(dirName string) bool {
	lower := strings.ToLower(dirName)
	return lower == "backend" || lower == "server" || lower == "api" || lower == "app" || lower == "web" || lower == "src"
}

func detectLanguageOutside(root fs.FS, start string, unclaimed map[string]bool) string {
	counts := map[string]int{}
	_ = fs.WalkDir(root, start, func(rel string, d fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return nil
		}
		if d.IsDir() {
			if unclaimed[normalizeRelPath(rel)] {
				return fs.SkipDir
			}
			if skipDirs[d.Name()] || (strings.HasPrefix(d.Name(), ".") && rel != start) {
				return fs.SkipDir
			}
			return nil
		}
		if !d.Type().IsRegular() || isTestFile(strings.ToLower(d.Name())) {
			return nil
		}
		switch strings.ToLower(filepath.Ext(d.Name())) {
		case ".go":
			counts["go"]++
		case ".ts", ".tsx":
			counts["typescript"]++
		case ".js", ".jsx", ".mjs":
			counts["javascript"]++
		case ".py":
			counts["python"]++
		}
		return nil
	})
	bestLang := ""
	bestCount := 0
	for l, c := range counts {
		if c > bestCount || (c == bestCount && l < bestLang) {
			bestLang = l
			bestCount = c
		}
	}
	return bestLang
}

func isTestFile(lowerBase string) bool {
	switch ext := filepath.Ext(lowerBase); ext {
	case ".ts", ".tsx", ".js", ".jsx", ".mjs", ".cjs":
		stem := strings.TrimSuffix(lowerBase, ext)
		if strings.HasSuffix(stem, ".test") || strings.HasSuffix(stem, ".spec") || strings.HasSuffix(stem, ".cy") {
			return true
		}
	}
	return strings.HasSuffix(lowerBase, "_test.go") ||
		strings.HasSuffix(lowerBase, "_test.py") ||
		strings.HasPrefix(lowerBase, "test_")
}

func isFrontendService(rec *serviceRecord) bool {
	ln := strings.ToLower(rec.name)
	rp := strings.ToLower(rec.rootPath)
	return rp == "ui" || rp == "frontend" || rp == "web" ||
		strings.HasPrefix(rp, "apps/web") ||
		ln == "ui" || ln == "frontend" || strings.HasSuffix(ln, "-ui") || strings.HasSuffix(ln, "-web") || strings.HasSuffix(ln, "-frontend")
}

func findPrimaryBackendService(absRoot, selfName string, appServices []*serviceRecord) string {
	repoBase := strings.ToLower(filepath.Base(absRoot))
	// 1. Prefer a backend service matching the repo name or rooted at ""
	for _, s := range appServices {
		if s.name == selfName || isFrontendService(s) {
			continue
		}
		if strings.ToLower(s.name) == repoBase || s.rootPath == "" {
			return s.name
		}
	}
	// 2. With several possible backends, a relative path is not enough.
	var candidate string
	for _, s := range appServices {
		if s.name == selfName || isFrontendService(s) {
			continue
		}
		if s.source == "docker-compose" || s.language == "go" || strings.HasSuffix(strings.ToLower(s.name), "-api") {
			if candidate != "" {
				return ""
			}
			candidate = s.name
		}
	}
	return candidate
}

func uniqueSorted(in []string) []string {
	m := map[string]bool{}
	for _, s := range in {
		if s != "" {
			m[s] = true
		}
	}
	return sortedKeys(m)
}
