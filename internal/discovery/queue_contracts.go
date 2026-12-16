package discovery

import (
	"cmp"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"net/url"
	"path"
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

type goQueueDirKey struct {
	service string
	dir     string
	name    string
}

type goQueuePkgKey struct {
	service string
	pkg     string
	name    string
}

type pendingGoQueueFile struct {
	service string
	relPath string
	content string
	svcEnvs map[string]string
}

type queueContractIndex struct {
	events        []queueEvent
	serviceEnvs   map[string]map[string]string // service -> UPPER_ENV -> literal value from compose/k8s
	goDirBindings map[goQueueDirKey]queueBinding
	goPkgBindings map[goQueuePkgKey]queueBinding
	goDirFuncs    map[goQueueDirKey]queueBinding
	goPkgFuncs    map[goQueuePkgKey]queueBinding
	pendingGo     []pendingGoQueueFile
}

func newQueueContractIndex(svcs map[string]*serviceRecord) *queueContractIndex {
	idx := &queueContractIndex{
		serviceEnvs:   map[string]map[string]string{},
		goDirBindings: map[goQueueDirKey]queueBinding{},
		goPkgBindings: map[goQueuePkgKey]queueBinding{},
		goDirFuncs:    map[goQueueDirKey]queueBinding{},
		goPkgFuncs:    map[goQueuePkgKey]queueBinding{},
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

func parseManifestQueueBinding(raw string) (broker, name string, ok bool) {
	s := strings.TrimSpace(raw)
	if s == "" || strings.HasPrefix(s, "$") {
		return "", "", false
	}
	broker = "declared"
	name = s
	if pfx, rest, hasColon := strings.Cut(s, ":"); hasColon {
		switch strings.ToLower(strings.TrimSpace(pfx)) {
		case "kafka", "rabbitmq", "nats", "sqs", "bullmq":
			broker = strings.ToLower(strings.TrimSpace(pfx))
			name = strings.TrimSpace(rest)
		}
	}
	if name == "" || strings.HasPrefix(name, "$") || !validQueueName(name) {
		return "", "", false
	}
	return broker, name, true
}

func (idx *queueContractIndex) addManifestBindings(manifests []ManifestWithPath) {
	for _, mw := range manifests {
		svc := strings.TrimSpace(mw.Manifest.Service)
		if svc == "" || mw.RelPath == "" {
			continue
		}
		loc := mw.RelPath + ":1"
		addList := func(items []string, kind, role string) {
			for _, raw := range items {
				broker, name, ok := parseManifestQueueBinding(raw)
				if !ok {
					continue
				}
				idx.add(queueEvent{
					service:  svc,
					broker:   broker,
					kind:     kind,
					role:     role,
					name:     name,
					tier:     1,
					location: loc,
				})
			}
		}
		addList(mw.Manifest.ProducesTopics, "topic", "producer")
		addList(mw.Manifest.ConsumesTopics, "topic", "consumer")
		addList(mw.Manifest.ProducesQueues, "queue", "producer")
		addList(mw.Manifest.ConsumesQueues, "queue", "consumer")
	}
}

func (idx *queueContractIndex) resolve(signalsBySvc map[string]*codeSignals, res *AutoDetectResult, addDep func(domain.InferredDepInfo)) {
	idx.flushPendingGo()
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
	type nameKey struct{ kind, name string }
	type envKey struct{ kind, broker, env string }
	producersByHost := map[hostKey][]queueEvent{}
	producersByName := map[nameKey][]queueEvent{}
	declaredProducersByName := map[nameKey][]queueEvent{}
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
		lowerName := strings.ToLower(ev.name)
		hk := hostKey{ev.kind, ev.broker, lowerName}
		producersByHost[hk] = append(producersByHost[hk], ev)
		nk := nameKey{ev.kind, lowerName}
		producersByName[nk] = append(producersByName[nk], ev)
		if ev.broker == "declared" {
			declaredProducersByName[nk] = append(declaredProducersByName[nk], ev)
		}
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

		lowerName := strings.ToLower(ev.name)
		hk := hostKey{ev.kind, ev.broker, lowerName}
		nk := nameKey{ev.kind, lowerName}
		var candidates []queueEvent
		if ev.broker == "declared" {
			candidates = producersByName[nk]
		} else {
			candidates = append(candidates, producersByHost[hk]...)
			candidates = append(candidates, declaredProducersByName[nk]...)
		}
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
	// Collect same-service package-level var/const topic bindings and zero-arg
	// env-default helper functions across sibling files/packages (e.g. `package kafka; var Topic = "orders"`).
	hasQueueSDKHint := strings.Contains(content, "sarama") ||
		strings.Contains(content, "franz-go") ||
		strings.Contains(content, "kafka-go") ||
		strings.Contains(content, "confluent-kafka-go") ||
		strings.Contains(content, "amqp") ||
		strings.Contains(content, "nats.go") ||
		strings.Contains(content, "service/sqs")

	if hasQueueSDKHint || ((strings.Contains(content, `"`) || strings.Contains(content, "`")) &&
		(strings.Contains(content, "var ") || strings.Contains(content, "var\t") || strings.Contains(content, "var(") ||
			strings.Contains(content, "const ") || strings.Contains(content, "const\t") || strings.Contains(content, "const(") ||
			strings.Contains(content, "os.Getenv") || strings.Contains(content, "os.LookupEnv"))) {
		fset := token.NewFileSet()
		if file, err := parser.ParseFile(fset, relPath, content, parser.SkipObjectResolution); err == nil {
			idx.recordGoQueueDecls(svcName, relPath, file)
		}
	}

	if !hasQueueSDKHint {
		return
	}
	idx.pendingGo = append(idx.pendingGo, pendingGoQueueFile{
		service: svcName,
		relPath: relPath,
		content: content,
		svcEnvs: svcEnvs,
	})
}

func mergeQueueBinding(dst map[goQueueDirKey]queueBinding, k goQueueDirKey, b queueBinding) {
	if b.dynamic || (b.literal == "" && b.envVar == "") {
		return
	}
	if prev, exists := dst[k]; exists && prev != b {
		dst[k] = queueBinding{dynamic: true}
		return
	}
	dst[k] = b
}

func mergePkgQueueBinding(dst map[goQueuePkgKey]queueBinding, k goQueuePkgKey, b queueBinding) {
	if b.dynamic || (b.literal == "" && b.envVar == "") {
		return
	}
	if prev, exists := dst[k]; exists && prev != b {
		dst[k] = queueBinding{dynamic: true}
		return
	}
	dst[k] = b
}

func (idx *queueContractIndex) recordGoQueueDecls(svcName, relPath string, file *ast.File) {
	dir := normalizeRelPath(filepath.Dir(relPath))
	pkgName := ""
	if file.Name != nil {
		pkgName = file.Name.Name
	}

	// 1. Collect top-level var/const bindings first (pass 1).
	pkgDecls := map[string]queueBinding{}
	collectTopLevel := func(helpers map[string]queueBinding) {
		for _, decl := range file.Decls {
			gen, ok := decl.(*ast.GenDecl)
			if !ok || (gen.Tok != token.CONST && gen.Tok != token.VAR) {
				continue
			}
			for _, spec := range gen.Specs {
				vs, ok := spec.(*ast.ValueSpec)
				if !ok {
					continue
				}
				for i, ident := range vs.Names {
					if i >= len(vs.Values) || ident.Name == "_" {
						continue
					}
					b := resolveGoQueueExprWithHelpers(vs.Values[i], pkgDecls, helpers)
					if !b.dynamic && (b.literal != "" || b.envVar != "") {
						pkgDecls[ident.Name] = b
					}
				}
			}
		}
	}
	collectTopLevel(nil)

	// 2. Collect simple zero-arg string-returning helper functions (e.g. getTopic() string).
	helpers := collectGoZeroArgStringHelpers(file, pkgDecls)
	if len(helpers) > 0 {
		// Pass 2: resolve package-level `var Topic = getTopic()` using discovered helpers.
		collectTopLevel(helpers)
		for fnName, b := range helpers {
			mergeQueueBinding(idx.goDirFuncs, goQueueDirKey{service: svcName, dir: dir, name: fnName}, b)
			if pkgName != "" && ast.IsExported(fnName) {
				mergePkgQueueBinding(idx.goPkgFuncs, goQueuePkgKey{service: svcName, pkg: pkgName, name: fnName}, b)
			}
		}
	}

	for name, b := range pkgDecls {
		mergeQueueBinding(idx.goDirBindings, goQueueDirKey{service: svcName, dir: dir, name: name}, b)
		if pkgName != "" && ast.IsExported(name) {
			mergePkgQueueBinding(idx.goPkgBindings, goQueuePkgKey{service: svcName, pkg: pkgName, name: name}, b)
		}
	}
}

func (idx *queueContractIndex) flushPendingGo() {
	for _, pf := range idx.pendingGo {
		idx.analyzeGoQueueFile(pf.service, pf.relPath, pf.content, pf.svcEnvs)
	}
}

func (idx *queueContractIndex) analyzeGoQueueFile(svcName, relPath, content string, svcEnvs map[string]string) {
	fset := token.NewFileSet()
	file, err := parser.ParseFile(fset, relPath, content, 0)
	if err != nil {
		return
	}

	var hasSarama, hasKgo, hasKafkaGo, hasConfluent, hasAMQP, hasNATS, hasSQS bool
	importAliasToPkg := map[string]string{}
	for _, imp := range file.Imports {
		p := strings.Trim(imp.Path.Value, `"`)
		base := path.Base(p)
		alias := base
		if imp.Name != nil && imp.Name.Name != "" && imp.Name.Name != "." && imp.Name.Name != "_" {
			alias = imp.Name.Name
		}
		if alias != "" {
			importAliasToPkg[alias] = base
		}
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

	dir := normalizeRelPath(filepath.Dir(relPath))
	// Seed local helpers and sibling-dir helpers + bindings.
	localHelpers := collectGoZeroArgStringHelpers(file, nil)
	for k, b := range idx.goDirFuncs {
		if k.service == svcName && k.dir == dir && !b.dynamic {
			if _, exists := localHelpers[k.name]; !exists {
				localHelpers[k.name] = b
			}
		}
	}
	seedBindings := map[string]queueBinding{}
	for k, b := range idx.goDirBindings {
		if k.service == svcName && k.dir == dir && !b.dynamic {
			seedBindings[k.name] = b
		}
	}
	// Resolve cross-package refs like `kafka.Topic` or `kafka.GetTopic()` in assignments too.
	resolveCrossPkg := func(e ast.Expr) (queueBinding, bool) {
		e = ast.Unparen(e)
		switch x := e.(type) {
		case *ast.SelectorExpr:
			if pkgIdent, ok := x.X.(*ast.Ident); ok {
				pkgName := importAliasToPkg[pkgIdent.Name]
				if pkgName == "" {
					pkgName = pkgIdent.Name
				}
				if b, ok := idx.goPkgBindings[goQueuePkgKey{service: svcName, pkg: pkgName, name: x.Sel.Name}]; ok && !b.dynamic {
					return b, true
				}
			}
		case *ast.CallExpr:
			if len(x.Args) == 0 {
				if sel, ok := x.Fun.(*ast.SelectorExpr); ok {
					if pkgIdent, ok := sel.X.(*ast.Ident); ok {
						pkgName := importAliasToPkg[pkgIdent.Name]
						if pkgName == "" {
							pkgName = pkgIdent.Name
						}
						if b, ok := idx.goPkgFuncs[goQueuePkgKey{service: svcName, pkg: pkgName, name: sel.Sel.Name}]; ok && !b.dynamic {
							return b, true
						}
					}
				}
			}
		}
		return queueBinding{}, false
	}

	bindings := collectGoQueueBindingsWithContext(file, seedBindings, localHelpers, resolveCrossPkg)
	resolveExpr := func(e ast.Expr) queueBinding {
		if b, ok := resolveCrossPkg(e); ok {
			return b
		}
		return resolveGoQueueExprWithHelpers(e, bindings, localHelpers)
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
	return collectGoQueueBindingsWithContext(file, nil, nil, nil)
}

func collectGoQueueBindingsWithContext(
	file *ast.File,
	seed map[string]queueBinding,
	helpers map[string]queueBinding,
	resolveCrossPkg func(ast.Expr) (queueBinding, bool),
) map[string]queueBinding {
	bindings := map[string]queueBinding{}
	for k, v := range seed {
		bindings[k] = v
	}
	resolve := func(e ast.Expr) queueBinding {
		if resolveCrossPkg != nil {
			if b, ok := resolveCrossPkg(e); ok {
				return b
			}
		}
		return resolveGoQueueExprWithHelpers(e, bindings, helpers)
	}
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
					bind(ident.Name, resolve(node.Values[i]))
				}
			}
		case *ast.AssignStmt:
			if len(node.Lhs) == 1 && len(node.Rhs) == 1 {
				if ident, ok := node.Lhs[0].(*ast.Ident); ok {
					bind(ident.Name, resolve(node.Rhs[0]))
				}
			} else if len(node.Lhs) == 2 && len(node.Rhs) == 1 {
				// Handle `v, ok := os.LookupEnv("KEY")`
				if ident, ok := node.Lhs[0].(*ast.Ident); ok {
					if b := resolveGoLookupEnv(node.Rhs[0]); b.envVar != "" {
						bind(ident.Name, b)
					}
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

func resolveGoLookupEnv(e ast.Expr) queueBinding {
	call, ok := ast.Unparen(e).(*ast.CallExpr)
	if !ok || goCallName(call) != "LookupEnv" || len(call.Args) != 1 {
		return queueBinding{}
	}
	if k, ok := goStringLitOK(call.Args[0]); ok && k != "" {
		return queueBinding{envVar: k}
	}
	return queueBinding{}
}

// collectGoZeroArgStringHelpers finds simple zero-argument functions returning a single string,
// such as `func getTopic() string { if v := os.Getenv("KAFKA_TOPIC"); v != "" { return v }; return "orders" }`.
func collectGoZeroArgStringHelpers(file *ast.File, pkgDecls map[string]queueBinding) map[string]queueBinding {
	out := map[string]queueBinding{}
	for _, decl := range file.Decls {
		fn, ok := decl.(*ast.FuncDecl)
		if !ok || fn.Recv != nil || fn.Body == nil || fn.Type == nil {
			continue
		}
		if fn.Type.Params != nil && fn.Type.Params.NumFields() > 0 {
			continue
		}
		if fn.Type.Results == nil || len(fn.Type.Results.List) != 1 {
			continue
		}
		retIdent, ok := ast.Unparen(fn.Type.Results.List[0].Type).(*ast.Ident)
		if !ok || retIdent.Name != "string" {
			continue
		}
		if b, ok := extractGoZeroArgStringHelper(fn, pkgDecls); ok {
			out[fn.Name.Name] = b
		}
	}
	return out
}

func extractGoZeroArgStringHelper(fn *ast.FuncDecl, pkgDecls map[string]queueBinding) (queueBinding, bool) {
	local := map[string]queueBinding{}
	for k, v := range pkgDecls {
		local[k] = v
	}
	bind := func(name string, b queueBinding) {
		if name == "" || name == "_" {
			return
		}
		if prev, exists := local[name]; exists {
			if prev.envVar != "" && prev.literal == "" && !prev.dynamic && b.literal != "" && !b.dynamic {
				prev.literal = b.literal
				local[name] = prev
				return
			}
			if prev != b {
				local[name] = queueBinding{dynamic: true}
			}
			return
		}
		local[name] = b
	}

	var returns []ast.Expr
	ast.Inspect(fn.Body, func(n ast.Node) bool {
		switch node := n.(type) {
		case *ast.FuncLit:
			return false
		case *ast.ValueSpec:
			for i, ident := range node.Names {
				if i < len(node.Values) {
					bind(ident.Name, resolveGoQueueExpr(node.Values[i], local))
				}
			}
		case *ast.AssignStmt:
			if len(node.Lhs) == 1 && len(node.Rhs) == 1 {
				if ident, ok := node.Lhs[0].(*ast.Ident); ok {
					bind(ident.Name, resolveGoQueueExpr(node.Rhs[0], local))
				}
			} else if len(node.Lhs) == 2 && len(node.Rhs) == 1 {
				if ident, ok := node.Lhs[0].(*ast.Ident); ok {
					if b := resolveGoLookupEnv(node.Rhs[0]); b.envVar != "" {
						bind(ident.Name, b)
					}
				}
			}
		case *ast.IfStmt:
			if node.Init != nil {
				if assign, ok := node.Init.(*ast.AssignStmt); ok {
					if len(assign.Lhs) == 1 && len(assign.Rhs) == 1 {
						if ident, ok := assign.Lhs[0].(*ast.Ident); ok {
							bind(ident.Name, resolveGoQueueExpr(assign.Rhs[0], local))
						}
					} else if len(assign.Lhs) == 2 && len(assign.Rhs) == 1 {
						if ident, ok := assign.Lhs[0].(*ast.Ident); ok {
							if b := resolveGoLookupEnv(assign.Rhs[0]); b.envVar != "" {
								bind(ident.Name, b)
							}
						}
					}
				}
			}
			// Handle `if v == "" { v = "default" }`
			if bin, ok := node.Cond.(*ast.BinaryExpr); ok && bin.Op == token.EQL {
				if ident, ok := bin.X.(*ast.Ident); ok && goStringLit(bin.Y) == "" && isGoStringLit(bin.Y) {
					if node.Body != nil && len(node.Body.List) == 1 {
						if assign, ok := node.Body.List[0].(*ast.AssignStmt); ok && len(assign.Lhs) == 1 && len(assign.Rhs) == 1 {
							if lhs, ok := assign.Lhs[0].(*ast.Ident); ok && lhs.Name == ident.Name {
								if lit, ok := goStringLitOK(assign.Rhs[0]); ok && lit != "" {
									if prev, exists := local[ident.Name]; exists && prev.envVar != "" && prev.literal == "" {
										prev.literal = lit
										local[ident.Name] = prev
										return false
									}
								}
							}
						}
					}
				}
			}
		case *ast.ReturnStmt:
			if len(node.Results) == 1 {
				returns = append(returns, node.Results[0])
			} else {
				returns = append(returns, nil)
			}
		}
		return true
	})

	if len(returns) == 0 {
		return queueBinding{}, false
	}
	var combined queueBinding
	for _, expr := range returns {
		b := resolveGoQueueExpr(expr, local)
		if b.dynamic || (b.literal == "" && b.envVar == "") {
			return queueBinding{}, false
		}
		if b.literal != "" {
			if combined.literal != "" && combined.literal != b.literal {
				return queueBinding{}, false
			}
			combined.literal = b.literal
		}
		if b.envVar != "" {
			if combined.envVar != "" && combined.envVar != b.envVar {
				return queueBinding{}, false
			}
			combined.envVar = b.envVar
		}
	}
	if combined.literal == "" && combined.envVar == "" {
		return queueBinding{}, false
	}
	return combined, true
}

func resolveGoQueueExpr(e ast.Expr, bindings map[string]queueBinding) queueBinding {
	return resolveGoQueueExprWithHelpers(e, bindings, nil)
}

func resolveGoQueueExprWithHelpers(e ast.Expr, bindings map[string]queueBinding, helpers map[string]queueBinding) queueBinding {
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
			return resolveGoQueueExprWithHelpers(x.X, bindings, helpers)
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
		if len(x.Args) == 0 && len(helpers) > 0 {
			if id, ok := ast.Unparen(x.Fun).(*ast.Ident); ok {
				if b, exists := helpers[id.Name]; exists && !b.dynamic {
					return b
				}
			}
		}
		name := goCallName(x)
		// Unwrap pointer/string helpers like aws.String(x), ptr(x), string(x).
		if (name == "String" || name == "StringPtr" || name == "Ptr" || name == "ptr" || name == "string") && len(x.Args) == 1 {
			return resolveGoQueueExprWithHelpers(x.Args[0], bindings, helpers)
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
			if !defOK {
				if defB := resolveGoQueueExprWithHelpers(x.Args[1], bindings, helpers); defB.literal != "" && !defB.dynamic {
					def, defOK = defB.literal, true
				}
			}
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
	reJavaStringDecl    = regexp.MustCompile(`(?m)\bString\s+([A-Za-z_][A-Za-z0-9_]*)\s*=\s*([^;]{1,300});`)
	reKotlinValDecl     = regexp.MustCompile(`(?m)\b(?:const\s+)?(?:val|var)\s+([A-Za-z_][A-Za-z0-9_]*)\s*(?::\s*String\??)?\s*=\s*([^\n]+)`)
	reJVMValueAnnot     = regexp.MustCompile(`@Value\(\s*"\\?\$\{([A-Z][A-Z0-9_]+)(?::([^}]*))?\}"\s*\)\s*(?:(?:private|protected|public|final|val|var)\s+)*(?:String\s+)?([A-Za-z_][A-Za-z0-9_]*)`)
	reJVMEnvElvis       = regexp.MustCompile(`^System\.getenv\(\s*"([A-Z][A-Z0-9_]+)"\s*\)(?:\?\.(?:ifBlank|ifEmpty)\s*\{\s*([^}]+?)\s*\})?\s*\?:\s*(.+)$`)
	reJVMEnvIfEmpty     = regexp.MustCompile(`^System\.getenv\(\s*"([A-Z][A-Z0-9_]+)"\s*\)\s*\?\.\s*(?:ifBlank|ifEmpty)\s*\{\s*([^}]+?)\s*\}$`)
	reJVMEnvGetOrDef    = regexp.MustCompile(`^(?:System\.getenv\(\s*\)|[A-Za-z_][A-Za-z0-9_]*)\.getOrDefault\(\s*"([A-Z][A-Z0-9_]+)"\s*,\s*([^)]+)\s*\)$`)
	reJVMEnvOptOrElse   = regexp.MustCompile(`^Optional\.ofNullable\(\s*System\.getenv\(\s*"([A-Z][A-Z0-9_]+)"\s*\)\s*\)\.orElse\(\s*([^)]+)\s*\)$`)
	reJVMEnvOnly        = regexp.MustCompile(`^System\.getenv\(\s*"([A-Z][A-Z0-9_]+)"\s*\)$`)
	reJVMSpringPlace    = regexp.MustCompile(`^\\?\$\{([A-Z][A-Z0-9_]+)(?::([^}]*))?\}$`)
	reKafkaListener     = regexp.MustCompile(`@KafkaListener\s*\(`)
	reKafkaTemplateVar  = regexp.MustCompile(`\bKafkaTemplate\s*(?:<[^>]+>)?\s+([A-Za-z_][A-Za-z0-9_]*)|\b([A-Za-z_][A-Za-z0-9_]*)\s*:\s*KafkaTemplate\b`)
	reJVMQueueCall      = regexp.MustCompile(`(?:\bnew\s+ProducerRecord(?:\s*<[^>]*>)?|\bProducerRecord(?:\s*<[^>]*>)?|\b([A-Za-z_][A-Za-z0-9_]*)\.(send|subscribe)|(?:^|[\s{;])(subscribe))\s*\(`)
	reJVMListWrapper    = regexp.MustCompile(`^(?:(?:java\.util\.)?Arrays\.asList|(?:java\.util\.)?Collections\.singletonList|(?:java\.util\.)?Collections\.singleton|List\.of|listOf|mutableListOf|setOf)\s*\((.*)\)$`)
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
	bind := func(name string, b queueBinding, pass int) {
		if name == "" {
			return
		}
		if pass == 0 {
			if prev, exists := bindings[name]; exists && prev != b {
				bindings[name] = queueBinding{dynamic: true}
			} else {
				bindings[name] = b
			}
			return
		}
		if !b.dynamic && (bindings[name].dynamic || (bindings[name].literal == "" && bindings[name].envVar == "")) {
			bindings[name] = b
		}
	}
	for _, m := range reJVMValueAnnot.FindAllStringSubmatch(masked, -1) {
		bind(m[3], queueBinding{literal: m[2], envVar: m[1]}, 0)
	}
	for pass := range 2 {
		if isKotlin {
			for _, m := range reKotlinValDecl.FindAllStringSubmatch(masked, -1) {
				bind(m[1], parseJVMQueueExpr(m[2], bindings), pass)
			}
		} else {
			for _, m := range reJavaStringDecl.FindAllStringSubmatch(masked, -1) {
				bind(m[1], parseJVMQueueExpr(m[2], bindings), pass)
			}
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
		} else if len(loc) >= 8 && loc[6] >= 0 {
			method = masked[loc[6]:loc[7]]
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
	s := strings.TrimSpace(strings.TrimSuffix(strings.TrimSpace(expr), ";"))
	for len(s) >= 2 && s[0] == '(' && s[len(s)-1] == ')' {
		if inner, closeIdx := extractBalancedParens(s, 0); closeIdx == len(s)-1 {
			s = strings.TrimSpace(inner)
		} else {
			break
		}
	}
	if s == "" {
		return queueBinding{dynamic: true}
	}
	if lit, ok := parsePlainStringLit(s); ok {
		if pm := reJVMSpringPlace.FindStringSubmatch(lit); pm != nil {
			return queueBinding{literal: pm[2], envVar: pm[1]}
		}
		return queueBinding{literal: lit}
	}
	resolveDefault := func(raw string) string {
		raw = strings.TrimSpace(raw)
		if lit, ok := parsePlainStringLit(raw); ok {
			return lit
		}
		if b, ok := resolveIdentOrMember(raw, bindings); ok && !b.dynamic && b.literal != "" {
			return b.literal
		}
		return ""
	}
	if m := reJVMEnvElvis.FindStringSubmatch(s); m != nil {
		def := resolveDefault(m[3])
		if def == "" && m[2] != "" {
			def = resolveDefault(m[2])
		}
		return queueBinding{literal: def, envVar: m[1]}
	}
	if m := reJVMEnvIfEmpty.FindStringSubmatch(s); m != nil {
		return queueBinding{literal: resolveDefault(m[2]), envVar: m[1]}
	}
	if m := reJVMEnvGetOrDef.FindStringSubmatch(s); m != nil {
		return queueBinding{literal: resolveDefault(m[2]), envVar: m[1]}
	}
	if m := reJVMEnvOptOrElse.FindStringSubmatch(s); m != nil {
		return queueBinding{literal: resolveDefault(m[2]), envVar: m[1]}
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
	reCSharpUsingKafka    = regexp.MustCompile(`(?m)^\s*using\s+Confluent\.Kafka\b`)
	reCSharpStringDecl    = regexp.MustCompile(`(?m)\b(?:const\s+string\??|readonly\s+string\??|string\??|var)\s+([A-Za-z_][A-Za-z0-9_]*)\s*(?:=|=>)\s*([^;]{1,300});`)
	reCSharpEnvNullish    = regexp.MustCompile(`^(?:(?:System\.)?Environment\.)?GetEnvironmentVariable\(\s*"([A-Z][A-Z0-9_]+)"\s*\)\s*\?\?\s*(.+)$`)
	reCSharpEnvOnly       = regexp.MustCompile(`^(?:(?:System\.)?Environment\.)?GetEnvironmentVariable\(\s*"([A-Z][A-Z0-9_]+)"\s*\)$`)
	reCSharpConfigNullish = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_.]*\[\s*"([A-Z][A-Z0-9_]+)"\s*\]\s*\?\?\s*(.+)$`)
	reCSharpGetValueDef   = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_.]*\.GetValue\s*<\s*string\s*>\s*\(\s*"([A-Z][A-Z0-9_]+)"\s*,\s*([^)]+)\s*\)$`)
	reCSharpEmptyFallback = regexp.MustCompile(`if\s*\(\s*string\.IsNullOr(?:Empty|WhiteSpace)\s*\(\s*([A-Za-z_][A-Za-z0-9_]*)\s*\)\s*\)\s*\{?\s*([A-Za-z_][A-Za-z0-9_]*)\s*=\s*"([^"]+)"\s*;`)
	reCSharpKafkaCall     = regexp.MustCompile(`\.(Subscribe|ProduceAsync|Produce)\s*\(`)
	reCSharpNewArray      = regexp.MustCompile(`^new(?:\s+string)?\s*\[\s*\]\s*\{(.*)\}$|^new\s+List<\s*string\s*>(?:\(\s*\))?\s*\{(.*)\}$`)
)

func (idx *queueContractIndex) observeCSharp(svcName, relPath, content string, svcEnvs map[string]string) {
	masked := maskCStyleComments(content)
	if !reCSharpUsingKafka.MatchString(masked) {
		return
	}

	bindings := map[string]queueBinding{}
	for pass := range 2 {
		for _, m := range reCSharpStringDecl.FindAllStringSubmatch(masked, -1) {
			name := m[1]
			rhs := strings.TrimSpace(m[2])
			b := parseCSharpQueueExpr(rhs, bindings)
			if pass == 0 {
				if prev, exists := bindings[name]; exists && prev != b {
					bindings[name] = queueBinding{dynamic: true}
				} else {
					bindings[name] = b
				}
			} else if !b.dynamic && (bindings[name].dynamic || (bindings[name].literal == "" && bindings[name].envVar == "")) {
				bindings[name] = b
			}
		}
	}
	for _, m := range reCSharpEmptyFallback.FindAllStringSubmatch(masked, -1) {
		if m[1] == m[2] {
			if prev, exists := bindings[m[1]]; exists && prev.envVar != "" && prev.literal == "" && !prev.dynamic {
				prev.literal = m[3]
				bindings[m[1]] = prev
			}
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
	// Normalize multi-line whitespace inside expression.
	s := strings.Join(strings.Fields(strings.TrimSpace(expr)), " ")
	for len(s) >= 2 && s[0] == '(' && s[len(s)-1] == ')' {
		if inner, closeIdx := extractBalancedParens(s, 0); closeIdx == len(s)-1 {
			s = strings.TrimSpace(inner)
		} else {
			break
		}
	}
	if s == "" {
		return queueBinding{dynamic: true}
	}
	if lit, ok := parsePlainStringLit(s); ok {
		return queueBinding{literal: lit}
	}
	resolveDefault := func(raw string) string {
		raw = strings.TrimSpace(raw)
		if lit, ok := parsePlainStringLit(raw); ok {
			return lit
		}
		if b, ok := resolveIdentOrMember(raw, bindings); ok && !b.dynamic && b.literal != "" {
			return b.literal
		}
		return ""
	}
	if m := reCSharpEnvNullish.FindStringSubmatch(s); m != nil {
		return queueBinding{literal: resolveDefault(m[2]), envVar: m[1]}
	}
	if m := reCSharpConfigNullish.FindStringSubmatch(s); m != nil {
		return queueBinding{literal: resolveDefault(m[2]), envVar: m[1]}
	}
	if m := reCSharpGetValueDef.FindStringSubmatch(s); m != nil {
		return queueBinding{literal: resolveDefault(m[2]), envVar: m[1]}
	}
	if m := reCSharpEnvOnly.FindStringSubmatch(s); m != nil {
		return queueBinding{envVar: m[1]}
	}
	if b, ok := resolveIdentOrMember(s, bindings); ok {
		return b
	}
	return queueBinding{dynamic: true}
}
