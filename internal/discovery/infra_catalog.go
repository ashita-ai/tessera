package discovery

import (
	"regexp"
	"slices"
	"strings"

	"github.com/ashita-ai/tessera/internal/domain"
)

var (
	reSourceScheme     = regexp.MustCompile(`(?i)\b(?:https?|grpcs?|postgres|postgresql|sqlite|redis|rediss|mysql|mongodb\+srv|mongodb|clickhouse|amqp|amqps|nats)$`)
	reSourceHost       = regexp.MustCompile(`(?i)^[a-z0-9][a-z0-9._-]*`)
	reConnectionTarget = regexp.MustCompile(`^[^\s"'\x60,;)]+`)
)

var ignoredEnvVars = map[string]bool{
	"PATH": true, "HOME": true, "USER": true, "PWD": true, "SHELL": true,
	"TERM": true, "LANG": true, "TZ": true, "CI": true, "DEBUG": true,
	"HOSTNAME": true, "TMPDIR": true, "TEMP": true, "TMP": true,
	"GIT_TERMINAL_PROMPT": true,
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
	{
		name:          "google",
		kind:          domain.NodeExternal,
		urlSubstrings: []string{"oauth2.googleapis.com", "accounts.google.com"},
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

func normalizeImageRef(image string) (lower, base string) {
	lower = strings.ToLower(strings.TrimSpace(image))
	// Strip registry prefixes
	for _, pref := range []string{
		"docker.io/library/", "docker.io/", "ghcr.io/", "public.ecr.aws/",
		"gcr.io/", "k8s.gcr.io/", "registry.k8s.io/", "quay.io/",
	} {
		lower = strings.TrimPrefix(lower, pref)
	}
	// Strip tag or digest
	if idx := strings.IndexAny(lower, ":@"); idx > 0 {
		lower = lower[:idx]
	}
	base = lower
	if idx := strings.LastIndexByte(lower, '/'); idx >= 0 {
		base = lower[idx+1:]
	}
	return lower, base
}

// isKubeExternalAddonImage reports whether a container image is a well-known
// off-the-shelf third-party cluster monitoring, collector, or operator add-on.
func isKubeExternalAddonImage(image string) bool {
	if strings.TrimSpace(image) == "" {
		return false
	}
	lower, base := normalizeImageRef(image)
	if base == "kube-state-metrics" || strings.Contains(lower, "kube-state-metrics") {
		return true
	}
	if base == "node-exporter" || strings.Contains(lower, "prometheus/node-exporter") {
		return true
	}
	if base == "opentelemetry-collector" || strings.HasPrefix(base, "opentelemetry-collector-") ||
		base == "otel-collector" || strings.Contains(lower, "otel/opentelemetry-collector") {
		return true
	}
	if base == "fluent-bit" || strings.Contains(lower, "fluent/fluent-bit") {
		return true
	}
	if strings.Contains(lower, "timberio/vector") {
		return true
	}
	if base == "cert-manager" || strings.HasPrefix(base, "cert-manager-") || strings.Contains(lower, "cert-manager/") {
		return true
	}
	return false
}

// classifyKubeImageKind classifies a Kubernetes container image, distinguishing
// databases, queues, third-party cluster infrastructure add-ons, and services.
func classifyKubeImageKind(image string) domain.NodeKind {
	if strings.TrimSpace(image) == "" {
		return domain.NodeService
	}
	if isKubeExternalAddonImage(image) {
		return domain.NodeExternal
	}
	if kind, skip := classifyImageKind(image); !skip && kind != "" {
		return kind
	}
	return domain.NodeService
}

// classifyImageKind determines whether a container image represents a database, queue, or application service.
// Returns (kind, skip): skip=true only for local observability/dev sidecars (jaeger, prometheus, grafana, mailhog).
func classifyImageKind(image string) (domain.NodeKind, bool) {
	if strings.TrimSpace(image) == "" {
		return domain.NodeService, false
	}
	lower, base := normalizeImageRef(image)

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

var (
	reCORSContext = regexp.MustCompile(`(?i)\b(?:CORSMiddleware|allow_origins|allowed_origins|AllowedOrigins|allowOrigins|Access-Control-Allow-Origin|cors\s*\()`)
	reHTTPClient  = regexp.MustCompile(`(?i)\b(?:fetch\s*\(|axios|httpx\.|requests\.|http\.(?:Get|Post|NewRequest)|client\.(?:get|post|put|patch|delete)\s*\()`)
)

func isCORSEnvVar(key string) bool {
	upper := strings.ToUpper(strings.TrimSpace(key))
	if upper == "" {
		return false
	}
	return strings.Contains(upper, "CORS") ||
		strings.Contains(upper, "ALLOW_ORIGIN") ||
		strings.Contains(upper, "ALLOWED_ORIGIN")
}

func isEnvMatchInCORSContext(content string, start, end int) bool {
	// Find enclosing line boundaries
	lineStart := strings.LastIndexByte(content[:start], '\n') + 1
	lineEnd := len(content)
	if nl := strings.IndexByte(content[end:], '\n'); nl >= 0 {
		lineEnd = end + nl
	}
	line := content[lineStart:lineEnd]
	if reHTTPClient.MatchString(line) {
		return false
	}
	if reCORSContext.MatchString(line) {
		return true
	}
	// Look back up to 240 chars within the same call/block (stopping at blank line or statement break)
	winStart := max(0, start-240)
	prefix := content[winStart:start]
	if idx := strings.LastIndex(prefix, "\n\n"); idx >= 0 {
		prefix = prefix[idx+2:]
	}
	if idx := strings.LastIndexByte(prefix, ';'); idx >= 0 {
		prefix = prefix[idx+1:]
	}
	return reCORSContext.MatchString(prefix)
}

func scanEnvKeys(sig *codeSignals, content string, patterns ...*regexp.Regexp) {
	for _, pattern := range patterns {
		for _, loc := range pattern.FindAllStringSubmatchIndex(content, -1) {
			if len(loc) < 4 || loc[2] < 0 || loc[3] < 0 {
				continue
			}
			key := content[loc[2]:loc[3]]
			if ignoredEnvVars[key] {
				continue
			}
			sig.envVars[key] = true
			if isCORSEnvVar(key) || isEnvMatchInCORSContext(content, loc[0], loc[1]) {
				if sig.corsEnvVars == nil {
					sig.corsEnvVars = map[string]bool{}
				}
				sig.corsEnvVars[strings.ToUpper(key)] = true
				continue
			}
			if sig.nonCorsEnvVars == nil {
				sig.nonCorsEnvVars = map[string]bool{}
			}
			sig.nonCorsEnvVars[strings.ToUpper(key)] = true
			checkEnvKeyAndValue(sig, key, "")
		}
	}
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
	if isCORSEnvVar(upperKey) {
		return
	}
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
	if isCORSEnvVar(envKey) {
		return nil
	}
	if rec != nil {
		if targets, ok := rec.destinations[strings.ToUpper(envKey)]; ok {
			return targets
		}
	}
	upper := stripFrontendEnvPrefix(strings.ToUpper(strings.TrimSpace(envKey)))
	stem := ""
	for _, suf := range []string{"_SERVICE_URL", "_API_URL", "_BASE_URL", "_SVC_URL", "_ENDPOINT", "_GRPC_ADDR", "_SERVICE_ADDR", "_API_ADDR", "_SERVICE_URI", "_API_URI", "_URL", "_URI", "_ADDR", "_HOST"} {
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
