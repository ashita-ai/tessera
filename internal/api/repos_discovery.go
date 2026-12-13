package api

import (
	"crypto/rand"
	"io"
	"net/http"
	"strings"
	"time"

	coltracepb "go.opentelemetry.io/proto/otlp/collector/trace/v1"
	commonpb "go.opentelemetry.io/proto/otlp/common/v1"
	resourcepb "go.opentelemetry.io/proto/otlp/resource/v1"
	tracepb "go.opentelemetry.io/proto/otlp/trace/v1"

	"github.com/ashita-ai/tessera/internal/discovery"
	"github.com/ashita-ai/tessera/internal/domain"
	"github.com/ashita-ai/tessera/internal/store"
)

func (s *Server) handleStats(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()

	teams, err := s.store.ListTeams(ctx)
	if err != nil {
		writeErr(w, err)
		return
	}
	services, err := s.store.ListServices(ctx, store.ServiceFilter{Limit: 10000})
	if err != nil {
		writeErr(w, err)
		return
	}
	repos, err := s.store.ListRepos(ctx)
	if err != nil {
		writeErr(w, err)
		return
	}
	pendingCS, err := s.store.ListChangeSets(ctx, store.ChangeSetFilter{
		Status: domain.ChangeSetPending,
		Limit:  1000,
	})
	if err != nil {
		writeErr(w, err)
		return
	}
	deps, err := s.store.ListAllDependencies(ctx)
	if err != nil {
		writeErr(w, err)
		return
	}
	obsOps, err := s.store.ListAllObservedOperations(ctx)
	if err != nil {
		writeErr(w, err)
		return
	}

	ifaceCount := 0
	contractCount := 0
	for _, svc := range services {
		ifaces, err := s.store.ListInterfacesByService(ctx, svc.ID)
		if err != nil {
			continue
		}
		ifaceCount += len(ifaces)
		for _, iface := range ifaces {
			contracts, err := s.store.ListContractsByInterface(ctx, iface.ID)
			if err != nil {
				continue
			}
			contractCount += len(contracts)
		}
	}

	var observedCalls int64
	for _, op := range obsOps {
		observedCalls += op.CallCount
	}

	driftCount := 0
	if report, err := s.drift.Analyze(ctx, ""); err == nil && report != nil {
		driftCount = len(report.Findings)
	}

	writeJSON(w, http.StatusOK, map[string]any{
		"teams":              len(teams),
		"services":           len(services),
		"interfaces":         ifaceCount,
		"contracts":          contractCount,
		"repos":              len(repos),
		"pending_changesets": len(pendingCS),
		"drift_findings":     driftCount,
		"observed_calls":     observedCalls,
		"dependencies":       len(deps),
	})
}

func (s *Server) handleListRepos(w http.ResponseWriter, r *http.Request) {
	repos, err := s.store.ListRepos(r.Context())
	if err != nil {
		writeErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"repos": repos})
}

func (s *Server) handleCreateRepo(w http.ResponseWriter, r *http.Request) {
	var in struct {
		Name                string   `json:"name"`
		GitURL              string   `json:"git_url"`
		DefaultBranch       string   `json:"default_branch"`
		OwnerTeamID         string   `json:"owner_team_id"`
		SpecPaths           []string `json:"spec_paths"`
		SyncEnabled         *bool    `json:"sync_enabled"`
		PollIntervalSeconds int      `json:"poll_interval_seconds"`
		SyncNow             bool     `json:"sync_now"`
	}
	if err := decodeJSON(r, &in); err != nil {
		writeErr(w, err)
		return
	}
	name := strings.TrimSpace(in.Name)
	gitURL := strings.TrimSpace(in.GitURL)
	if name == "" || gitURL == "" {
		writeErr(w, domain.InvalidInput("name and git_url are required"))
		return
	}
	if _, _, err := discovery.ValidateGitSource(gitURL); err != nil {
		writeErr(w, err)
		return
	}

	teamID := strings.TrimSpace(in.OwnerTeamID)
	if teamID != "" {
		if t, err := s.store.GetTeam(r.Context(), teamID); err == nil {
			teamID = t.ID
		} else if t, slugErr := s.store.GetTeamBySlug(r.Context(), teamID); slugErr == nil {
			teamID = t.ID
		} else {
			writeErr(w, err)
			return
		}
	}

	syncEnabled := true
	if in.SyncEnabled != nil {
		syncEnabled = *in.SyncEnabled
	}
	branch := strings.TrimSpace(in.DefaultBranch)
	if branch == "" {
		branch = "main"
	}
	pollSec := in.PollIntervalSeconds
	if pollSec <= 0 {
		pollSec = 300
	}

	repo := &domain.Repo{
		Name:                name,
		GitURL:              gitURL,
		DefaultBranch:       branch,
		OwnerTeamID:         teamID,
		SpecPaths:           in.SpecPaths,
		SyncEnabled:         syncEnabled,
		PollIntervalSeconds: pollSec,
	}
	if err := s.store.CreateRepo(r.Context(), repo); err != nil {
		writeErr(w, err)
		return
	}
	_ = s.store.AppendAuditEvent(r.Context(), &domain.AuditEvent{
		EntityType: "repo",
		EntityID:   repo.ID,
		Action:     "repo.created",
		Actor:      "api",
		ActorType:  "human",
		Payload:    map[string]any{"name": repo.Name, "git_url": repo.GitURL, "branch": repo.DefaultBranch},
	})

	if in.SyncNow && s.syncer != nil {
		_, _ = s.syncer.SyncRepo(r.Context(), repo.ID)
	}

	full, err := s.store.GetRepo(r.Context(), repo.ID)
	if err != nil {
		writeJSON(w, http.StatusCreated, repo)
		return
	}
	writeJSON(w, http.StatusCreated, full)
}

func (s *Server) handleGetRepo(w http.ResponseWriter, r *http.Request) {
	repo, err := s.store.GetRepo(r.Context(), r.PathValue("id"))
	if err != nil {
		writeErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, repo)
}

func (s *Server) handleUpdateRepo(w http.ResponseWriter, r *http.Request) {
	repo, err := s.store.GetRepo(r.Context(), r.PathValue("id"))
	if err != nil {
		writeErr(w, err)
		return
	}
	var in struct {
		Name                *string  `json:"name"`
		GitURL              *string  `json:"git_url"`
		DefaultBranch       *string  `json:"default_branch"`
		OwnerTeamID         *string  `json:"owner_team_id"`
		SpecPaths           []string `json:"spec_paths"`
		SyncEnabled         *bool    `json:"sync_enabled"`
		PollIntervalSeconds *int     `json:"poll_interval_seconds"`
	}
	if err := decodeJSON(r, &in); err != nil {
		writeErr(w, err)
		return
	}
	if in.Name != nil && strings.TrimSpace(*in.Name) != "" {
		repo.Name = strings.TrimSpace(*in.Name)
	}
	if in.GitURL != nil && strings.TrimSpace(*in.GitURL) != "" {
		url := strings.TrimSpace(*in.GitURL)
		if _, _, err := discovery.ValidateGitSource(url); err != nil {
			writeErr(w, err)
			return
		}
		repo.GitURL = url
	}
	if in.DefaultBranch != nil && strings.TrimSpace(*in.DefaultBranch) != "" {
		repo.DefaultBranch = strings.TrimSpace(*in.DefaultBranch)
	}
	if in.OwnerTeamID != nil {
		tid := strings.TrimSpace(*in.OwnerTeamID)
		if tid != "" {
			if t, err := s.store.GetTeam(r.Context(), tid); err == nil {
				tid = t.ID
			} else if t, slugErr := s.store.GetTeamBySlug(r.Context(), tid); slugErr == nil {
				tid = t.ID
			} else {
				writeErr(w, err)
				return
			}
		}
		repo.OwnerTeamID = tid
	}
	if in.SpecPaths != nil {
		repo.SpecPaths = in.SpecPaths
	}
	if in.SyncEnabled != nil {
		repo.SyncEnabled = *in.SyncEnabled
	}
	if in.PollIntervalSeconds != nil && *in.PollIntervalSeconds > 0 {
		repo.PollIntervalSeconds = *in.PollIntervalSeconds
	}
	if err := s.store.UpdateRepo(r.Context(), repo); err != nil {
		writeErr(w, err)
		return
	}
	updated, err := s.store.GetRepo(r.Context(), repo.ID)
	if err != nil {
		writeJSON(w, http.StatusOK, repo)
		return
	}
	writeJSON(w, http.StatusOK, updated)
}

func (s *Server) handleDeleteRepo(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	if err := s.store.DeleteRepo(r.Context(), id); err != nil {
		writeErr(w, err)
		return
	}
	_ = s.store.AppendAuditEvent(r.Context(), &domain.AuditEvent{
		EntityType: "repo",
		EntityID:   id,
		Action:     "repo.deleted",
		Actor:      "api",
		ActorType:  "human",
	})
	w.WriteHeader(http.StatusNoContent)
}

func (s *Server) handleSyncRepo(w http.ResponseWriter, r *http.Request) {
	if s.syncer == nil {
		writeErr(w, domain.InvalidInput("git syncer is not configured"))
		return
	}
	report, err := s.syncer.SyncRepo(r.Context(), r.PathValue("id"))
	if err != nil {
		writeErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, report)
}

func (s *Server) handleDiscoverScan(w http.ResponseWriter, r *http.Request) {
	if s.syncer == nil {
		writeErr(w, domain.InvalidInput("discovery syncer is not configured"))
		return
	}
	var in struct {
		Path                string `json:"path"`
		OwnerTeamID         string `json:"owner_team_id"`
		AutoImport          bool   `json:"auto_import"`
		SynthesizeContracts *bool  `json:"synthesize_contracts"`
	}
	if err := decodeJSON(r, &in); err != nil {
		writeErr(w, err)
		return
	}
	if strings.TrimSpace(in.Path) == "" {
		writeErr(w, domain.InvalidInput("path is required"))
		return
	}
	synthesize := true
	if in.SynthesizeContracts != nil {
		synthesize = *in.SynthesizeContracts
	}
	res, err := s.syncer.ScanAndImport(r.Context(), in.Path, in.OwnerTeamID, in.AutoImport, synthesize)
	if err != nil {
		writeErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, res)
}

func (s *Server) handleDiscoverDocker(w http.ResponseWriter, r *http.Request) {
	var in struct {
		AutoImport bool `json:"auto_import"`
	}
	if r.Body != nil {
		if err := decodeJSON(r, &in); err != nil && !strings.Contains(err.Error(), io.EOF.Error()) {
			writeErr(w, err)
			return
		}
	}
	res, err := discovery.DiscoverDocker(r.Context(), s.store, in.AutoImport)
	if err != nil {
		writeErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, res)
}

func (s *Server) handleDiscoverK8s(w http.ResponseWriter, r *http.Request) {
	var in struct {
		Namespace  string `json:"namespace"`
		Context    string `json:"context"`
		AutoImport bool   `json:"auto_import"`
	}
	if r.Body != nil {
		if err := decodeJSON(r, &in); err != nil && !strings.Contains(err.Error(), io.EOF.Error()) {
			writeErr(w, err)
			return
		}
	}
	res, err := discovery.DiscoverKubernetes(r.Context(), s.store, in.Context, in.Namespace, in.AutoImport)
	if err != nil {
		writeErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, res)
}

func (s *Server) handlePromoteEdge(w http.ResponseWriter, r *http.Request) {
	var in struct {
		ConsumerServiceID string   `json:"consumer_service_id"`
		ProducerServiceID string   `json:"producer_service_id"`
		OperationKey      string   `json:"operation_key"`
		UsedFields        []string `json:"used_fields"`
	}
	if err := decodeJSON(r, &in); err != nil {
		writeErr(w, err)
		return
	}
	if strings.TrimSpace(in.ConsumerServiceID) == "" || strings.TrimSpace(in.ProducerServiceID) == "" {
		writeErr(w, domain.InvalidInput("consumer_service_id and producer_service_id are required"))
		return
	}
	cSvc, err := s.resolveService(r, in.ConsumerServiceID)
	if err != nil {
		writeErr(w, err)
		return
	}
	pSvc, err := s.resolveService(r, in.ProducerServiceID)
	if err != nil {
		writeErr(w, err)
		return
	}
	opKey := strings.TrimSpace(in.OperationKey)
	if opKey == "" {
		opKey = "*"
	}

	dep := &domain.ServiceDependency{
		ConsumerServiceID: cSvc.ID,
		ProducerServiceID: pSvc.ID,
		OperationKey:      opKey,
		UsedFields:        in.UsedFields,
		Source:            domain.SourceDeclared,
		Status:            domain.DepActive,
		Confidence:        1.0,
	}
	if err := s.store.UpsertDependency(r.Context(), dep); err != nil {
		writeErr(w, err)
		return
	}

	_ = s.store.AppendAuditEvent(r.Context(), &domain.AuditEvent{
		EntityType: "dependency",
		EntityID:   dep.ID,
		Action:     "dependency.promoted",
		Actor:      "api",
		ActorType:  "human",
		Payload: map[string]any{
			"consumer_service_id": cSvc.ID,
			"consumer_service":    cSvc.Name,
			"producer_service_id": pSvc.ID,
			"producer_service":    pSvc.Name,
			"operation_key":       opKey,
			"used_fields":         in.UsedFields,
		},
	})

	writeJSON(w, http.StatusCreated, dep)
}

func (s *Server) handleSimulateTrace(w http.ResponseWriter, r *http.Request) {
	var in struct {
		ConsumerService string          `json:"consumer_service"`
		ProducerService string          `json:"producer_service"`
		Kind            domain.NodeKind `json:"kind"`
		Operation       string          `json:"operation"`
		Protocol        string          `json:"protocol"`
		LatencyMs       float64         `json:"latency_ms"`
		StatusCode      int             `json:"status_code"`
		IncludeInfra    bool            `json:"include_infra"`
	}
	// Allow empty body with realistic defaults
	if r.Body != nil {
		if err := decodeJSON(r, &in); err != nil && !strings.Contains(err.Error(), io.EOF.Error()) {
			writeErr(w, err)
			return
		}
	}

	kind := domain.NodeKind(strings.ToLower(strings.TrimSpace(string(in.Kind))))
	if kind == "" {
		kind = domain.NodeService
	}
	if !kind.Valid() {
		writeErr(w, domain.InvalidInput("kind must be one of: service, database, queue, external"))
		return
	}

	consumer := strings.TrimSpace(in.ConsumerService)
	if consumer == "" {
		consumer = "checkout-svc"
	}
	producer := strings.TrimSpace(in.ProducerService)
	if producer == "" {
		switch kind {
		case domain.NodeDatabase:
			producer = "postgresql:orders"
		case domain.NodeQueue:
			producer = "kafka:order-events"
		case domain.NodeExternal:
			producer = "api.stripe.com"
		default:
			producer = "orders-api"
		}
	}

	latencyMs := in.LatencyMs
	if latencyMs <= 0 {
		latencyMs = 42.5
	}
	statusCode := in.StatusCode
	if statusCode <= 0 {
		statusCode = 200
	}

	var req *coltracepb.ExportTraceServiceRequest
	switch kind {
	case domain.NodeDatabase:
		op := strings.TrimSpace(in.Operation)
		if op == "" {
			op = "SELECT orders"
		}
		req = buildSimulatedInfraOTLPRequest(consumer, producer, kind, op, latencyMs, statusCode)
	case domain.NodeQueue:
		op := strings.TrimSpace(in.Operation)
		if op == "" {
			op = "publish"
		}
		req = buildSimulatedInfraOTLPRequest(consumer, producer, kind, op, latencyMs, statusCode)
	case domain.NodeExternal:
		op := strings.TrimSpace(in.Operation)
		if op == "" {
			op = "POST /v1/charges"
		}
		req = buildSimulatedInfraOTLPRequest(consumer, producer, kind, op, latencyMs, statusCode)
	default:
		proto := strings.ToLower(strings.TrimSpace(in.Protocol))
		op := strings.TrimSpace(in.Operation)
		if proto == "" {
			switch {
			case strings.Contains(op, "/") && !strings.Contains(op, " ") && strings.Contains(op, "."):
				proto = string(domain.ProtocolGRPC)
			case strings.HasPrefix(op, "Query.") || strings.HasPrefix(op, "Mutation."):
				proto = string(domain.ProtocolGraphQL)
			default:
				proto = string(domain.ProtocolOpenAPI)
			}
		}
		if op == "" {
			switch proto {
			case string(domain.ProtocolGRPC):
				op = "orders.v1.OrderService/GetOrder"
			case string(domain.ProtocolGraphQL):
				op = "Query.order"
			default:
				op = "GET /orders/{id}"
			}
		}
		req = buildSimulatedOTLPRequest(consumer, producer, op, proto, latencyMs, statusCode, in.IncludeInfra)
	}

	summary, err := s.otlp.IngestRequest(r.Context(), req)
	if err != nil {
		writeErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, summary)
}

func buildSimulatedInfraOTLPRequest(consumer, target string, kind domain.NodeKind, op string, latencyMs float64, statusCode int) *coltracepb.ExportTraceServiceRequest {
	traceID := make([]byte, 16)
	spanID := make([]byte, 8)
	_, _ = rand.Read(traceID)
	_, _ = rand.Read(spanID)

	end := time.Now().UTC()
	start := end.Add(-time.Duration(latencyMs * float64(time.Millisecond)))
	status := &tracepb.Status{Code: tracepb.Status_STATUS_CODE_OK}
	if statusCode >= 500 {
		status = &tracepb.Status{Code: tracepb.Status_STATUS_CODE_ERROR, Message: "simulated error"}
	}

	var attrs []*commonpb.KeyValue
	spanKind := tracepb.Span_SPAN_KIND_CLIENT
	switch kind {
	case domain.NodeDatabase:
		sys, dbName, hasColon := strings.Cut(target, ":")
		attrs = append(attrs, strKV("db.system", sys))
		if hasColon && dbName != "" {
			attrs = append(attrs, strKV("db.name", dbName))
		}
		attrs = append(attrs, strKV("db.statement", op))
	case domain.NodeQueue:
		sys, dest, hasColon := strings.Cut(target, ":")
		spanKind = tracepb.Span_SPAN_KIND_PRODUCER
		attrs = append(attrs, strKV("messaging.system", sys))
		if hasColon && dest != "" {
			attrs = append(attrs, strKV("messaging.destination.name", dest))
		}
		attrs = append(attrs, strKV("messaging.operation", op))
	case domain.NodeExternal:
		attrs = append([]*commonpb.KeyValue{strKV("server.address", target)}, buildProtocolSpanAttrs(string(domain.ProtocolOpenAPI), op, statusCode)...)
	}

	return &coltracepb.ExportTraceServiceRequest{
		ResourceSpans: []*tracepb.ResourceSpans{{
			Resource: &resourcepb.Resource{
				Attributes: []*commonpb.KeyValue{strKV("service.name", consumer)},
			},
			ScopeSpans: []*tracepb.ScopeSpans{{
				Spans: []*tracepb.Span{{
					TraceId:           traceID,
					SpanId:            spanID,
					Name:              op,
					Kind:              spanKind,
					StartTimeUnixNano: uint64(start.UnixNano()),
					EndTimeUnixNano:   uint64(end.UnixNano()),
					Attributes:        attrs,
					Status:            status,
				}},
			}},
		}},
	}
}

func buildSimulatedOTLPRequest(consumer, producer, op, proto string, latencyMs float64, statusCode int, includeInfra bool) *coltracepb.ExportTraceServiceRequest {
	traceID := make([]byte, 16)
	clientSpanID := make([]byte, 8)
	serverSpanID := make([]byte, 8)
	_, _ = rand.Read(traceID)
	_, _ = rand.Read(clientSpanID)
	_, _ = rand.Read(serverSpanID)

	end := time.Now().UTC()
	dur := time.Duration(latencyMs * float64(time.Millisecond))
	start := end.Add(-dur)
	serverStart := start.Add(dur / 10)
	serverEnd := end.Add(-dur / 10)
	if !serverEnd.After(serverStart) {
		serverStart = start
		serverEnd = end
	}

	opAttrs := buildProtocolSpanAttrs(proto, op, statusCode)
	clientAttrs := append([]*commonpb.KeyValue{
		strKV("peer.service", producer),
	}, opAttrs...)

	status := &tracepb.Status{Code: tracepb.Status_STATUS_CODE_OK}
	if statusCode >= 500 {
		status = &tracepb.Status{Code: tracepb.Status_STATUS_CODE_ERROR, Message: "simulated server error"}
	}

	producerSpans := []*tracepb.Span{{
		TraceId:           traceID,
		SpanId:            serverSpanID,
		ParentSpanId:      clientSpanID,
		Name:              op,
		Kind:              tracepb.Span_SPAN_KIND_SERVER,
		StartTimeUnixNano: uint64(serverStart.UnixNano()),
		EndTimeUnixNano:   uint64(serverEnd.UnixNano()),
		Attributes:        opAttrs,
		Status:            status,
	}}

	if includeInfra {
		dbSpanID := make([]byte, 8)
		qSpanID := make([]byte, 8)
		_, _ = rand.Read(dbSpanID)
		_, _ = rand.Read(qSpanID)
		dbEnd := serverStart.Add(dur / 3)
		producerSpans = append(producerSpans,
			&tracepb.Span{
				TraceId:           traceID,
				SpanId:            dbSpanID,
				ParentSpanId:      serverSpanID,
				Name:              "SELECT orders",
				Kind:              tracepb.Span_SPAN_KIND_CLIENT,
				StartTimeUnixNano: uint64(serverStart.UnixNano()),
				EndTimeUnixNano:   uint64(dbEnd.UnixNano()),
				Attributes: []*commonpb.KeyValue{
					strKV("db.system", "postgresql"),
					strKV("db.name", "orders"),
					strKV("db.operation", "SELECT"),
					strKV("db.sql.table", "orders"),
				},
				Status: &tracepb.Status{Code: tracepb.Status_STATUS_CODE_OK},
			},
			&tracepb.Span{
				TraceId:           traceID,
				SpanId:            qSpanID,
				ParentSpanId:      serverSpanID,
				Name:              "publish order-events",
				Kind:              tracepb.Span_SPAN_KIND_PRODUCER,
				StartTimeUnixNano: uint64(dbEnd.UnixNano()),
				EndTimeUnixNano:   uint64(serverEnd.UnixNano()),
				Attributes: []*commonpb.KeyValue{
					strKV("messaging.system", "kafka"),
					strKV("messaging.destination.name", "order-events"),
					strKV("messaging.operation", "publish"),
				},
				Status: &tracepb.Status{Code: tracepb.Status_STATUS_CODE_OK},
			},
		)
	}

	return &coltracepb.ExportTraceServiceRequest{
		ResourceSpans: []*tracepb.ResourceSpans{
			{
				Resource: &resourcepb.Resource{
					Attributes: []*commonpb.KeyValue{strKV("service.name", consumer)},
				},
				ScopeSpans: []*tracepb.ScopeSpans{{
					Spans: []*tracepb.Span{{
						TraceId:           traceID,
						SpanId:            clientSpanID,
						Name:              op,
						Kind:              tracepb.Span_SPAN_KIND_CLIENT,
						StartTimeUnixNano: uint64(start.UnixNano()),
						EndTimeUnixNano:   uint64(end.UnixNano()),
						Attributes:        clientAttrs,
						Status:            status,
					}},
				}},
			},
			{
				Resource: &resourcepb.Resource{
					Attributes: []*commonpb.KeyValue{strKV("service.name", producer)},
				},
				ScopeSpans: []*tracepb.ScopeSpans{{
					Spans: producerSpans,
				}},
			},
		},
	}
}

func buildProtocolSpanAttrs(proto, op string, statusCode int) []*commonpb.KeyValue {
	switch proto {
	case string(domain.ProtocolGRPC):
		clean := strings.TrimPrefix(op, "/")
		svc, method, ok := strings.Cut(clean, "/")
		if !ok {
			svc = "service.v1.API"
			method = clean
		}
		return []*commonpb.KeyValue{
			strKV("rpc.system", "grpc"),
			strKV("rpc.service", svc),
			strKV("rpc.method", method),
		}
	case string(domain.ProtocolGraphQL):
		opType, opName, ok := strings.Cut(op, ".")
		if !ok {
			opType = "query"
			opName = op
		}
		return []*commonpb.KeyValue{
			strKV("graphql.operation.type", strings.ToLower(opType)),
			strKV("graphql.operation.name", opName),
		}
	default:
		method := "GET"
		route := op
		if parts := strings.SplitN(op, " ", 2); len(parts) == 2 {
			method = strings.ToUpper(parts[0])
			route = parts[1]
		}
		return []*commonpb.KeyValue{
			strKV("http.request.method", method),
			strKV("http.route", route),
			intKV("http.response.status_code", int64(statusCode)),
		}
	}
}

func strKV(k, v string) *commonpb.KeyValue {
	return &commonpb.KeyValue{
		Key:   k,
		Value: &commonpb.AnyValue{Value: &commonpb.AnyValue_StringValue{StringValue: v}},
	}
}

func intKV(k string, v int64) *commonpb.KeyValue {
	return &commonpb.KeyValue{
		Key:   k,
		Value: &commonpb.AnyValue{Value: &commonpb.AnyValue_IntValue{IntValue: v}},
	}
}
