package topology

import (
	"context"
	"errors"
	"fmt"
	"math"
	"net/netip"
	"sort"
	"strings"
	"time"

	coltracepb "go.opentelemetry.io/proto/otlp/collector/trace/v1"
	commonpb "go.opentelemetry.io/proto/otlp/common/v1"
	tracepb "go.opentelemetry.io/proto/otlp/trace/v1"

	"github.com/ashita-ai/tessera/internal/domain"
	"github.com/ashita-ai/tessera/internal/store"
)

// OTLPReceiver implements OpenTelemetry TraceServiceServer and HTTP OTLP trace ingestion.
// It converts live distributed spans into real-time service->service->operation topology
// edges and per-operation traffic/latency/error observations.
type OTLPReceiver struct {
	coltracepb.UnimplementedTraceServiceServer
	store   store.Store
	pending callCache
}

// NewOTLPReceiver creates an OTLP trace receiver backed by Store.
func NewOTLPReceiver(st store.Store) *OTLPReceiver {
	return &OTLPReceiver{store: st}
}

// IngestSummary reports what was extracted from an OTLP trace batch.
type IngestSummary struct {
	SpansProcessed     int `json:"spans_processed"`
	ServicesDiscovered int `json:"services_discovered"`
	EdgesRecorded      int `json:"edges_recorded"`
	OperationsRecorded int `json:"operations_recorded"`
}

// Export implements the OTLP gRPC TraceService.Export RPC.
func (r *OTLPReceiver) Export(ctx context.Context, req *coltracepb.ExportTraceServiceRequest) (*coltracepb.ExportTraceServiceResponse, error) {
	if _, err := r.IngestRequest(ctx, req); err != nil {
		return nil, err
	}
	return &coltracepb.ExportTraceServiceResponse{}, nil
}

type spanKey struct {
	traceID string
	spanID  string
}

type spanInfo struct {
	key           spanKey
	parent        spanKey
	service       nodeRef
	kind          tracepb.Span_SpanKind
	protocol      domain.Protocol
	operationKey  string
	peerService   nodeRef
	peerKind      domain.NodeKind
	peerOperation string
	durationMs    float64
	isError       bool
	endTime       time.Time
	reportedEnd   bool
}

type metricBucket struct {
	calls      int64
	linked     int64
	lastLinked *time.Time
	errors     int64
	latencies  []float64
	firstSeen  time.Time
	lastSeen   time.Time
}

func (b *metricBucket) add(durMs float64, isErr bool, at time.Time) {
	b.calls++
	if isErr {
		b.errors++
	}
	if durMs >= 0 {
		b.latencies = append(b.latencies, durMs)
	}
	if b.firstSeen.IsZero() || at.Before(b.firstSeen) {
		b.firstSeen = at
	}
	if at.After(b.lastSeen) {
		b.lastSeen = at
	}
}

func (b *metricBucket) percentiles() (p50, p95, p99 float64) {
	if len(b.latencies) == 0 {
		return 0, 0, 0
	}
	sorted := make([]float64, len(b.latencies))
	copy(sorted, b.latencies)
	sort.Float64s(sorted)
	pct := func(q float64) float64 {
		idx := int(math.Ceil(q*float64(len(sorted)))) - 1
		if idx < 0 {
			idx = 0
		}
		if idx >= len(sorted) {
			idx = len(sorted) - 1
		}
		return math.Round(sorted[idx]*100) / 100
	}
	return pct(0.50), pct(0.95), pct(0.99)
}

// IngestRequest parses an OTLP ExportTraceServiceRequest and updates the service topology.
func (r *OTLPReceiver) IngestRequest(ctx context.Context, req *coltracepb.ExportTraceServiceRequest) (*IngestSummary, error) {
	if req == nil {
		return &IngestSummary{}, nil
	}

	var spans []spanInfo
	clients := map[spanKey]spanInfo{}

	kube := kubeLookup{st: r.store}
	for _, rs := range req.GetResourceSpans() {
		resource := rs.GetResource().GetAttributes()
		ns := attrString(resource, "k8s.namespace.name")
		svc, err := kube.workload(ctx, resource, ns)
		if err != nil {
			return nil, err
		}
		if svc.name == "" && svc.id == "" {
			continue
		}
		for _, ss := range rs.GetScopeSpans() {
			for _, sp := range ss.GetSpans() {
				attrs := sp.GetAttributes()
				proto, opKey := extractOperation(sp.GetName(), attrs)
				var peer nodeRef
				var peerKind domain.NodeKind
				var peerOp string
				if sp.GetKind() == tracepb.Span_SPAN_KIND_CLIENT || sp.GetKind() == tracepb.Span_SPAN_KIND_PRODUCER {
					var peerName string
					peerName, peerKind, peerOp = extractPeerTarget(sp.GetName(), attrs)
					peer, peerKind, err = kube.peer(ctx, attrs, ns, peerName, peerKind)
					if err != nil {
						return nil, err
					}
				}
				var durMs float64
				if start, end := sp.GetStartTimeUnixNano(), sp.GetEndTimeUnixNano(); start != 0 && end > start {
					durMs = float64(end-start) / 1e6
				}
				isErr := sp.GetStatus().GetCode() == tracepb.Status_STATUS_CODE_ERROR
				if !isErr {
					if code := attrInt(attrs, "http.response.status_code"); code >= 500 {
						isErr = true
					} else if code := attrInt(attrs, "http.status_code"); code >= 500 {
						isErr = true
					}
				}
				endTime := time.Unix(0, int64(sp.GetEndTimeUnixNano())).UTC()
				// Ingest time is a fallback for ordinary metrics only. A missing,
				// inverted or future end time cannot prove recent activity.
				reported := int64(sp.GetEndTimeUnixNano()) > 0 && sp.GetEndTimeUnixNano() >= sp.GetStartTimeUnixNano() && !endTime.After(time.Now())
				if sp.GetEndTimeUnixNano() == 0 {
					endTime = time.Now().UTC()
				}
				info := spanInfo{
					key:           spanKey{string(sp.GetTraceId()), string(sp.GetSpanId())},
					parent:        spanKey{string(sp.GetTraceId()), string(sp.GetParentSpanId())},
					service:       svc,
					kind:          sp.GetKind(),
					protocol:      proto,
					operationKey:  opKey,
					peerService:   peer,
					peerKind:      peerKind,
					peerOperation: peerOp,
					durationMs:    durMs,
					isError:       isErr,
					endTime:       endTime,
					reportedEnd:   reported,
				}
				spans = append(spans, info)
				if info.key.spanID != "" && info.kind == tracepb.Span_SPAN_KIND_CLIENT {
					// A duplicate parent ID in this batch cannot select a unique client.
					if _, duplicate := clients[info.key]; duplicate {
						clients[info.key] = spanInfo{}
					} else {
						clients[info.key] = info
					}
				}
			}
		}
	}

	return r.ingestSpans(ctx, spans, clients)
}

// FlushPeerHints commits method-only client spans with no server match.
// A server should call this periodically and once with all=true after drain.
func (r *OTLPReceiver) FlushPeerHints(ctx context.Context, all bool) error {
	spans := r.pending.takeHints(time.Now(), all)
	if len(spans) == 0 {
		return nil
	}
	_, err := r.ingestSpans(ctx, spans, nil)
	return err
}

func (r *OTLPReceiver) ingestSpans(ctx context.Context, spans []spanInfo, clients map[spanKey]spanInfo) (*IngestSummary, error) {
	summary := &IngestSummary{SpansProcessed: len(spans)}
	if len(spans) == 0 {
		return summary, nil
	}

	// Use imported identities directly. Auto-discover unresolved OTel names once per export.
	svcCache := map[nodeRef]string{}
	ensureNode := func(ref nodeRef, kind domain.NodeKind) (string, error) {
		if ref.id != "" {
			return ref.id, nil
		}
		if kind == "" {
			kind = domain.NodeService
		}
		if cached, ok := svcCache[ref]; ok {
			return cached, nil
		}
		name := ref.name
		svc, err := r.store.GetServiceByOTelName(ctx, name)
		if err == nil && ref.namespace != "" {
			// A missing short DNS name must not fall through to a workload
			// imported from a different namespace.
			resource, _ := svc.Metadata[domain.KubernetesResourceKey].(string)
			if resource != "" && !strings.HasPrefix(resource, ref.namespace+"/") {
				name += "." + ref.namespace
				svc, err = r.store.GetServiceByOTelName(ctx, name)
			}
		}
		if err == nil {
			svcCache[ref] = svc.ID
			return svc.ID, nil
		}
		if !errors.Is(err, domain.ErrNotFound) {
			return "", err
		}
		// Auto-discover node cleanly without forcing any fake team!
		tags := []string{"auto-discovered", "otlp"}
		if kind != domain.NodeService {
			tags = append(tags, string(kind))
		}
		svc = &domain.Service{
			Name:            name,
			DisplayName:     name,
			Environment:     "production",
			OwnerTeamID:     "",
			Kind:            kind,
			OTelServiceName: name,
			Tier:            domain.TierStandard,
			Tags:            tags,
		}
		if err := r.store.CreateService(ctx, svc); err != nil {
			if !errors.Is(err, domain.ErrConflict) {
				return "", err
			}
			// Handle concurrent creation race by re-fetching.
			svc, err = r.store.GetServiceByOTelName(ctx, name)
			if err != nil {
				return "", err
			}
		} else {
			summary.ServicesDiscovered++
		}
		svcCache[ref] = svc.ID
		return svc.ID, nil
	}

	type edgeKey struct {
		consumer     nodeRef
		producer     nodeRef
		producerKind domain.NodeKind
		op           string
	}
	type opKey struct {
		service nodeRef
		proto   domain.Protocol
		op      string
	}

	edges := map[edgeKey]*metricBucket{}
	ops := map[opKey]*metricBucket{}
	correlatedClientSpans := map[spanKey]bool{}

	// Resolve concrete HTTP paths once per producer per batch. Grouping by
	// contract before aggregation keeps per-request IDs out of topology keys.
	routes := map[nodeRef]map[string]domain.Operation{}
	resolveRoute := func(name nodeRef, key string) (string, error) {
		if !strings.Contains(key, " /") {
			return key, nil
		}
		ops, ok := routes[name]
		if !ok {
			svc, err := ensureNode(name, domain.NodeService)
			if err != nil {
				return "", err
			}
			ops, err = activeHTTPRoutes(ctx, r.store, svc)
			if err != nil {
				return "", err
			}
			routes[name] = ops
		}
		if matched := MatchContractOp(key, ops); matched != "" {
			return matched, nil
		}
		return key, nil
	}

	recordCall := func(caller nodeRef, fallback string, service nodeRef, operation string, durationMs float64, failed bool, at time.Time, linked, reported bool) {
		if caller == service {
			return
		}
		key := edgeKey{consumer: caller, producer: service, producerKind: domain.NodeService, op: firstNonEmpty(operation, fallback, "*")}
		b := bucketFor(edges, key)
		b.add(durationMs, failed, at)
		if linked {
			b.linked++
			if reported && (b.lastLinked == nil || at.After(*b.lastLinked)) {
				b.lastLinked = &at
			}
		}
	}

	// Record the server observations before exposing pending parents to
	// concurrent client batches. A failed write must never credit a link
	// against some other observation of the same operation.
	for i := range spans {
		sp := &spans[i]
		if sp.kind != tracepb.Span_SPAN_KIND_SERVER {
			continue
		}
		if sp.protocol == domain.ProtocolOpenAPI {
			op, err := resolveRoute(sp.service, sp.operationKey)
			if err != nil {
				return nil, err
			}
			sp.operationKey = op
		}
		if sp.operationKey != "" {
			k := opKey{service: sp.service, proto: sp.protocol, op: sp.operationKey}
			b := bucketFor(ops, k)
			b.add(sp.durationMs, sp.isError, sp.endTime)
		}
	}

	// Persist ObservedOperations
	for k, b := range ops {
		svc, err := ensureNode(k.service, domain.NodeService)
		if err != nil {
			return nil, err
		}
		p50, p95, p99 := b.percentiles()
		if err := r.store.RecordObservedOperation(ctx, &domain.ObservedOperation{
			ServiceID:    svc,
			Protocol:     k.proto,
			OperationKey: k.op,
			CallCount:    b.calls,
			ErrorCount:   b.errors,
			LatencyP50Ms: p50,
			LatencyP95Ms: p95,
			LatencyP99Ms: p99,
			FirstSeenAt:  b.firstSeen,
			LastSeenAt:   b.lastSeen,
		}); err != nil {
			return nil, err
		}
		summary.OperationsRecorded++
	}

	// Correlate incoming server spans with their parent clients.
	for _, sp := range spans {
		if sp.kind != tracepb.Span_SPAN_KIND_SERVER {
			continue
		}
		if sp.parent.spanID != "" {
			if parent, ok := clients[sp.parent]; ok {
				if parent.key != sp.parent {
					continue
				}
				correlatedClientSpans[parent.key] = true
				recordCall(parent.service, parent.operationKey, sp.service, sp.operationKey, sp.durationMs, sp.isError, sp.endTime, sp.linkableServer(), sp.reportedEnd)
			} else if parent, result := r.pending.match(sp, true, time.Now()); result == matched {
				recordCall(parent.service, parent.operation, sp.service, sp.operationKey, sp.durationMs, sp.isError, sp.endTime, sp.linkableServer(), sp.reportedEnd)
			}
		}
	}

	// Pass 2: Uncorrelated CLIENT & PRODUCER spans (services, databases, queues, external APIs)
	for _, sp := range spans {
		isClient := sp.kind == tracepb.Span_SPAN_KIND_CLIENT || sp.kind == tracepb.Span_SPAN_KIND_PRODUCER
		if !isClient || correlatedClientSpans[sp.key] {
			continue
		}
		parent, exists := clients[sp.key]
		if sp.kind == tracepb.Span_SPAN_KIND_CLIENT && (!exists || parent.key == sp.key) {
			server, result := r.pending.match(sp, false, time.Now())
			switch result {
			case deferredPeer:
				continue
			case matched:
				recordCall(sp.service, sp.operationKey, server.service, server.operation, server.durationMs, server.isError, server.endTime, server.linkable, server.reportedEnd)
				continue
			}
		}
		if sp.peerService == (nodeRef{}) || sp.peerService == sp.service {
			continue
		}
		op := firstNonEmpty(sp.peerOperation, sp.operationKey, "*")
		if incompleteHTTPPeer(sp) {
			op = "*"
		}
		pKind := sp.peerKind
		if pKind == "" {
			pKind = domain.NodeService
		}
		if pKind == domain.NodeService && sp.protocol == domain.ProtocolOpenAPI {
			resolved, err := resolveRoute(sp.peerService, op)
			if err != nil {
				return nil, err
			}
			op = resolved
		}
		ek := edgeKey{consumer: sp.service, producer: sp.peerService, producerKind: pKind, op: op}
		b := bucketFor(edges, ek)
		b.add(sp.durationMs, sp.isError, sp.endTime)
	}

	// Persist ServiceDependencies
	for k, b := range edges {
		consumer, err := ensureNode(k.consumer, domain.NodeService)
		if err != nil {
			return nil, err
		}
		producer, err := ensureNode(k.producer, k.producerKind)
		if err != nil {
			return nil, err
		}
		if consumer == producer {
			continue
		}
		p50, p95, p99 := b.percentiles()
		conf := math.Min(1.0, 0.5+0.12*math.Log10(float64(b.calls+1)))
		if err := r.store.UpsertDependency(ctx, &domain.ServiceDependency{
			ConsumerServiceID: consumer,
			ProducerServiceID: producer,
			OperationKey:      k.op,
			Source:            domain.SourceOTLP,
			Status:            domain.DepActive,
			CallCount:         b.calls,
			LinkedServerSpans: b.linked,
			LastLinkedAt:      b.lastLinked,
			ErrorCount:        b.errors,
			LatencyP50Ms:      p50,
			LatencyP95Ms:      p95,
			LatencyP99Ms:      p99,
			Confidence:        math.Round(conf*100) / 100,
			FirstSeenAt:       b.firstSeen,
			LastSeenAt:        b.lastSeen,
		}); err != nil {
			return nil, err
		}
		summary.EdgesRecorded++
	}

	return summary, nil
}

// extractPeerTarget classifies an outgoing CLIENT/PRODUCER span target as a database,
// message queue, external API, or internal service using OTel semantic conventions.
func extractPeerTarget(spanName string, attrs []*commonpb.KeyValue) (name string, kind domain.NodeKind, operation string) {
	// 1. Database spans (db.system + optional db.name / db.namespace)
	if dbSys := strings.ToLower(firstNonEmpty(attrString(attrs, "db.system.name"), attrString(attrs, "db.system"))); dbSys != "" {
		dbName := firstNonEmpty(attrString(attrs, "db.name"), attrString(attrs, "db.namespace"))
		nodeName := dbSys
		if dbName != "" {
			nodeName = dbSys + ":" + dbName
		}
		op := firstNonEmpty(attrString(attrs, "db.operation.name"), attrString(attrs, "db.operation"))
		table := firstNonEmpty(attrString(attrs, "db.sql.table"), attrString(attrs, "db.collection.name"))
		stmt := firstNonEmpty(attrString(attrs, "db.query.text"), attrString(attrs, "db.statement"))
		switch {
		case op != "" && table != "":
			operation = strings.ToUpper(op) + " " + table
		case op != "":
			operation = strings.ToUpper(op)
		case stmt != "":
			operation = summarizeDBStatement(stmt)
		case strings.TrimSpace(spanName) != "":
			operation = strings.TrimSpace(spanName)
		default:
			operation = "query"
		}
		return nodeName, domain.NodeDatabase, operation
	}

	// 2. Messaging / Queue spans (messaging.system + messaging.destination.name)
	if msgSys := strings.ToLower(attrString(attrs, "messaging.system")); msgSys != "" {
		dest := firstNonEmpty(
			attrString(attrs, "messaging.destination.name"),
			attrString(attrs, "messaging.destination"),
		)
		nodeName := msgSys
		if dest != "" {
			nodeName = msgSys + ":" + dest
		}
		msgOp := firstNonEmpty(
			attrString(attrs, "messaging.operation.name"),
			attrString(attrs, "messaging.operation.type"),
			attrString(attrs, "messaging.operation"),
		)
		switch {
		case msgOp != "" && dest != "":
			operation = strings.ToLower(msgOp) + " " + dest
		case msgOp != "":
			operation = strings.ToLower(msgOp)
		case strings.TrimSpace(spanName) != "":
			operation = strings.TrimSpace(spanName)
		default:
			operation = "publish"
		}
		return nodeName, domain.NodeQueue, operation
	}

	// 3. Explicit peer.service (typically internal service)
	if peerSvc := attrString(attrs, "peer.service"); peerSvc != "" {
		if isExternalHost(peerSvc) {
			return stripHostPort(peerSvc), domain.NodeExternal, ""
		}
		return peerSvc, domain.NodeService, ""
	}

	// 4. server.address / http.host / net.peer.name -> external API or internal service
	host := firstNonEmpty(
		attrString(attrs, "server.address"),
		attrString(attrs, "http.host"),
		attrString(attrs, "net.peer.name"),
	)
	if host != "" {
		cleanHost := stripHostPort(host)
		if isExternalHost(cleanHost) {
			return cleanHost, domain.NodeExternal, ""
		}
		return cleanHost, domain.NodeService, ""
	}
	return "", "", ""
}

func summarizeDBStatement(stmt string) string {
	fields := strings.Fields(strings.TrimSpace(stmt))
	if len(fields) == 0 {
		return "query"
	}
	verb := strings.ToUpper(fields[0])
	// Find table name after FROM / INTO / UPDATE / JOIN
	for i := 1; i < len(fields)-1; i++ {
		kw := strings.ToUpper(fields[i])
		if kw == "FROM" || kw == "INTO" || kw == "JOIN" {
			tbl := strings.Trim(fields[i+1], "`\"'();,")
			if tbl != "" {
				return verb + " " + tbl
			}
		}
	}
	if verb == "UPDATE" && len(fields) >= 2 {
		tbl := strings.Trim(fields[1], "`\"'();,")
		if tbl != "" {
			return "UPDATE " + tbl
		}
	}
	summary := strings.Join(fields, " ")
	if len(summary) > 48 {
		summary = summary[:48] + "..."
	}
	return summary
}

func stripHostPort(host string) string {
	h := strings.TrimSpace(strings.ToLower(host))
	if idx := strings.LastIndexByte(h, ':'); idx > 0 && !strings.Contains(h, "]") {
		h = h[:idx]
	}
	return h
}

var cgnatPrefix = netip.MustParsePrefix("100.64.0.0/10")

func isExternalHost(host string) bool {
	h := stripHostPort(host)
	h = strings.TrimPrefix(strings.TrimSuffix(h, "]"), "[")
	if h == "" || h == "localhost" {
		return false
	}
	if addr, err := netip.ParseAddr(h); err == nil {
		addr = addr.Unmap()
		if addr.IsLoopback() || addr.IsPrivate() || addr.IsLinkLocalUnicast() ||
			addr.IsLinkLocalMulticast() || addr.IsMulticast() || addr.IsUnspecified() ||
			cgnatPrefix.Contains(addr) {
			return false
		}
		return true
	}
	if !strings.Contains(h, ".") {
		return false
	}
	// Internal cluster DNS / loopback / local domains are NOT external APIs.
	for _, internal := range []string{".svc", ".svc.cluster.local", ".cluster.local", ".local", ".internal", ".lan", ".corp"} {
		if strings.HasSuffix(h, internal) {
			return false
		}
	}
	return true
}

func bucketFor[K comparable](m map[K]*metricBucket, k K) *metricBucket {
	b, ok := m[k]
	if !ok {
		b = &metricBucket{}
		m[k] = b
	}
	return b
}

func extractOperation(spanName string, attrs []*commonpb.KeyValue) (domain.Protocol, string) {
	// gRPC semantic conventions
	rpcSvc := attrString(attrs, "rpc.service")
	rpcMethod := attrString(attrs, "rpc.method")
	if rpcSvc != "" && rpcMethod != "" {
		return domain.ProtocolGRPC, fmt.Sprintf("%s/%s", strings.TrimPrefix(rpcSvc, "/"), rpcMethod)
	}

	// GraphQL semantic conventions
	if gqlOp := attrString(attrs, "graphql.operation.type"); gqlOp != "" {
		gqlName := attrString(attrs, "graphql.operation.name")
		if gqlName != "" {
			return domain.ProtocolGraphQL, strings.ToUpper(gqlOp[:1]) + gqlOp[1:] + "." + gqlName
		}
	}

	// HTTP semantic conventions (new & legacy OTel attributes)
	method := firstNonEmpty(attrString(attrs, "http.request.method"), attrString(attrs, "http.method"))
	route := attrString(attrs, "http.route")
	if method != "" && (route == "" || route == "/") {
		path, _, _ := strings.Cut(firstNonEmpty(attrString(attrs, "url.path"), attrString(attrs, "http.target")), "?")
		if route == "" {
			route = path
		}
		// With nested Go ServeMux handlers, otelhttp can capture the outer
		// catch-all "/" but name the span after the inner pattern. Prefer
		// the template only when the verb and concrete path both confirm it.
		verb, pattern, _ := strings.Cut(strings.TrimSpace(spanName), " ")
		if strings.EqualFold(verb, method) && strings.HasPrefix(pattern, "/") &&
			strings.Contains(pattern, "{") && !strings.ContainsAny(pattern, " ?#") {
			segments := strings.Split(strings.Trim(path, "/"), "/")
			if literals, ok := routeSpecificity(segments, pattern); ok && literals < len(segments) {
				route = pattern
			}
		}
	}
	if method != "" && route != "" {
		route, _, _ = strings.Cut(route, "?")
		return domain.ProtocolOpenAPI, strings.ToUpper(method) + " " + route
	}

	// Fallback: parse "GET /path" or "/pkg.Svc/Method" from span name
	trimmed := strings.TrimSpace(spanName)
	if strings.Contains(trimmed, "/") && !strings.Contains(trimmed, " ") {
		clean := strings.TrimPrefix(trimmed, "/")
		if strings.Contains(clean, ".") {
			return domain.ProtocolGRPC, clean
		}
	}
	parts := strings.SplitN(trimmed, " ", 2)
	if len(parts) == 2 {
		switch strings.ToUpper(parts[0]) {
		case "GET", "POST", "PUT", "PATCH", "DELETE", "HEAD", "OPTIONS":
			path, _, _ := strings.Cut(parts[1], "?")
			return domain.ProtocolOpenAPI, strings.ToUpper(parts[0]) + " " + path
		}
	}
	return domain.ProtocolOpenAPI, trimmed
}

func attrString(attrs []*commonpb.KeyValue, key string) string {
	for _, kv := range attrs {
		if kv.GetKey() == key {
			if sv := kv.GetValue().GetStringValue(); sv != "" {
				return sv
			}
		}
	}
	return ""
}

func attrInt(attrs []*commonpb.KeyValue, key string) int64 {
	for _, kv := range attrs {
		if kv.GetKey() == key {
			return kv.GetValue().GetIntValue()
		}
	}
	return 0
}

func firstNonEmpty(vals ...string) string {
	for _, v := range vals {
		if strings.TrimSpace(v) != "" {
			return strings.TrimSpace(v)
		}
	}
	return ""
}
