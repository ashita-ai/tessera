package discovery

import (
	"cmp"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"net/url"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"github.com/ashita-ai/tessera/internal/domain"
)

const maxQueueFanOut = 8

// queueEvent represents a single SDK-gated producer or consumer registration
// extracted from source code.
type queueEvent struct {
	service  string
	broker   string // "kafka", "rabbitmq", "nats", "sqs", "bullmq"
	kind     string // "topic" or "queue"
	role     string // "producer" or "consumer"
	name     string // Tier 1 literal or Tier 2 "$ENV_VAR"
	envVar   string // specific uppercase env var when env-backed
	tier     int    // 1 (0.90) or 2 (0.75)
	location string // repository-relative file:line
}

func (e queueEvent) opKey() string {
	if e.kind == "queue" {
		return "QUEUE " + e.name
	}
	return "TOPIC " + e.name
}

func (e queueEvent) host() string {
	return e.broker + ":" + e.name
}

func (e queueEvent) basePath() string {
	if e.envVar != "" && !isGenericQueueEnvVar(e.envVar) {
		return e.envVar
	}
	return ""
}

type queueBinding struct {
	literal string
	envVar  string
	dynamic bool
}

type queueContractIndex struct {
	events       []queueEvent
	serviceEnvs  map[string]map[string]string // service -> UPPER_ENV -> literal value from compose/k8s
}

func newQueueContractIndex(svcs map[string]*serviceRecord) *queueContractIndex {
	idx := &queueContractIndex{
		serviceEnvs: map[string]map[string]string{},
	}
	for name, rec := range svcs {
		if rec == nil || len(rec.envVars) == 0 {
			continue
		}
		m := map[string]string{}
		for _, ev := range rec.envVars {
			k := strings.ToUpper(strings.TrimSpace(ev.key))
			v := strings.TrimSpace(ev.value)
			if k == "" || v == "" || strings.Contains(v, "$") || strings.Contains(v, "{{") {
				continue
			}
			if _, exists := m[k]; !exists {
				m[k] = v
			}
		}
		if len(m) > 0 {
			idx.serviceEnvs[name] = m
		}
	}
	return idx
}

func (idx *queueContractIndex) add(ev queueEvent) {
	if ev.service == "" || ev.broker == "" || ev.kind == "" || ev.role == "" || ev.name == "" || ev.location == "" {
		return
	}
	if !validQueueName(ev.name) {
		return
	}
	idx.events = append(idx.events, ev)
}

func (idx *queueContractIndex) observe(svcName, relPath, content string) {
	ext := strings.ToLower(filepath.Ext(relPath))
	svcEnvs := idx.serviceEnvs[svcName]
	switch ext {
	case ".go":
		if isGeneratedGoFile(relPath, content) {
			return
		}
		idx.observeGo(svcName, relPath, content, svcEnvs)
	case ".py":
		idx.observePython(svcName, relPath, content, svcEnvs)
	case ".ts", ".tsx", ".js", ".jsx", ".mjs", ".cjs":
		idx.observeJS(svcName, relPath, content, svcEnvs)
	case ".java", ".kt":
		if ext == ".java" && !javaApplicationSource(relPath) {
			return
		}
		idx.observeJVM(svcName, relPath, content, ext == ".kt", svcEnvs)
	case ".cs":
		idx.observeCSharp(svcName, relPath, content, svcEnvs)
	}
}

func (idx *queueContractIndex) resolve(signalsBySvc map[string]*codeSignals, res *AutoDetectResult, addDep func(domain.InferredDepInfo)) {
	if len(idx.events) == 0 {
		return
	}
	slices.SortFunc(idx.events, func(a, b queueEvent) int {
		return cmp.Or(
			cmp.Compare(a.service, b.service),
			cmp.Compare(a.role, b.role),
			cmp.Compare(a.broker, b.broker),
			cmp.Compare(a.kind, b.kind),
			cmp.Compare(a.name, b.name),
			cmp.Compare(a.location, b.location),
		)
	})

	type hostKey struct{ kind, broker, name string }
	type envKey struct{ kind, broker, env string }
	producersByHost := map[hostKey][]queueEvent{}
	producersByEnv := map[envKey][]queueEvent{}

	for _, ev := range idx.events {
		if ev.role != "producer" {
			continue
		}
		opKey := ev.opKey()
		if sig := signalsBySvc[ev.service]; sig != nil {
			if !sig.routes[opKey] {
				sig.routes[opKey] = true
				sig.locations[opKey] = ev.location
			}
		}
		res.Endpoints = append(res.Endpoints, DiscoveredEndpoint{
			ServiceName: ev.service,
			Host:        ev.host(),
			BasePath:    ev.basePath(),
			Source:      ev.kind,
		})
		hk := hostKey{ev.kind, ev.broker, strings.ToLower(ev.name)}
		producersByHost[hk] = append(producersByHost[hk], ev)
		if bp := ev.basePath(); bp != "" {
			ek := envKey{ev.kind, ev.broker, strings.ToUpper(bp)}
			producersByEnv[ek] = append(producersByEnv[ek], ev)
		}
	}

	for _, ev := range idx.events {
		if ev.role != "consumer" {
			continue
		}
		res.OutboundCalls = append(res.OutboundCalls, DiscoveredOutboundCall{
			Consumer:     ev.service,
			Protocol:     ev.kind,
			OperationKey: ev.opKey(),
			TargetHost:   ev.host(),
			TargetEnv:    ev.basePath(),
			CallSite:     ev.location,
		})

		hk := hostKey{ev.kind, ev.broker, strings.ToLower(ev.name)}
		candidates := producersByHost[hk]
		if len(candidates) == 0 && ev.basePath() != "" {
			ek := envKey{ev.kind, ev.broker, strings.ToUpper(ev.basePath())}
			candidates = producersByEnv[ek]
		}
		if len(candidates) == 0 {
			continue
		}

		// Deduplicate distinct producer services and cap fan-out.
		bySvc := map[string]queueEvent{}
		for _, prod := range candidates {
			if prod.service == ev.service {
				continue
			}
			prev, exists := bySvc[prod.service]
			if !exists || prod.tier < prev.tier {
				bySvc[prod.service] = prod
			}
		}
		if len(bySvc) == 0 || len(bySvc) > maxQueueFanOut {
			continue
		}
		for _, prodSvc := range sortedKeys(bySvc) {
			prod := bySvc[prodSvc]
			opKey := ev.opKey()
			if prod.tier == 1 && ev.tier > 1 {
				opKey = prod.opKey()
			}
			addDep(domain.InferredDepInfo{
				Consumer:     ev.service,
				Producer:     prodSvc,
				OperationKey: opKey,
				Source:       "code:queue",
				Evidence:     ev.location,
			})
		}
	}
}

// Generic queue/topic env var denylist for Tier 2 (no literal default or config value).
var genericQueueEnvVars = map[string]bool{
	"TOPIC":                true,
	"TOPICS":               true,
	"QUEUE":                true,
	"QUEUES":               true,
	"QUEUE_URL":            true,
	"QUEUE_NAME":           true,
	"KAFKA_TOPIC":          true,
	"KAFKA_TOPICS":         true,
	"SQS_QUEUE_URL":        true,
	"SQS_QUEUE":            true,
	"SQS_QUEUE_NAME":       true,
	"RABBITMQ_QUEUE":       true,
	"RABBITMQ_EXCHANGE":    true,
	"RABBITMQ_ROUTING_KEY": true,
	"AMQP_QUEUE":           true,
	"AMQP_EXCHANGE":        true,
	"NATS_SUBJECT":         true,
	"SUBJECT":              true,
	"PUBSUB_TOPIC":         true,
	"BROKER_TOPIC":         true,
	"EVENT_TOPIC":          true,
	"MESSAGE_TOPIC":        true,
	"DEFAULT_TOPIC":        true,
	"DEFAULT_QUEUE":        true,
	"INPUT_TOPIC":          true,
	"OUTPUT_TOPIC":         true,
	"EXCHANGE":             true,
	"ROUTING_KEY":          true,
}

func isGenericQueueEnvVar(key string) bool {
	k := strings.ToUpper(strings.TrimSpace(key))
	return k == "" || genericQueueEnvVars[k]
}

var reValidQueueName = regexp.MustCompile(`^\$?[A-Za-z0-9][A-Za-z0-9._:/-]{0,127}$`)

func validQueueName(name string) bool {
	if name == "" || len(name) > 128 {
		return false
	}
	if strings.Contains(name, "://") || strings.ContainsAny(name, " \t\r\n?#=@{}*()") {
		return false
	}
	return reValidQueueName.MatchString(name)
}

func normalizeQueueLiteral(broker, raw string) string {
	s := strings.TrimSpace(raw)
	if s == "" {
		return ""
	}
	if strings.Contains(s, "${") || strings.Contains(s, "{{") || strings.Contains(s, "%s") || strings.Contains(s, "%v") || strings.Contains(s, "{0}") {
		return ""
	}
	if broker == "sqs" && (strings.HasPrefix(s, "http://") || strings.HasPrefix(s, "https://")) {
		u, err := url.Parse(s)
		if err != nil {
			return ""
		}
		trimmed := strings.Trim(u.Path, "/")
		if trimmed == "" {
			return ""
		}
		if idx := strings.LastIndexByte(trimmed, '/'); idx >= 0 {
			s = trimmed[idx+1:]
		} else {
			s = trimmed
		}
	}
	if !validQueueName(s) {
		return ""
	}
	return s
}

func resolveQueueBinding(broker string, b queueBinding, svcEnvs map[string]string) (name, envVar string, tier int, ok bool) {
	if b.dynamic {
		return "", "", 0, false
	}
	envVar = strings.ToUpper(strings.TrimSpace(b.envVar))
	if b.literal != "" {
		if norm := normalizeQueueLiteral(broker, b.literal); norm != "" {
			return norm, envVar, 1, true
		}
		return "", "", 0, false
	}
	if envVar != "" {
		if cfgVal := svcEnvs[envVar]; cfgVal != "" {
			if norm := normalizeQueueLiteral(broker, cfgVal); norm != "" {
				return norm, envVar, 1, true
			}
		}
		if !isGenericQueueEnvVar(envVar) {
			return "$" + envVar, envVar, 2, true
		}
	}
	return "", "", 0, false
}

// rabbitCanonical normalizes a RabbitMQ (exchange, routingKey) pair.
// Non-empty exchange -> kind="topic", name="<exchange>/<key>" (or "<exchange>" if key empty).
// Empty exchange -> kind="queue", name="<key>" (direct/default exchange).
func rabbitCanonical(exchange, key queueBinding, svcEnvs map[string]string) (kind, name, envVar string, tier int, ok bool) {
	exName, exEnv, exTier, exOK := resolveQueueBinding("rabbitmq", exchange, svcEnvs)
	keyName, keyEnv, keyTier, keyOK := resolveQueueBinding("rabbitmq", key, svcEnvs)
	exEmpty := !exchange.dynamic && exchange.literal == "" && exchange.envVar == ""
	if exEmpty {
		if !keyOK {
			return "", "", "", 0, false
		}
		return "queue", keyName, keyEnv, keyTier, true
	}
	if !exOK {
		return "", "", "", 0, false
	}
	if !keyOK {
		if key.dynamic {
			return "", "", "", 0, false
		}
		return "topic", exName, exEnv, exTier, true
	}
	tier = max(exTier, keyTier)
	env := keyEnv
	if env == "" {
		env = exEnv
	}
	return "topic", exName + "/" + keyName, env, tier, true
}

// ---------------------------------------------------------------------------
// Go Queue/Topic Extraction (go/ast)
// ---------------------------------------------------------------------------

func (idx *queueContractIndex) observeGo(svcName, relPath, content string, svcEnvs map[string]string) {
	// Quick pre-check before parsing AST.
	if !strings.Contains(content, "sarama") &&
		!strings.Contains(content, "franz-go") &&
		!strings.Contains(content, "kafka-go") &&
		!strings.Contains(content, "confluent-kafka-go") &&
		!strings.Contains(content, "amqp") &&
		!strings.Contains(content, "nats.go") &&
		!strings.Contains(content, "service/sqs") {
		return
	}
	fset := token.NewFileSet()
	file, err := parser.ParseFile(fset, relPath, content, 0)
	if err != nil {
		return
	}

	var hasSarama, hasKgo, hasKafkaGo, hasConfluent, hasAMQP, hasNATS, hasSQS bool
	for _, imp := range file.Imports {
		p := strings.Trim(imp.Path.Value, `"`)
		switch {
		case strings.Contains(p, "/sarama"):
			hasSarama = true
		case strings.Contains(p, "franz-go/pkg/kgo"):
			hasKgo = true
		case strings.Contains(p, "segmentio/kafka-go"):
			hasKafkaGo = true
		case strings.Contains(p, "confluent-kafka-go"):
			hasConfluent = true
		case strings.Contains(p, "rabbitmq/amqp091-go") || strings.Contains(p, "streadway/amqp"):
			hasAMQP = true
		case strings.Contains(p, "nats-io/nats.go"):
			hasNATS = true
		case strings.Contains(p, "aws-sdk-go-v2/service/sqs") || strings.Contains(p, "aws-sdk-go/service/sqs"):
			hasSQS = true
		}
	}
	if !hasSarama && !hasKgo && !hasKafkaGo && !hasConfluent && !hasAMQP && !hasNATS && !hasSQS {
		return
	}

	bindings := collectGoQueueBindings(file)
	resolveExpr := func(e ast.Expr) queueBinding {
		return resolveGoQueueExpr(e, bindings)
	}
	emit := func(broker, kind, role string, b queueBinding, pos token.Pos) {
		if name, env, tier, ok := resolveQueueBinding(broker, b, svcEnvs); ok {
			idx.add(queueEvent{
				service:  svcName,
				broker:   broker,
				kind:     kind,
				role:     role,
				name:     name,
				envVar:   env,
				tier:     tier,
				location: fmt.Sprintf("%s:%d", relPath, fset.PositionFor(pos, false).Line),
			})
		}
	}

	// Track AMQP QueueBind so Consume on an unbound queue emits direct queue.
	boundAMQPQueues := map[string]bool{}
	type pendingAMQPConsume struct {
		q   queueBinding
		pos token.Pos
	}
	var amqpConsumes []pendingAMQPConsume

	ast.Inspect(file, func(n ast.Node) bool {
		switch node := n.(type) {
		case *ast.CompositeLit:
			typeName := goCompositeTypeName(node.Type)
			switch {
			case hasSarama && typeName == "ProducerMessage":
				if expr := goStructFieldExpr(node, "Topic"); expr != nil {
					emit("kafka", "topic", "producer", resolveExpr(expr), node.Pos())
				}
			case hasKgo && typeName == "Record":
				if expr := goStructFieldExpr(node, "Topic"); expr != nil {
					emit("kafka", "topic", "producer", resolveExpr(expr), node.Pos())
				}
			case hasKafkaGo && (typeName == "Writer" || typeName == "Message"):
				if expr := goStructFieldExpr(node, "Topic"); expr != nil {
					emit("kafka", "topic", "producer", resolveExpr(expr), node.Pos())
				}
			case hasKafkaGo && typeName == "ReaderConfig":
				if expr := goStructFieldExpr(node, "Topic"); expr != nil {
					emit("kafka", "topic", "consumer", resolveExpr(expr), node.Pos())
				}
				if expr := goStructFieldExpr(node, "GroupTopics"); expr != nil {
					for _, elem := range goStringSliceExprs(expr) {
						emit("kafka", "topic", "consumer", resolveExpr(elem), elem.Pos())
					}
				}
			case hasConfluent && typeName == "TopicPartition":
				if expr := goStructFieldExpr(node, "Topic"); expr != nil {
					emit("kafka", "topic", "producer", resolveExpr(expr), node.Pos())
				}
			case hasNATS && typeName == "Msg":
				if expr := goStructFieldExpr(node, "Subject"); expr != nil {
					emit("nats", "topic", "producer", resolveExpr(expr), node.Pos())
				}
			case hasSQS && (typeName == "SendMessageInput" || typeName == "SendMessageBatchInput"):
				if expr := goStructFieldExpr(node, "QueueUrl"); expr != nil {
					emit("sqs", "queue", "producer", resolveExpr(expr), node.Pos())
				}
			case hasSQS && typeName == "ReceiveMessageInput":
				if expr := goStructFieldExpr(node, "QueueUrl"); expr != nil {
					emit("sqs", "queue", "consumer", resolveExpr(expr), node.Pos())
				}
			}

		case *ast.CallExpr:
			sel, ok := node.Fun.(*ast.SelectorExpr)
			if !ok {
				return true
			}
			method := sel.Sel.Name
			switch {
			case hasSarama && method == "ConsumePartition" && len(node.Args) >= 1:
				emit("kafka", "topic", "consumer", resolveExpr(node.Args[0]), node.Pos())
			case hasSarama && method == "Consume" && len(node.Args) >= 2:
				for _, elem := range goStringSliceExprs(node.Args[1]) {
					emit("kafka", "topic", "consumer", resolveExpr(elem), elem.Pos())
				}
			case hasKgo && method == "ConsumeTopics" && len(node.Args) >= 1:
				for _, arg := range node.Args {
					emit("kafka", "topic", "consumer", resolveExpr(arg), arg.Pos())
				}
			case hasKgo && method == "DefaultProduceTopic" && len(node.Args) >= 1:
				emit("kafka", "topic", "producer", resolveExpr(node.Args[0]), node.Pos())
			case hasConfluent && method == "SubscribeTopics" && len(node.Args) >= 1:
				for _, elem := range goStringSliceExprs(node.Args[0]) {
					emit("kafka", "topic", "consumer", resolveExpr(elem), elem.Pos())
				}
			case hasConfluent && method == "Subscribe" && len(node.Args) >= 1:
				emit("kafka", "topic", "consumer", resolveExpr(node.Args[0]), node.Pos())
			case hasAMQP && method == "QueueBind" && len(node.Args) >= 3:
				q := resolveExpr(node.Args[0])
				key := resolveExpr(node.Args[1])
				ex := resolveExpr(node.Args[2])
				if q.literal != "" {
					boundAMQPQueues[q.literal] = true
				}
				if kind, name, env, tier, ok := rabbitCanonical(ex, key, svcEnvs); ok {
					idx.add(queueEvent{
						service:  svcName,
						broker:   "rabbitmq",
						kind:     kind,
						role:     "consumer",
						name:     name,
						envVar:   env,
						tier:     tier,
						location: fmt.Sprintf("%s:%d", relPath, fset.PositionFor(node.Pos(), false).Line),
					})
				}
			case hasAMQP && method == "Publish" && len(node.Args) >= 2:
				ex := resolveExpr(node.Args[0])
				key := resolveExpr(node.Args[1])
				if kind, name, env, tier, ok := rabbitCanonical(ex, key, svcEnvs); ok {
					idx.add(queueEvent{
						service:  svcName,
						broker:   "rabbitmq",
						kind:     kind,
						role:     "producer",
						name:     name,
						envVar:   env,
						tier:     tier,
						location: fmt.Sprintf("%s:%d", relPath, fset.PositionFor(node.Pos(), false).Line),
					})
				}
			case hasAMQP && method == "PublishWithContext" && len(node.Args) >= 3:
				ex := resolveExpr(node.Args[1])
				key := resolveExpr(node.Args[2])
				if kind, name, env, tier, ok := rabbitCanonical(ex, key, svcEnvs); ok {
					idx.add(queueEvent{
						service:  svcName,
						broker:   "rabbitmq",
						kind:     kind,
						role:     "producer",
						name:     name,
						envVar:   env,
						tier:     tier,
						location: fmt.Sprintf("%s:%d", relPath, fset.PositionFor(node.Pos(), false).Line),
					})
				}
			case hasAMQP && (method == "Consume" || method == "ConsumeWithContext"):
				argIdx := 0
				if method == "ConsumeWithContext" {
					argIdx = 1
				}
				if len(node.Args) > argIdx {
					amqpConsumes = append(amqpConsumes, pendingAMQPConsume{
						q:   resolveExpr(node.Args[argIdx]),
						pos: node.Pos(),
					})
				}
			case hasNATS && (method == "Publish" || method == "Request" || method == "RequestWithContext"):
				argIdx := 0
				if method == "RequestWithContext" {
					argIdx = 1
				}
				if len(node.Args) > argIdx {
					emit("nats", "topic", "producer", resolveExpr(node.Args[argIdx]), node.Pos())
				}
			case hasNATS && (method == "Subscribe" || method == "QueueSubscribe" || method == "SubscribeSync" || method == "ChanSubscribe"):
				if len(node.Args) >= 1 {
					emit("nats", "topic", "consumer", resolveExpr(node.Args[0]), node.Pos())
				}
			}
		}
		return true
	})

	for _, c := range amqpConsumes {
		if c.q.literal != "" && boundAMQPQueues[c.q.literal] {
			continue
		}
		emit("rabbitmq", "queue", "consumer", c.q, c.pos)
	}
}

func collectGoQueueBindings(file *ast.File) map[string]queueBinding {
	bindings := map[string]queueBinding{}
	bind := func(name string, b queueBinding) {
		if name == "" || name == "_" {
			return
		}
		prev, exists := bindings[name]
		if exists {
			// Preserve env fallback pattern: x := os.Getenv("K"); if x == "" { x = "default" }
			if prev.envVar != "" && prev.literal == "" && !prev.dynamic && b.literal != "" && !b.dynamic {
				prev.literal = b.literal
				bindings[name] = prev
				return
			}
			if prev != b {
				bindings[name] = queueBinding{dynamic: true}
			}
			return
		}
		bindings[name] = b
	}

	ast.Inspect(file, func(n ast.Node) bool {
		switch node := n.(type) {
		case *ast.ValueSpec:
			for i, ident := range node.Names {
				if i < len(node.Values) {
					bind(ident.Name, resolveGoQueueExpr(node.Values[i], bindings))
				}
			}
		case *ast.AssignStmt:
			if len(node.Lhs) == 1 && len(node.Rhs) == 1 {
				if ident, ok := node.Lhs[0].(*ast.Ident); ok {
					bind(ident.Name, resolveGoQueueExpr(node.Rhs[0], bindings))
				}
			}
		case *ast.IfStmt:
			// Handle `if topic == "" { topic = "orders" }`
			if bin, ok := node.Cond.(*ast.BinaryExpr); ok && bin.Op == token.EQL {
				if ident, ok := bin.X.(*ast.Ident); ok && goStringLit(bin.Y) == "" && isGoStringLit(bin.Y) {
					if node.Body != nil && len(node.Body.List) == 1 {
						if assign, ok := node.Body.List[0].(*ast.AssignStmt); ok && len(assign.Lhs) == 1 && len(assign.Rhs) == 1 {
							if lhs, ok := assign.Lhs[0].(*ast.Ident); ok && lhs.Name == ident.Name {
								if lit, ok := goStringLitOK(assign.Rhs[0]); ok && lit != "" {
									if prev, exists := bindings[ident.Name]; exists && prev.envVar != "" && prev.literal == "" {
										prev.literal = lit
										bindings[ident.Name] = prev
										return false
									}
								}
							}
						}
					}
				}
			}
		}
		return true
	})
	return bindings
}

func resolveGoQueueExpr(e ast.Expr, bindings map[string]queueBinding) queueBinding {
	if e == nil {
		return queueBinding{dynamic: true}
	}
	e = ast.Unparen(e)
	switch x := e.(type) {
	case *ast.BasicLit:
		if x.Kind == token.STRING {
			s, err := strconv.Unquote(x.Value)
			if err == nil {
				return queueBinding{literal: s}
			}
		}
	case *ast.UnaryExpr:
		if x.Op == token.AND {
			return resolveGoQueueExpr(x.X, bindings)
		}
	case *ast.Ident:
		if b, ok := bindings[x.Name]; ok {
			return b
		}
		return queueBinding{dynamic: true}
	case *ast.SelectorExpr:
		if b, ok := bindings[x.Sel.Name]; ok {
			return b
		}
		return queueBinding{dynamic: true}
	case *ast.CallExpr:
		name := goCallName(x)
		// Unwrap pointer/string helpers like aws.String(x), ptr(x), string(x).
		if (name == "String" || name == "StringPtr" || name == "Ptr" || name == "ptr" || name == "string") && len(x.Args) == 1 {
			return resolveGoQueueExpr(x.Args[0], bindings)
		}
		// os.Getenv("KEY")
		if name == "Getenv" && len(x.Args) == 1 {
			if k, ok := goStringLitOK(x.Args[0]); ok && k != "" {
				return queueBinding{envVar: k}
			}
		}
		// envOr("KEY", "default") / getEnv("KEY", "default") / getenvDefault("KEY", "default")
		lower := strings.ToLower(name)
		if (lower == "envor" || lower == "getenv" || lower == "getenvdefault" || lower == "envordefault" || lower == "getenvelse") && len(x.Args) == 2 {
			k, kOK := goStringLitOK(x.Args[0])
			def, defOK := goStringLitOK(x.Args[1])
			if kOK && k != "" {
				if defOK && def != "" {
					return queueBinding{literal: def, envVar: k}
				}
				return queueBinding{envVar: k}
			}
		}
	}
	return queueBinding{dynamic: true}
}

func isGoStringLit(e ast.Expr) bool {
	lit, ok := ast.Unparen(e).(*ast.BasicLit)
	return ok && lit.Kind == token.STRING
}

func goStringLit(e ast.Expr) string {
	s, _ := goStringLitOK(e)
	return s
}

func goStringLitOK(e ast.Expr) (string, bool) {
	lit, ok := ast.Unparen(e).(*ast.BasicLit)
	if !ok || lit.Kind != token.STRING {
		return "", false
	}
	s, err := strconv.Unquote(lit.Value)
	return s, err == nil
}

func goCompositeTypeName(e ast.Expr) string {
	switch x := e.(type) {
	case *ast.Ident:
		return x.Name
	case *ast.SelectorExpr:
		return x.Sel.Name
	case *ast.StarExpr:
		return goCompositeTypeName(x.X)
	}
	return ""
}

func goStructFieldExpr(lit *ast.CompositeLit, field string) ast.Expr {
	for _, elt := range lit.Elts {
		kv, ok := elt.(*ast.KeyValueExpr)
		if !ok {
			continue
		}
		if id, ok := kv.Key.(*ast.Ident); ok && id.Name == field {
			return kv.Value
		}
	}
	return nil
}

func goStringSliceExprs(e ast.Expr) []ast.Expr {
	lit, ok := ast.Unparen(e).(*ast.CompositeLit)
	if !ok {
		return nil
	}
	return lit.Elts
}

// ---------------------------------------------------------------------------
// Comment Masking & Shared Call Argument Helpers (JS/Java/Kotlin/C#)
// ---------------------------------------------------------------------------

// maskCStyleComments replaces // and /* ... */ comments with spaces while
// preserving newlines and string literals so line numbers stay exact.
func maskCStyleComments(src string) string {
	var b strings.Builder
	b.Grow(len(src))
	n := len(src)
	for i := 0; i < n; {
		c := src[i]
		if c == '"' || c == '\'' || c == '`' {
			quote := c
			b.WriteByte(c)
			i++
			for i < n {
				ch := src[i]
				b.WriteByte(ch)
				i++
				if ch == '\\' && i < n && quote != '`' {
					b.WriteByte(src[i])
					i++
					continue
				}
				if ch == quote {
					break
				}
			}
			continue
		}
		if c == '/' && i+1 < n && src[i+1] == '/' {
			for i < n && src[i] != '\n' {
				b.WriteByte(' ')
				i++
			}
			continue
		}
		if c == '/' && i+1 < n && src[i+1] == '*' {
			b.WriteString("  ")
			i += 2
			for i < n {
				if src[i] == '*' && i+1 < n && src[i+1] == '/' {
					b.WriteString("  ")
					i += 2
					break
				}
				if src[i] == '\n' {
					b.WriteByte('\n')
				} else {
					b.WriteByte(' ')
				}
				i++
			}
			continue
		}
		b.WriteByte(c)
		i++
	}
	return b.String()
}

func lineOfOffset(src string, offset int) int {
	if offset <= 0 {
		return 1
	}
	if offset > len(src) {
		offset = len(src)
	}
	return 1 + strings.Count(src[:offset], "\n")
}

// extractBalancedParens returns the inner substring inside `(...)` starting at openIdx
// (where src[openIdx] == '('), plus the closing paren index, or (-1, "") if unbalanced.
func extractBalancedParens(src string, openIdx int) (string, int) {
	if openIdx < 0 || openIdx >= len(src) || src[openIdx] != '(' {
		return "", -1
	}
	depth := 0
	for i := openIdx; i < len(src); i++ {
		c := src[i]
		if c == '"' || c == '\'' || c == '`' {
			quote := c
			i++
			for i < len(src) {
				if src[i] == '\\' && quote != '`' {
					i += 2
					continue
				}
				if src[i] == quote {
					break
				}
				i++
			}
			continue
		}
		switch c {
		case '(':
			depth++
		case ')':
			depth--
			if depth == 0 {
				return src[openIdx+1 : i], i
			}
		}
	}
	return "", -1
}

// splitTopLevelArgs splits comma-separated arguments respecting parens, brackets, braces, and quotes.
func splitTopLevelArgs(argStr string) []string {
	var out []string
	depth := 0
	start := 0
	for i := 0; i < len(argStr); i++ {
		c := argStr[i]
		if c == '"' || c == '\'' || c == '`' {
			quote := c
			i++
			for i < len(argStr) {
				if argStr[i] == '\\' && quote != '`' {
					i += 2
					continue
				}
				if argStr[i] == quote {
					break
				}
				i++
			}
			continue
		}
		switch c {
		case '(', '[', '{':
			depth++
		case ')', ']', '}':
			if depth > 0 {
				depth--
			}
		case ',':
			if depth == 0 {
				out = append(out, strings.TrimSpace(argStr[start:i]))
				start = i + 1
			}
		}
	}
	if tail := strings.TrimSpace(argStr[start:]); tail != "" {
		out = append(out, tail)
	}
	return out
}

// parsePlainStringLit returns the unquoted string if expr is a plain single- or double-quoted
// (or non-interpolated backtick) string literal.
func parsePlainStringLit(expr string) (string, bool) {
	s := strings.TrimSpace(expr)
	if len(s) < 2 {
		return "", false
	}
	q := s[0]
	if (q != '"' && q != '\'' && q != '`') || s[len(s)-1] != q {
		return "", false
	}
	inner := s[1 : len(s)-1]
	// Reject unescaped inner quotes (means it's concatenated like "a" + "b").
	for i := 0; i < len(inner); i++ {
		if inner[i] == '\\' && q != '`' {
			i++
			continue
		}
		if inner[i] == q {
			return "", false
		}
	}
	if q == '`' && strings.Contains(inner, "${") {
		return "", false
	}
	return inner, true
}

var reSimpleIdent = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*$`)

func resolveIdentOrMember(expr string, bindings map[string]queueBinding) (queueBinding, bool) {
	s := strings.TrimSpace(expr)
	if b, ok := bindings[s]; ok {
		return b, true
	}
	if idx := strings.LastIndexByte(s, '.'); idx >= 0 && idx+1 < len(s) {
		member := s[idx+1:]
		if b, ok := bindings[member]; ok {
			return b, true
		}
	}
	return queueBinding{}, false
}

// ---------------------------------------------------------------------------
// Python Queue/Topic Extraction
// ---------------------------------------------------------------------------

var (
	rePyQueueAssign = regexp.MustCompile(`(?m)^[ \t]*(?:self\.)?([A-Za-z_][A-Za-z0-9_]*)\s*(?::\s*[^=\n]+)?=\s*([^\n]+)`)
	rePyEnvDefault  = regexp.MustCompile(`^(?:os\.getenv|os\.environ\.get)\(\s*['"]([A-Z][A-Z0-9_]+)['"]\s*,\s*['"]([^'"]+)['"]\s*\)$`)
	rePyEnvOrDef    = regexp.MustCompile(`^(?:os\.getenv|os\.environ\.get)\(\s*['"]([A-Z][A-Z0-9_]+)['"]\s*\)\s+or\s+['"]([^'"]+)['"]$`)
	rePyEnvOnly     = regexp.MustCompile(`^(?:os\.getenv|os\.environ\.get)\(\s*['"]([A-Z][A-Z0-9_]+)['"]\s*\)$|^os\.environ\[\s*['"]([A-Z][A-Z0-9_]+)['"]\s*\]$`)
	rePyCallStart   = regexp.MustCompile(`\b(produce|send|send_and_wait|subscribe|KafkaConsumer|AIOKafkaConsumer|basic_publish|queue_bind|basic_consume|send_message|send_message_batch|receive_message|publish)\s*\(`)
)

func (idx *queueContractIndex) observePython(svcName, relPath, content string, svcEnvs map[string]string) {
	masked := maskPythonCommentsAndDocstrings(content)
	hasKafka := hasPyImport(masked, "confluent_kafka", "kafka", "aiokafka")
	hasPika := hasPyImport(masked, "pika", "aio_pika")
	hasNATS := hasPyImport(masked, "nats")
	hasBotoSQS := hasPyImport(masked, "boto3") && (strings.Contains(masked, "'sqs'") || strings.Contains(masked, `"sqs"`))
	if !hasKafka && !hasPika && !hasNATS && !hasBotoSQS {
		return
	}

	bindings := map[string]queueBinding{}
	for _, m := range rePyQueueAssign.FindAllStringSubmatch(masked, -1) {
		name := m[1]
		rhs := strings.TrimSpace(m[2])
		b := parsePythonQueueExpr(rhs, bindings)
		if prev, exists := bindings[name]; exists && prev != b {
			bindings[name] = queueBinding{dynamic: true}
		} else {
			bindings[name] = b
		}
	}

	emit := func(broker, kind, role string, b queueBinding, line int) {
		if name, env, tier, ok := resolveQueueBinding(broker, b, svcEnvs); ok {
			idx.add(queueEvent{
				service:  svcName,
				broker:   broker,
				kind:     kind,
				role:     role,
				name:     name,
				envVar:   env,
				tier:     tier,
				location: fmt.Sprintf("%s:%d", relPath, line),
			})
		}
	}

	boundPikaQueues := map[string]bool{}
	type pendingPikaConsume struct {
		q    queueBinding
		line int
	}
	var pikaConsumes []pendingPikaConsume

	for _, loc := range rePyCallStart.FindAllStringSubmatchIndex(masked, -1) {
		callName := masked[loc[2]:loc[3]]
		openParen := loc[1] - 1
		argStr, _ := extractBalancedParens(masked, openParen)
		if argStr == "" {
			continue
		}
		line := lineOfOffset(masked, loc[0])
		args := splitTopLevelArgs(argStr)
		posArgs, kwArgs := splitPythonKwArgs(args)

		switch callName {
		case "produce", "send", "send_and_wait":
			if !hasKafka {
				continue
			}
			var expr string
			if v, ok := kwArgs["topic"]; ok {
				expr = v
			} else if len(posArgs) >= 1 {
				expr = posArgs[0]
			}
			if expr != "" {
				emit("kafka", "topic", "producer", parsePythonQueueExpr(expr, bindings), line)
			}
		case "subscribe":
			if hasKafka {
				var expr string
				if v, ok := kwArgs["topics"]; ok {
					expr = v
				} else if len(posArgs) >= 1 {
					expr = posArgs[0]
				}
				for _, item := range unwrapListExpr(expr) {
					emit("kafka", "topic", "consumer", parsePythonQueueExpr(item, bindings), line)
				}
			} else if hasNATS && len(posArgs) >= 1 {
				emit("nats", "topic", "consumer", parsePythonQueueExpr(posArgs[0], bindings), line)
			}
		case "publish":
			if hasNATS && len(posArgs) >= 1 {
				emit("nats", "topic", "producer", parsePythonQueueExpr(posArgs[0], bindings), line)
			}
		case "KafkaConsumer", "AIOKafkaConsumer":
			if !hasKafka {
				continue
			}
			for _, pa := range posArgs {
				emit("kafka", "topic", "consumer", parsePythonQueueExpr(pa, bindings), line)
			}
		case "basic_publish":
			if !hasPika {
				continue
			}
			exExpr, keyExpr := "", ""
			if v, ok := kwArgs["exchange"]; ok {
				exExpr = v
			} else if len(posArgs) >= 1 {
				exExpr = posArgs[0]
			}
			if v, ok := kwArgs["routing_key"]; ok {
				keyExpr = v
			} else if len(posArgs) >= 2 {
				keyExpr = posArgs[1]
			}
			if keyExpr == "" && exExpr == "" {
				continue
			}
			exB := parsePythonQueueExpr(exExpr, bindings)
			if exExpr == "" {
				exB = queueBinding{}
			}
			keyB := parsePythonQueueExpr(keyExpr, bindings)
			if kind, name, env, tier, ok := rabbitCanonical(exB, keyB, svcEnvs); ok {
				idx.add(queueEvent{
					service:  svcName,
					broker:   "rabbitmq",
					kind:     kind,
					role:     "producer",
					name:     name,
					envVar:   env,
					tier:     tier,
					location: fmt.Sprintf("%s:%d", relPath, line),
				})
			}
		case "queue_bind":
			if !hasPika {
				continue
			}
			qExpr, exExpr, keyExpr := "", "", ""
			if v, ok := kwArgs["queue"]; ok {
				qExpr = v
			} else if len(posArgs) >= 1 {
				qExpr = posArgs[0]
			}
			if v, ok := kwArgs["exchange"]; ok {
				exExpr = v
			} else if len(posArgs) >= 2 {
				exExpr = posArgs[1]
			}
			if v, ok := kwArgs["routing_key"]; ok {
				keyExpr = v
			} else if len(posArgs) >= 3 {
				keyExpr = posArgs[2]
			}
			if qB := parsePythonQueueExpr(qExpr, bindings); qB.literal != "" {
				boundPikaQueues[qB.literal] = true
			}
			exB := parsePythonQueueExpr(exExpr, bindings)
			if exExpr == "" {
				exB = queueBinding{}
			}
			keyB := parsePythonQueueExpr(keyExpr, bindings)
			if keyExpr == "" {
				keyB = queueBinding{}
			}
			if kind, name, env, tier, ok := rabbitCanonical(exB, keyB, svcEnvs); ok {
				idx.add(queueEvent{
					service:  svcName,
					broker:   "rabbitmq",
					kind:     kind,
					role:     "consumer",
					name:     name,
					envVar:   env,
					tier:     tier,
					location: fmt.Sprintf("%s:%d", relPath, line),
				})
			}
		case "basic_consume":
			if !hasPika {
				continue
			}
			qExpr := kwArgs["queue"]
			if qExpr == "" && len(posArgs) >= 1 {
				qExpr = posArgs[0]
			}
			if qExpr != "" {
				pikaConsumes = append(pikaConsumes, pendingPikaConsume{
					q:    parsePythonQueueExpr(qExpr, bindings),
					line: line,
				})
			}
		case "send_message", "send_message_batch":
			if !hasBotoSQS {
				continue
			}
			if qExpr := kwArgs["QueueUrl"]; qExpr != "" {
				emit("sqs", "queue", "producer", parsePythonQueueExpr(qExpr, bindings), line)
			}
		case "receive_message":
			if !hasBotoSQS {
				continue
			}
			if qExpr := kwArgs["QueueUrl"]; qExpr != "" {
				emit("sqs", "queue", "consumer", parsePythonQueueExpr(qExpr, bindings), line)
			}
		}
	}

	for _, c := range pikaConsumes {
		if c.q.literal != "" && boundPikaQueues[c.q.literal] {
			continue
		}
		emit("rabbitmq", "queue", "consumer", c.q, c.line)
	}
}

var rePyImportSingleLine = regexp.MustCompile(`(?m)^[ \t]*(?:from[ \t]+([a-zA-Z0-9_.]+)[ \t]+import|import[ \t]+([a-zA-Z0-9_., \t]+))`)

func hasPyImport(masked string, pkgs ...string) bool {
	for _, m := range rePyImportSingleLine.FindAllStringSubmatch(masked, -1) {
		if m[1] != "" {
			root := strings.SplitN(strings.TrimSpace(m[1]), ".", 2)[0]
			if slices.Contains(pkgs, root) {
				return true
			}
		}
		if m[2] != "" {
			for _, part := range strings.Split(m[2], ",") {
				fields := strings.Fields(strings.TrimSpace(part))
				if len(fields) > 0 {
					root := strings.SplitN(fields[0], ".", 2)[0]
					if slices.Contains(pkgs, root) {
						return true
					}
				}
			}
		}
	}
	return false
}

func parsePythonQueueExpr(expr string, bindings map[string]queueBinding) queueBinding {
	s := strings.TrimSpace(expr)
	if s == "" {
		return queueBinding{dynamic: true}
	}
	if lit, ok := parsePlainStringLit(s); ok {
		return queueBinding{literal: lit}
	}
	if m := rePyEnvDefault.FindStringSubmatch(s); m != nil {
		return queueBinding{literal: m[2], envVar: m[1]}
	}
	if m := rePyEnvOrDef.FindStringSubmatch(s); m != nil {
		return queueBinding{literal: m[2], envVar: m[1]}
	}
	if m := rePyEnvOnly.FindStringSubmatch(s); m != nil {
		k := m[1]
		if k == "" {
			k = m[2]
		}
		return queueBinding{envVar: k}
	}
	if b, ok := resolveIdentOrMember(s, bindings); ok {
		return b
	}
	return queueBinding{dynamic: true}
}

func splitPythonKwArgs(args []string) (pos []string, kw map[string]string) {
	kw = map[string]string{}
	for _, a := range args {
		if k, v, ok := splitKwArg(a); ok {
			kw[k] = v
		} else {
			pos = append(pos, a)
		}
	}
	return pos, kw
}

func splitKwArg(arg string) (key, val string, ok bool) {
	eq := strings.IndexByte(arg, '=')
	if eq <= 0 {
		return "", "", false
	}
	if eq+1 < len(arg) && arg[eq+1] == '=' {
		return "", "", false
	}
	k := strings.TrimSpace(arg[:eq])
	if !reSimpleIdent.MatchString(k) {
		return "", "", false
	}
	return k, strings.TrimSpace(arg[eq+1:]), true
}

func unwrapListExpr(expr string) []string {
	s := strings.TrimSpace(expr)
	if len(s) >= 2 && ((s[0] == '[' && s[len(s)-1] == ']') || (s[0] == '(' && s[len(s)-1] == ')') || (s[0] == '{' && s[len(s)-1] == '}')) {
		return splitTopLevelArgs(s[1 : len(s)-1])
	}
	if s == "" {
		return nil
	}
	return []string{s}
}

// ---------------------------------------------------------------------------
// TS / JS Queue/Topic Extraction
// ---------------------------------------------------------------------------

var (
	reJSQueueDecl   = regexp.MustCompile(`(?m)\b(?:const|let|var)\s+([A-Za-z_][A-Za-z0-9_]*)\s*(?::\s*[^=\n]+)?=\s*([^;\n]+)`)
	reJSEnvFallback = regexp.MustCompile(`^(?:process\.env\.([A-Z][A-Z0-9_]+)|process\.env\[\s*['"]([A-Z][A-Z0-9_]+)['"]\s*\])\s*(?:\?\?|\|\|)\s*['"]([^'"]+)['"]$`)
	reJSEnvOnly     = regexp.MustCompile(`^process\.env\.([A-Z][A-Z0-9_]+)$|^process\.env\[\s*['"]([A-Z][A-Z0-9_]+)['"]\s*\]$`)
	reJSCall         = regexp.MustCompile(`(?:\bnew\s+(Queue|Worker|SendMessageCommand|SendMessageBatchCommand|ReceiveMessageCommand)|\.(send|sendBatch|subscribe|publish|sendToQueue|bindQueue|consume|request))\s*\(`)
	reJSObjField     = regexp.MustCompile(`\b(topic|topics|QueueUrl)\s*:\s*`)
	reJSObjShorthand = regexp.MustCompile(`(?:^|[{,\s])(topic|topics|QueueUrl)\s*(?:[,}])`)
)

func (idx *queueContractIndex) observeJS(svcName, relPath, content string, svcEnvs map[string]string) {
	masked := maskCStyleComments(content)
	var hasKafkaJS, hasBullMQ, hasAMQP, hasNATS, hasSQS bool
	for _, m := range reJSImportLine.FindAllStringSubmatch(masked, -1) {
		pkg := m[1]
		switch {
		case pkg == "kafkajs" || strings.HasPrefix(pkg, "kafkajs/"):
			hasKafkaJS = true
		case pkg == "bullmq" || strings.HasPrefix(pkg, "bullmq/"):
			hasBullMQ = true
		case pkg == "amqplib" || strings.HasPrefix(pkg, "amqplib/"):
			hasAMQP = true
		case pkg == "nats" || strings.HasPrefix(pkg, "nats/"):
			hasNATS = true
		case pkg == "@aws-sdk/client-sqs":
			hasSQS = true
		}
	}
	if !hasKafkaJS && !hasBullMQ && !hasAMQP && !hasNATS && !hasSQS {
		return
	}

	bindings := map[string]queueBinding{}
	for _, m := range reJSQueueDecl.FindAllStringSubmatch(masked, -1) {
		name := m[1]
		rhs := strings.TrimSpace(m[2])
		b := parseJSQueueExpr(rhs, bindings)
		if prev, exists := bindings[name]; exists && prev != b {
			bindings[name] = queueBinding{dynamic: true}
		} else {
			bindings[name] = b
		}
	}

	emit := func(broker, kind, role string, b queueBinding, line int) {
		if name, env, tier, ok := resolveQueueBinding(broker, b, svcEnvs); ok {
			idx.add(queueEvent{
				service:  svcName,
				broker:   broker,
				kind:     kind,
				role:     role,
				name:     name,
				envVar:   env,
				tier:     tier,
				location: fmt.Sprintf("%s:%d", relPath, line),
			})
		}
	}

	boundAMQPQueues := map[string]bool{}
	type pendingConsume struct {
		q    queueBinding
		line int
	}
	var amqpConsumes []pendingConsume

	for _, loc := range reJSCall.FindAllStringSubmatchIndex(masked, -1) {
		ctor := ""
		if loc[2] >= 0 {
			ctor = masked[loc[2]:loc[3]]
		}
		method := ""
		if loc[4] >= 0 {
			method = masked[loc[4]:loc[5]]
		}
		openParen := loc[1] - 1
		argStr, _ := extractBalancedParens(masked, openParen)
		if argStr == "" {
			continue
		}
		line := lineOfOffset(masked, loc[0])
		args := splitTopLevelArgs(argStr)

		switch {
		case hasBullMQ && ctor == "Queue" && len(args) >= 1:
			emit("bullmq", "queue", "producer", parseJSQueueExpr(args[0], bindings), line)
		case hasBullMQ && ctor == "Worker" && len(args) >= 1:
			emit("bullmq", "queue", "consumer", parseJSQueueExpr(args[0], bindings), line)
		case hasSQS && (ctor == "SendMessageCommand" || ctor == "SendMessageBatchCommand"):
			for _, v := range extractJSObjectFieldValues(argStr, "QueueUrl") {
				emit("sqs", "queue", "producer", parseJSQueueExpr(v, bindings), line)
			}
		case hasSQS && ctor == "ReceiveMessageCommand":
			for _, v := range extractJSObjectFieldValues(argStr, "QueueUrl") {
				emit("sqs", "queue", "consumer", parseJSQueueExpr(v, bindings), line)
			}
		case hasKafkaJS && (method == "send" || method == "sendBatch"):
			for _, v := range extractJSObjectFieldValues(argStr, "topic") {
				emit("kafka", "topic", "producer", parseJSQueueExpr(v, bindings), line)
			}
		case hasKafkaJS && method == "subscribe":
			for _, v := range extractJSObjectFieldValues(argStr, "topic") {
				emit("kafka", "topic", "consumer", parseJSQueueExpr(v, bindings), line)
			}
			for _, v := range extractJSObjectFieldValues(argStr, "topics") {
				for _, item := range unwrapListExpr(v) {
					emit("kafka", "topic", "consumer", parseJSQueueExpr(item, bindings), line)
				}
			}
		case hasAMQP && method == "publish" && len(args) >= 2:
			exB := parseJSQueueExpr(args[0], bindings)
			keyB := parseJSQueueExpr(args[1], bindings)
			if kind, name, env, tier, ok := rabbitCanonical(exB, keyB, svcEnvs); ok {
				idx.add(queueEvent{
					service:  svcName,
					broker:   "rabbitmq",
					kind:     kind,
					role:     "producer",
					name:     name,
					envVar:   env,
					tier:     tier,
					location: fmt.Sprintf("%s:%d", relPath, line),
				})
			}
		case hasAMQP && method == "sendToQueue" && len(args) >= 1:
			emit("rabbitmq", "queue", "producer", parseJSQueueExpr(args[0], bindings), line)
		case hasAMQP && method == "bindQueue" && len(args) >= 3:
			qB := parseJSQueueExpr(args[0], bindings)
			if qB.literal != "" {
				boundAMQPQueues[qB.literal] = true
			}
			exB := parseJSQueueExpr(args[1], bindings)
			keyB := parseJSQueueExpr(args[2], bindings)
			if kind, name, env, tier, ok := rabbitCanonical(exB, keyB, svcEnvs); ok {
				idx.add(queueEvent{
					service:  svcName,
					broker:   "rabbitmq",
					kind:     kind,
					role:     "consumer",
					name:     name,
					envVar:   env,
					tier:     tier,
					location: fmt.Sprintf("%s:%d", relPath, line),
				})
			}
		case hasAMQP && method == "consume" && len(args) >= 1:
			amqpConsumes = append(amqpConsumes, pendingConsume{
				q:    parseJSQueueExpr(args[0], bindings),
				line: line,
			})
		case hasNATS && (method == "publish" || method == "request") && len(args) >= 1:
			emit("nats", "topic", "producer", parseJSQueueExpr(args[0], bindings), line)
		case hasNATS && method == "subscribe" && len(args) >= 1:
			emit("nats", "topic", "consumer", parseJSQueueExpr(args[0], bindings), line)
		}
	}

	for _, c := range amqpConsumes {
		if c.q.literal != "" && boundAMQPQueues[c.q.literal] {
			continue
		}
		emit("rabbitmq", "queue", "consumer", c.q, c.line)
	}
}

func parseJSQueueExpr(expr string, bindings map[string]queueBinding) queueBinding {
	s := strings.TrimSpace(expr)
	if s == "" {
		return queueBinding{dynamic: true}
	}
	if lit, ok := parsePlainStringLit(s); ok {
		return queueBinding{literal: lit}
	}
	if m := reJSEnvFallback.FindStringSubmatch(s); m != nil {
		k := m[1]
		if k == "" {
			k = m[2]
		}
		return queueBinding{literal: m[3], envVar: k}
	}
	if m := reJSEnvOnly.FindStringSubmatch(s); m != nil {
		k := m[1]
		if k == "" {
			k = m[2]
		}
		return queueBinding{envVar: k}
	}
	if b, ok := resolveIdentOrMember(s, bindings); ok {
		return b
	}
	return queueBinding{dynamic: true}
}

func extractJSObjectFieldValues(objStr, field string) []string {
	var out []string
	for _, loc := range reJSObjField.FindAllStringSubmatchIndex(objStr, -1) {
		if objStr[loc[2]:loc[3]] != field {
			continue
		}
		rest := objStr[loc[1]:]
		val := readTopLevelValue(rest)
		if val != "" {
			out = append(out, val)
		}
	}
	if len(out) == 0 {
		for _, m := range reJSObjShorthand.FindAllStringSubmatch(objStr, -1) {
			if m[1] == field {
				out = append(out, field)
			}
		}
	}
	return out
}

func readTopLevelValue(s string) string {
	s = strings.TrimSpace(s)
	depth := 0
	for i := 0; i < len(s); i++ {
		c := s[i]
		if c == '"' || c == '\'' || c == '`' {
			quote := c
			i++
			for i < len(s) {
				if s[i] == '\\' && quote != '`' {
					i += 2
					continue
				}
				if s[i] == quote {
					break
				}
				i++
			}
			continue
		}
		switch c {
		case '(', '[', '{':
			depth++
		case ')', ']', '}':
			if depth == 0 {
				return strings.TrimSpace(s[:i])
			}
			depth--
		case ',', ';':
			if depth == 0 {
				return strings.TrimSpace(s[:i])
			}
		}
	}
	return strings.TrimSpace(s)
}

// ---------------------------------------------------------------------------
// Java / Kotlin Queue/Topic Extraction
// ---------------------------------------------------------------------------

var (
	reJVMImport         = regexp.MustCompile(`(?m)^\s*import\s+([A-Za-z0-9_.*]+)`)
	reJavaStringDecl    = regexp.MustCompile(`(?m)\bString\s+([A-Za-z_][A-Za-z0-9_]*)\s*=\s*([^;\n]+);`)
	reKotlinValDecl     = regexp.MustCompile(`(?m)\b(?:const\s+)?(?:val|var)\s+([A-Za-z_][A-Za-z0-9_]*)\s*(?::\s*String\??)?\s*=\s*([^\n]+)`)
	reJVMValueAnnot     = regexp.MustCompile(`@Value\(\s*"\\?\$\{([A-Z][A-Z0-9_]+)(?::([^}]*))?\}"\s*\)\s*(?:(?:private|protected|public|final|val|var)\s+)*(?:String\s+)?([A-Za-z_][A-Za-z0-9_]*)`)
	reJVMEnvElvis       = regexp.MustCompile(`^System\.getenv\(\s*"([A-Z][A-Z0-9_]+)"\s*\)\s*\?:\s*"([^"]+)"$`)
	reJVMEnvOptOrElse   = regexp.MustCompile(`^Optional\.ofNullable\(\s*System\.getenv\(\s*"([A-Z][A-Z0-9_]+)"\s*\)\s*\)\.orElse\(\s*"([^"]+)"\s*\)$`)
	reJVMEnvOnly        = regexp.MustCompile(`^System\.getenv\(\s*"([A-Z][A-Z0-9_]+)"\s*\)$`)
	reJVMSpringPlace    = regexp.MustCompile(`^\\?\$\{([A-Z][A-Z0-9_]+)(?::([^}]*))?\}$`)
	reKafkaListener     = regexp.MustCompile(`@KafkaListener\s*\(`)
	reKafkaTemplateVar  = regexp.MustCompile(`\bKafkaTemplate\s*(?:<[^>]+>)?\s+([A-Za-z_][A-Za-z0-9_]*)|\b([A-Za-z_][A-Za-z0-9_]*)\s*:\s*KafkaTemplate\b`)
	reJVMQueueCall      = regexp.MustCompile(`(?:\bnew\s+ProducerRecord(?:\s*<[^>]*>)?|\bProducerRecord(?:\s*<[^>]*>)?|\b([A-Za-z_][A-Za-z0-9_]*)\.(send|subscribe))\s*\(`)
	reJVMListWrapper    = regexp.MustCompile(`^(?:Arrays\.asList|Collections\.singletonList|List\.of|listOf|mutableListOf|setOf)\s*\((.*)\)$`)
)

func (idx *queueContractIndex) observeJVM(svcName, relPath, content string, isKotlin bool, svcEnvs map[string]string) {
	masked := maskCStyleComments(content)
	hasKafka := false
	for _, m := range reJVMImport.FindAllStringSubmatch(masked, -1) {
		imp := m[1]
		if strings.HasPrefix(imp, "org.springframework.kafka.") || strings.HasPrefix(imp, "org.apache.kafka.") {
			hasKafka = true
			break
		}
	}
	if !hasKafka {
		return
	}

	bindings := map[string]queueBinding{}
	bind := func(name string, b queueBinding) {
		if name == "" {
			return
		}
		if prev, exists := bindings[name]; exists && prev != b {
			bindings[name] = queueBinding{dynamic: true}
		} else {
			bindings[name] = b
		}
	}
	for _, m := range reJVMValueAnnot.FindAllStringSubmatch(masked, -1) {
		bind(m[3], queueBinding{literal: m[2], envVar: m[1]})
	}
	if isKotlin {
		for _, m := range reKotlinValDecl.FindAllStringSubmatch(masked, -1) {
			bind(m[1], parseJVMQueueExpr(m[2], bindings))
		}
	} else {
		for _, m := range reJavaStringDecl.FindAllStringSubmatch(masked, -1) {
			bind(m[1], parseJVMQueueExpr(m[2], bindings))
		}
	}

	kafkaTemplates := map[string]bool{}
	for _, m := range reKafkaTemplateVar.FindAllStringSubmatch(masked, -1) {
		if m[1] != "" {
			kafkaTemplates[m[1]] = true
		}
		if m[2] != "" {
			kafkaTemplates[m[2]] = true
		}
	}

	emit := func(role string, b queueBinding, line int) {
		if name, env, tier, ok := resolveQueueBinding("kafka", b, svcEnvs); ok {
			idx.add(queueEvent{
				service:  svcName,
				broker:   "kafka",
				kind:     "topic",
				role:     role,
				name:     name,
				envVar:   env,
				tier:     tier,
				location: fmt.Sprintf("%s:%d", relPath, line),
			})
		}
	}

	// 1. @KafkaListener(topics = ...)
	for _, loc := range reKafkaListener.FindAllStringIndex(masked, -1) {
		openParen := loc[1] - 1
		argStr, _ := extractBalancedParens(masked, openParen)
		if argStr == "" {
			continue
		}
		line := lineOfOffset(masked, loc[0])
		for _, arg := range splitTopLevelArgs(argStr) {
			k, v, ok := splitKwArg(arg)
			if !ok {
				continue
			}
			if k == "topics" {
				for _, item := range unwrapListExpr(v) {
					emit("consumer", parseJVMQueueExpr(item, bindings), line)
				}
			}
		}
	}

	// 2. KafkaTemplate.send, ProducerRecord, KafkaConsumer.subscribe
	for _, loc := range reJVMQueueCall.FindAllStringSubmatchIndex(masked, -1) {
		full := masked[loc[0]:loc[1]]
		openParen := loc[1] - 1
		argStr, _ := extractBalancedParens(masked, openParen)
		if argStr == "" {
			continue
		}
		line := lineOfOffset(masked, loc[0])
		args := splitTopLevelArgs(argStr)
		if len(args) == 0 {
			continue
		}

		if strings.Contains(full, "ProducerRecord") {
			emit("producer", parseJVMQueueExpr(args[0], bindings), line)
			continue
		}
		recv := ""
		if loc[2] >= 0 {
			recv = masked[loc[2]:loc[3]]
		}
		method := ""
		if loc[4] >= 0 {
			method = masked[loc[4]:loc[5]]
		}
		switch method {
		case "send":
			if kafkaTemplates[recv] || strings.Contains(strings.ToLower(recv), "kafka") || strings.Contains(strings.ToLower(recv), "template") {
				emit("producer", parseJVMQueueExpr(args[0], bindings), line)
			}
		case "subscribe":
			rawArg := strings.TrimSpace(args[0])
			if wm := reJVMListWrapper.FindStringSubmatch(rawArg); wm != nil {
				for _, item := range splitTopLevelArgs(wm[1]) {
					emit("consumer", parseJVMQueueExpr(item, bindings), line)
				}
			} else {
				for _, item := range unwrapListExpr(rawArg) {
					emit("consumer", parseJVMQueueExpr(item, bindings), line)
				}
			}
		}
	}
}

func parseJVMQueueExpr(expr string, bindings map[string]queueBinding) queueBinding {
	s := strings.TrimSpace(expr)
	if s == "" {
		return queueBinding{dynamic: true}
	}
	if lit, ok := parsePlainStringLit(s); ok {
		if pm := reJVMSpringPlace.FindStringSubmatch(lit); pm != nil {
			return queueBinding{literal: pm[2], envVar: pm[1]}
		}
		return queueBinding{literal: lit}
	}
	if m := reJVMEnvElvis.FindStringSubmatch(s); m != nil {
		return queueBinding{literal: m[2], envVar: m[1]}
	}
	if m := reJVMEnvOptOrElse.FindStringSubmatch(s); m != nil {
		return queueBinding{literal: m[2], envVar: m[1]}
	}
	if m := reJVMEnvOnly.FindStringSubmatch(s); m != nil {
		return queueBinding{envVar: m[1]}
	}
	if b, ok := resolveIdentOrMember(s, bindings); ok {
		return b
	}
	return queueBinding{dynamic: true}
}

// ---------------------------------------------------------------------------
// C# Queue/Topic Extraction (Confluent.Kafka)
// ---------------------------------------------------------------------------

var (
	reCSharpUsingKafka = regexp.MustCompile(`(?m)^\s*using\s+Confluent\.Kafka\b`)
	reCSharpStringDecl = regexp.MustCompile(`(?m)\b(?:const\s+string|readonly\s+string|string|var)\s+([A-Za-z_][A-Za-z0-9_]*)\s*=\s*([^;\n]+);`)
	reCSharpEnvNullish = regexp.MustCompile(`^(?:System\.)?Environment\.GetEnvironmentVariable\(\s*"([A-Z][A-Z0-9_]+)"\s*\)\s*\?\?\s*"([^"]+)"$`)
	reCSharpEnvOnly    = regexp.MustCompile(`^(?:System\.)?Environment\.GetEnvironmentVariable\(\s*"([A-Z][A-Z0-9_]+)"\s*\)$`)
	reCSharpKafkaCall  = regexp.MustCompile(`\.(Subscribe|ProduceAsync|Produce)\s*\(`)
	reCSharpNewArray   = regexp.MustCompile(`^new(?:\s+string)?\s*\[\s*\]\s*\{(.*)\}$|^new\s+List<\s*string\s*>\s*\{(.*)\}$`)
)

func (idx *queueContractIndex) observeCSharp(svcName, relPath, content string, svcEnvs map[string]string) {
	masked := maskCStyleComments(content)
	if !reCSharpUsingKafka.MatchString(masked) {
		return
	}

	bindings := map[string]queueBinding{}
	for _, m := range reCSharpStringDecl.FindAllStringSubmatch(masked, -1) {
		name := m[1]
		rhs := strings.TrimSpace(m[2])
		b := parseCSharpQueueExpr(rhs, bindings)
		if prev, exists := bindings[name]; exists && prev != b {
			bindings[name] = queueBinding{dynamic: true}
		} else {
			bindings[name] = b
		}
	}

	emit := func(role string, b queueBinding, line int) {
		if name, env, tier, ok := resolveQueueBinding("kafka", b, svcEnvs); ok {
			idx.add(queueEvent{
				service:  svcName,
				broker:   "kafka",
				kind:     "topic",
				role:     role,
				name:     name,
				envVar:   env,
				tier:     tier,
				location: fmt.Sprintf("%s:%d", relPath, line),
			})
		}
	}

	for _, loc := range reCSharpKafkaCall.FindAllStringSubmatchIndex(masked, -1) {
		method := masked[loc[2]:loc[3]]
		openParen := loc[1] - 1
		argStr, _ := extractBalancedParens(masked, openParen)
		if argStr == "" {
			continue
		}
		line := lineOfOffset(masked, loc[0])
		args := splitTopLevelArgs(argStr)
		if len(args) == 0 {
			continue
		}
		switch method {
		case "Subscribe":
			rawArg := strings.TrimSpace(args[0])
			if am := reCSharpNewArray.FindStringSubmatch(rawArg); am != nil {
				inner := am[1]
				if inner == "" {
					inner = am[2]
				}
				for _, item := range splitTopLevelArgs(inner) {
					emit("consumer", parseCSharpQueueExpr(item, bindings), line)
				}
			} else {
				for _, item := range unwrapListExpr(rawArg) {
					emit("consumer", parseCSharpQueueExpr(item, bindings), line)
				}
			}
		case "ProduceAsync", "Produce":
			emit("producer", parseCSharpQueueExpr(args[0], bindings), line)
		}
	}
}

func parseCSharpQueueExpr(expr string, bindings map[string]queueBinding) queueBinding {
	s := strings.TrimSpace(expr)
	if s == "" {
		return queueBinding{dynamic: true}
	}
	if lit, ok := parsePlainStringLit(s); ok {
		return queueBinding{literal: lit}
	}
	if m := reCSharpEnvNullish.FindStringSubmatch(s); m != nil {
		return queueBinding{literal: m[2], envVar: m[1]}
	}
	if m := reCSharpEnvOnly.FindStringSubmatch(s); m != nil {
		return queueBinding{envVar: m[1]}
	}
	if b, ok := resolveIdentOrMember(s, bindings); ok {
		return b
	}
	return queueBinding{dynamic: true}
}
