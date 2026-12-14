package api

import (
	"context"
	"errors"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/ashita-ai/tessera/internal/coordinator"
	"github.com/ashita-ai/tessera/internal/domain"
	"github.com/ashita-ai/tessera/internal/engine"
	"github.com/ashita-ai/tessera/internal/engine/slo"
	"github.com/ashita-ai/tessera/internal/store"
)

type teamView struct {
	domain.Team
	HasSlackWebhook bool `json:"has_slack_webhook"`
}

func viewTeam(t domain.Team) teamView {
	return teamView{Team: t, HasSlackWebhook: t.SlackWebhookURL != ""}
}

func (s *Server) handleListTeams(w http.ResponseWriter, r *http.Request) {
	teams, err := s.store.ListTeams(r.Context())
	if err != nil {
		writeErr(w, err)
		return
	}
	views := make([]teamView, len(teams))
	for i, t := range teams {
		views[i] = viewTeam(t)
	}
	writeJSON(w, http.StatusOK, map[string]any{"teams": views})
}

func (s *Server) handleCreateTeam(w http.ResponseWriter, r *http.Request) {
	var in struct {
		Name            string         `json:"name"`
		Slug            string         `json:"slug"`
		SlackChannel    string         `json:"slack_channel"`
		SlackWebhookURL string         `json:"slack_webhook_url"`
		Metadata        map[string]any `json:"metadata"`
	}
	if err := decodeJSON(r, &in); err != nil {
		writeErr(w, err)
		return
	}
	if strings.TrimSpace(in.Name) == "" {
		writeErr(w, domain.InvalidInput("team name is required"))
		return
	}
	t := &domain.Team{
		Name:            strings.TrimSpace(in.Name),
		Slug:            strings.TrimSpace(in.Slug),
		SlackChannel:    in.SlackChannel,
		SlackWebhookURL: in.SlackWebhookURL,
		Metadata:        in.Metadata,
	}
	if err := s.store.CreateTeam(r.Context(), t); err != nil {
		writeErr(w, err)
		return
	}
	writeJSON(w, http.StatusCreated, viewTeam(*t))
}

func (s *Server) handleGetTeam(w http.ResponseWriter, r *http.Request) {
	t, err := s.store.GetTeam(r.Context(), r.PathValue("id"))
	if err != nil {
		writeErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, viewTeam(*t))
}

func (s *Server) handleUpdateTeam(w http.ResponseWriter, r *http.Request) {
	t, err := s.store.GetTeam(r.Context(), r.PathValue("id"))
	if err != nil {
		writeErr(w, err)
		return
	}
	var in struct {
		Name            *string        `json:"name"`
		SlackChannel    *string        `json:"slack_channel"`
		SlackWebhookURL *string        `json:"slack_webhook_url"`
		Metadata        map[string]any `json:"metadata"`
	}
	if err := decodeJSON(r, &in); err != nil {
		writeErr(w, err)
		return
	}
	if in.Name != nil && strings.TrimSpace(*in.Name) != "" {
		t.Name = strings.TrimSpace(*in.Name)
	}
	if in.SlackChannel != nil {
		t.SlackChannel = *in.SlackChannel
	}
	if in.SlackWebhookURL != nil {
		t.SlackWebhookURL = *in.SlackWebhookURL
	}
	if in.Metadata != nil {
		t.Metadata = in.Metadata
	}
	if err := s.store.UpdateTeam(r.Context(), t); err != nil {
		writeErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, viewTeam(*t))
}

func (s *Server) handleListServices(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	svcs, err := s.store.ListServices(r.Context(), store.ServiceFilter{
		TeamID:      q.Get("team_id"),
		Environment: q.Get("environment"),
		Query:       q.Get("q"),
		Limit:       queryInt(r, "limit", 200),
		Offset:      queryInt(r, "offset", 0),
	})
	if err != nil {
		writeErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"services": svcs})
}

func (s *Server) handleCreateService(w http.ResponseWriter, r *http.Request) {
	var in struct {
		Name            string               `json:"name"`
		DisplayName     string               `json:"display_name"`
		Description     string               `json:"description"`
		Environment     string               `json:"environment"`
		OwnerTeamID     string               `json:"owner_team_id"`
		Kind            domain.NodeKind      `json:"kind"`
		Language        string               `json:"language"`
		RuntimeNeeds    *domain.RuntimeNeeds `json:"runtime_needs"`
		RepoURL         string               `json:"repo_url"`
		RepoPath        string               `json:"repo_path"`
		OTelServiceName string               `json:"otel_service_name"`
		Tier            domain.ServiceTier   `json:"tier"`
		Tags            []string             `json:"tags"`
		Metadata        map[string]any       `json:"metadata"`
	}
	if err := decodeJSON(r, &in); err != nil {
		writeErr(w, err)
		return
	}
	if strings.TrimSpace(in.Name) == "" {
		writeErr(w, domain.InvalidInput("name is required"))
		return
	}
	if in.Kind != "" && !in.Kind.Valid() {
		writeErr(w, domain.InvalidInput("kind must be one of: service, database, queue, external"))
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
	svc := &domain.Service{
		Name:            strings.TrimSpace(in.Name),
		DisplayName:     in.DisplayName,
		Description:     in.Description,
		Environment:     in.Environment,
		OwnerTeamID:     teamID,
		Kind:            in.Kind,
		Language:        strings.TrimSpace(in.Language),
		RuntimeNeeds:    in.RuntimeNeeds,
		RepoURL:         in.RepoURL,
		RepoPath:        in.RepoPath,
		OTelServiceName: in.OTelServiceName,
		Tier:            in.Tier,
		Tags:            in.Tags,
		Metadata:        in.Metadata,
	}
	if err := s.store.CreateService(r.Context(), svc); err != nil {
		writeErr(w, err)
		return
	}
	full, err := s.store.GetService(r.Context(), svc.ID)
	if err != nil {
		writeJSON(w, http.StatusCreated, svc)
		return
	}
	writeJSON(w, http.StatusCreated, full)
}

func (s *Server) handleGetService(w http.ResponseWriter, r *http.Request) {
	svc, err := s.resolveService(r, r.PathValue("id"))
	if err != nil {
		writeErr(w, err)
		return
	}
	ifaces, err := s.store.ListInterfacesByService(r.Context(), svc.ID)
	if err != nil {
		writeErr(w, err)
		return
	}
	upstream, err := s.store.ListDependencies(r.Context(), svc.ID, "")
	if err != nil {
		writeErr(w, err)
		return
	}
	downstream, err := s.store.ListDependencies(r.Context(), "", svc.ID)
	if err != nil {
		writeErr(w, err)
		return
	}
	observed, err := s.store.ListObservedOperations(r.Context(), svc.ID)
	if err != nil {
		writeErr(w, err)
		return
	}

	type ifaceDetail struct {
		domain.ServiceInterface
		ActiveContract *domain.Contract `json:"active_contract,omitempty"`
	}
	detailed := make([]ifaceDetail, 0, len(ifaces))
	for _, iface := range ifaces {
		d := ifaceDetail{ServiceInterface: iface}
		if iface.ActiveContractID != "" {
			c, err := s.store.GetContract(r.Context(), iface.ActiveContractID)
			if err != nil {
				writeErr(w, err)
				return
			}
			d.ActiveContract = c
		}
		detailed = append(detailed, d)
	}

	writeJSON(w, http.StatusOK, map[string]any{
		"service":             svc,
		"interfaces":          detailed,
		"upstream":            upstream,
		"downstream":          downstream,
		"observed_operations": observed,
	})
}

func (s *Server) handleUpdateService(w http.ResponseWriter, r *http.Request) {
	svc, err := s.resolveService(r, r.PathValue("id"))
	if err != nil {
		writeErr(w, err)
		return
	}
	var in struct {
		DisplayName     *string              `json:"display_name"`
		Description     *string              `json:"description"`
		OwnerTeamID     *string              `json:"owner_team_id"`
		Kind            *domain.NodeKind     `json:"kind"`
		Language        *string              `json:"language"`
		RuntimeNeeds    *domain.RuntimeNeeds `json:"runtime_needs"`
		RepoURL         *string              `json:"repo_url"`
		RepoPath        *string              `json:"repo_path"`
		OTelServiceName *string              `json:"otel_service_name"`
		Tier            *domain.ServiceTier  `json:"tier"`
		Tags            []string             `json:"tags"`
	}
	if err := decodeJSON(r, &in); err != nil {
		writeErr(w, err)
		return
	}
	// Resolution above only pinned the identity. Another editor may have
	// transferred this service while the request body was still arriving.
	// Apply just the requested fields to the latest row under its lock.
	ctx := r.Context()
	err = s.store.WithServiceTx(ctx, svc.ID, func(st store.Store) error {
		current, err := st.GetService(ctx, svc.ID)
		if err != nil {
			return err
		}
		if in.DisplayName != nil {
			current.DisplayName = *in.DisplayName
		}
		if in.Description != nil {
			current.Description = *in.Description
		}
		if in.OwnerTeamID != nil {
			tid := strings.TrimSpace(*in.OwnerTeamID)
			current.OwnerTeamID, current.OwnerTeamName = "", ""
			if tid != "" {
				team, err := st.GetTeam(ctx, tid)
				if errors.Is(err, domain.ErrNotFound) {
					team, err = st.GetTeamBySlug(ctx, tid)
				}
				if err != nil {
					return err
				}
				current.OwnerTeamID, current.OwnerTeamName = team.ID, team.Name
			}
		}
		if in.Kind != nil {
			if *in.Kind != "" && !in.Kind.Valid() {
				return domain.InvalidInput("kind must be one of: service, database, queue, external")
			}
			current.Kind = *in.Kind
		}
		if in.Language != nil {
			current.Language = strings.TrimSpace(*in.Language)
		}
		if in.RuntimeNeeds != nil {
			current.RuntimeNeeds = in.RuntimeNeeds
		}
		if in.RepoURL != nil {
			current.RepoURL = *in.RepoURL
		}
		if in.RepoPath != nil {
			current.RepoPath = *in.RepoPath
		}
		if in.OTelServiceName != nil {
			current.OTelServiceName = *in.OTelServiceName
		}
		if in.Tier != nil {
			current.Tier = *in.Tier
		}
		if in.Tags != nil {
			current.Tags = in.Tags
		}
		svc = current
		return st.UpdateService(ctx, current)
	})
	if err != nil {
		writeErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, svc)
}

func (s *Server) handleDeleteService(w http.ResponseWriter, r *http.Request) {
	svc, err := s.resolveService(r, r.PathValue("id"))
	if err != nil {
		writeErr(w, err)
		return
	}
	if err := s.store.DeleteService(r.Context(), svc.ID); err != nil {
		writeErr(w, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (s *Server) handleListInterfaces(w http.ResponseWriter, r *http.Request) {
	svc, err := s.resolveService(r, r.PathValue("id"))
	if err != nil {
		writeErr(w, err)
		return
	}
	ifaces, err := s.store.ListInterfacesByService(r.Context(), svc.ID)
	if err != nil {
		writeErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"interfaces": ifaces})
}

func (s *Server) handleCreateInterface(w http.ResponseWriter, r *http.Request) {
	svc, err := s.resolveService(r, r.PathValue("id"))
	if err != nil {
		writeErr(w, err)
		return
	}
	var in struct {
		Name              string                   `json:"name"`
		Protocol          domain.Protocol          `json:"protocol"`
		Description       string                   `json:"description"`
		CompatibilityMode domain.CompatibilityMode `json:"compatibility_mode"`
		SemverMode        domain.SemverMode        `json:"semver_mode"`
		BasePath          string                   `json:"base_path"`
	}
	if err := decodeJSON(r, &in); err != nil {
		writeErr(w, err)
		return
	}
	if strings.TrimSpace(in.Name) == "" || !in.Protocol.Valid() {
		writeErr(w, domain.InvalidInput("valid name and protocol (openapi, grpc, graphql, asyncapi, json_schema) are required"))
		return
	}
	if in.CompatibilityMode != "" && !in.CompatibilityMode.Valid() {
		writeErr(w, domain.InvalidInput("unsupported compatibility mode"))
		return
	}
	if in.SemverMode != "" && in.SemverMode != domain.SemverAuto && in.SemverMode != domain.SemverEnforce && in.SemverMode != domain.SemverSuggest {
		writeErr(w, domain.InvalidInput("unsupported semver mode"))
		return
	}
	iface := &domain.ServiceInterface{
		ServiceID:         svc.ID,
		Name:              strings.TrimSpace(in.Name),
		Protocol:          in.Protocol,
		Description:       in.Description,
		CompatibilityMode: in.CompatibilityMode,
		SemverMode:        in.SemverMode,
		BasePath:          in.BasePath,
	}
	if err := s.store.CreateInterface(r.Context(), iface); err != nil {
		writeErr(w, err)
		return
	}
	writeJSON(w, http.StatusCreated, iface)
}

func (s *Server) handleCheckService(w http.ResponseWriter, r *http.Request) {
	svc, err := s.resolveService(r, r.PathValue("id"))
	if err != nil {
		writeErr(w, err)
		return
	}
	var in coordinator.PublishInput
	if err := decodeJSON(r, &in); err != nil {
		writeErr(w, err)
		return
	}
	in.ServiceID = svc.ID
	res, err := s.coordinator.Check(r.Context(), in)
	if err != nil {
		writeErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, res)
}

func (s *Server) handlePublishService(w http.ResponseWriter, r *http.Request) {
	svc, err := s.resolveService(r, r.PathValue("id"))
	if err != nil {
		writeErr(w, err)
		return
	}
	var in coordinator.PublishInput
	if err := decodeJSON(r, &in); err != nil {
		writeErr(w, err)
		return
	}
	if in.Force && !s.isAdmin(r) {
		writeErr(w, domain.ErrForbidden)
		return
	}
	in.ServiceID = svc.ID
	res, err := s.coordinator.Publish(r.Context(), in)
	if err != nil {
		writeErr(w, err)
		return
	}
	status := http.StatusOK
	if res.Action == "published" || res.Action == "force_published" {
		status = http.StatusCreated
	} else if res.Action == "proposal_created" {
		status = http.StatusAccepted
	}
	writeJSON(w, status, res)
}

func (s *Server) handleListContracts(w http.ResponseWriter, r *http.Request) {
	contracts, err := s.store.ListContractsByInterface(r.Context(), r.PathValue("id"))
	if err != nil {
		writeErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"contracts": contracts})
}

func (s *Server) handleGetContract(w http.ResponseWriter, r *http.Request) {
	c, err := s.store.GetContract(r.Context(), r.PathValue("id"))
	if err != nil {
		writeErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, c)
}

func (s *Server) handleStatelessDiff(w http.ResponseWriter, r *http.Request) {
	var in struct {
		Protocol          domain.Protocol           `json:"protocol"`
		OldSpec           string                    `json:"old_spec"`
		NewSpec           string                    `json:"new_spec"`
		CompatibilityMode domain.CompatibilityMode  `json:"compatibility_mode"`
		OldGuarantees     *domain.ServiceGuarantees `json:"old_guarantees,omitempty"`
		NewGuarantees     *domain.ServiceGuarantees `json:"new_guarantees,omitempty"`
	}
	if err := decodeJSON(r, &in); err != nil {
		writeErr(w, err)
		return
	}
	if in.CompatibilityMode == "" {
		in.CompatibilityMode = domain.CompatBackward
	}
	if !in.CompatibilityMode.Valid() {
		writeErr(w, domain.InvalidInput("unsupported compatibility mode"))
		return
	}
	eng, err := s.engines.Get(in.Protocol)
	if err != nil {
		writeErr(w, err)
		return
	}
	res, err := eng.Diff(in.OldSpec, in.NewSpec, in.CompatibilityMode)
	if err != nil {
		writeErr(w, domain.InvalidInput(err.Error()))
		return
	}
	if sloChanges := slo.Diff(in.OldGuarantees, in.NewGuarantees, in.CompatibilityMode); len(sloChanges) > 0 {
		res = engine.FinalizeDiff(in.Protocol, in.CompatibilityMode, append(res.Changes, sloChanges...))
	}
	writeJSON(w, http.StatusOK, res)
}

func (s *Server) handleTopology(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	g, err := s.graph.BuildServiceGraph(r.Context(), q.Get("team_id"), q.Get("environment"))
	if err != nil {
		writeErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, g)
}

func (s *Server) handleBlastRadius(w http.ResponseWriter, r *http.Request) {
	svc, err := s.resolveService(r, r.PathValue("id"))
	if err != nil {
		writeErr(w, err)
		return
	}
	op := r.URL.Query().Get("operation")
	depth := queryInt(r, "depth", 5)
	res, err := s.graph.BlastRadius(r.Context(), svc.ID, op, depth)
	if err != nil {
		writeErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, res)
}

func (s *Server) handleDrift(w http.ResponseWriter, r *http.Request) {
	svcID := r.URL.Query().Get("service_id")
	if svcID != "" {
		if svc, err := s.resolveService(r, svcID); err == nil {
			svcID = svc.ID
		}
	}
	report, err := s.drift.Analyze(r.Context(), svcID)
	if err != nil {
		writeErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, report)
}

func (s *Server) handleListDependencies(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	deps, err := s.store.ListDependencies(r.Context(), q.Get("consumer_service_id"), q.Get("producer_service_id"))
	if err != nil {
		writeErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"dependencies": deps})
}

// A declaration can narrow the scope of an inferred dependency. Once there
// is a contract, a typo must not silently opt a caller out of every review.
func validateDeclaredOperation(ctx context.Context, st store.Store, producerID, interfaceID, key string) error {
	if key == "*" {
		return nil
	}
	interfaces, err := st.ListInterfacesByService(ctx, producerID)
	if err != nil {
		return err
	}
	hasOperations := false
	for _, iface := range interfaces {
		if iface.ActiveContractID == "" || (interfaceID != "" && iface.ID != interfaceID) {
			continue
		}
		active, err := st.GetContract(ctx, iface.ActiveContractID)
		if err != nil {
			return err
		}
		for _, op := range active.Operations {
			hasOperations = true
			if op.Key == key {
				return nil
			}
		}
	}
	if hasOperations {
		return domain.InvalidInput("unknown operation_key. Choose an operation from the producer's active contract or use * for all operations")
	}
	return nil
}

func (s *Server) handleUpsertDependency(w http.ResponseWriter, r *http.Request) {
	var in struct {
		ExpectedUpdatedAt *string                 `json:"expected_updated_at"`
		ConsumerServiceID string                  `json:"consumer_service_id"`
		ProducerServiceID string                  `json:"producer_service_id"`
		InterfaceID       string                  `json:"interface_id"`
		OperationKey      string                  `json:"operation_key"`
		UsedFields        []string                `json:"used_fields"`
		Source            domain.DependencySource `json:"source"`
		PinnedVersion     string                  `json:"pinned_version"`
	}
	if err := decodeJSON(r, &in); err != nil {
		writeErr(w, err)
		return
	}
	if in.ConsumerServiceID == "" || in.ProducerServiceID == "" {
		writeErr(w, domain.InvalidInput("consumer_service_id and producer_service_id are required"))
		return
	}
	in.OperationKey = strings.TrimSpace(in.OperationKey)
	if in.OperationKey == "" {
		in.OperationKey = "*"
	}
	for i, field := range in.UsedFields {
		in.UsedFields[i] = strings.TrimSpace(field)
		if in.UsedFields[i] == "" {
			writeErr(w, domain.InvalidInput("used_fields cannot contain blank entries. Send [] to include all fields"))
			return
		}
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
	if in.InterfaceID != "" {
		iface, err := s.store.GetInterface(r.Context(), in.InterfaceID)
		if err != nil {
			writeErr(w, err)
			return
		}
		if iface.ServiceID != pSvc.ID {
			writeErr(w, domain.InvalidInput("interface_id must belong to the producer"))
			return
		}
	}
	dep := &domain.ServiceDependency{
		ConsumerServiceID: cSvc.ID,
		ProducerServiceID: pSvc.ID,
		InterfaceID:       in.InterfaceID,
		OperationKey:      in.OperationKey,
		UsedFields:        in.UsedFields,
		Source:            in.Source,
		PinnedVersion:     in.PinnedVersion,
		Confidence:        1.0,
	}
	ctx := r.Context()
	switch in.Source {
	case "", domain.SourceDeclared:
		// Validate against the same active contract that will govern the
		// declaration. A concurrent publisher takes this producer lock too.
		err = s.store.WithServiceTx(ctx, pSvc.ID, func(st store.Store) error {
			if err := validateDeclaredOperation(ctx, st, pSvc.ID, in.InterfaceID, in.OperationKey); err != nil {
				return err
			}
			if in.ExpectedUpdatedAt == nil {
				return st.UpsertDependency(ctx, dep)
			}
			var expected time.Time
			if *in.ExpectedUpdatedAt != "" {
				t, err := time.Parse(time.RFC3339Nano, *in.ExpectedUpdatedAt)
				if err != nil || t.IsZero() {
					return domain.InvalidInput("expected_updated_at must be the declaration timestamp or an empty string for creation")
				}
				expected = t
			}
			return st.SaveDeclaration(ctx, dep, expected)
		})
	case domain.SourceOTLP, domain.SourceStatic:
		// Discovery can see operations before a producer publishes them.
		if in.ExpectedUpdatedAt != nil {
			err = domain.InvalidInput("only declared dependencies support expected_updated_at")
		} else {
			err = s.store.UpsertDependency(ctx, dep)
		}
	default:
		err = domain.InvalidInput("source must be declared, otlp or static")
	}
	if err != nil {
		writeErr(w, err)
		return
	}
	writeJSON(w, http.StatusCreated, dep)
}

func (s *Server) handleDeleteDependency(w http.ResponseWriter, r *http.Request) {
	if err := s.store.DeleteDependency(r.Context(), r.PathValue("id")); err != nil {
		writeErr(w, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (s *Server) handleListChangeSets(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	list, err := s.store.ListChangeSets(r.Context(), store.ChangeSetFilter{
		Query:         q.Get("q"),
		ServiceID:     q.Get("service_id"),
		ParticipantID: q.Get("participant_id"),
		Status:        domain.ChangeSetStatus(q.Get("status")),
		Limit:         queryInt(r, "limit", 100),
		Offset:        queryInt(r, "offset", 0),
	})
	if err != nil {
		writeErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"changesets": list})
}

func (s *Server) handleGetChangeSet(w http.ResponseWriter, r *http.Request) {
	result, err := s.coordinator.GetReview(r.Context(), r.PathValue("id"))
	if err != nil {
		writeErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, result)
}

func (s *Server) handleAcknowledgeChangeSet(w http.ResponseWriter, r *http.Request) {
	var in coordinator.ConsumerResponse
	if err := decodeJSON(r, &in); err != nil {
		writeErr(w, err)
		return
	}
	if in.ConsumerServiceID == "" || in.Response == "" {
		writeErr(w, domain.InvalidInput("consumer_service_id and response (approved|migrating|blocked) are required"))
		return
	}
	cSvc, err := s.resolveService(r, in.ConsumerServiceID)
	if err != nil {
		writeErr(w, err)
		return
	}
	if !s.isAdmin(r) {
		key, ok := r.Context().Value(authCtxKey{}).(*domain.APIKey)
		if !ok || key.TeamID == "" || key.TeamID != cSvc.OwnerTeamID {
			writeErr(w, domain.ErrForbidden)
			return
		}
	}
	in.ConsumerServiceID = cSvc.ID
	result, err := s.coordinator.Respond(r.Context(), r.PathValue("id"), in)
	if err != nil {
		writeErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, result)
}

func (s *Server) handleForcePublishChangeSet(w http.ResponseWriter, r *http.Request) {
	if !s.isAdmin(r) {
		writeErr(w, domain.ErrForbidden)
		return
	}
	var in struct {
		Actor  string `json:"actor"`
		Reason string `json:"reason"`
	}
	if err := decodeJSON(r, &in); err != nil {
		writeErr(w, err)
		return
	}
	if strings.TrimSpace(in.Reason) == "" {
		writeErr(w, domain.InvalidInput("reason is required for force-publish"))
		return
	}
	cs, published, err := s.coordinator.ForcePublishChangeSet(r.Context(), r.PathValue("id"), in.Actor, in.Reason)
	if err != nil {
		writeErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"changeset":           cs,
		"published_contracts": published,
	})
}

// Only the current producer team or an administrator may replace or
// withdraw a review. The same check protects the three-way merge preview.
func (s *Server) authorizeReviewChange(r *http.Request) error {
	if !s.isAdmin(r) {
		key, ok := r.Context().Value(authCtxKey{}).(*domain.APIKey)
		if !ok || key.TeamID == "" {
			return domain.ErrForbidden
		}
		cs, err := s.store.GetChangeSet(r.Context(), r.PathValue("id"))
		if err != nil {
			return err
		}
		svc, err := s.store.GetService(r.Context(), cs.ServiceID)
		if err != nil {
			return err
		}
		if svc.OwnerTeamID != key.TeamID {
			return domain.ErrForbidden
		}
	}
	return nil
}

func (s *Server) reviewActor(r *http.Request) (string, error) {
	if err := s.authorizeReviewChange(r); err != nil {
		return "", err
	}
	var in struct {
		Actor string `json:"actor"`
	}
	if r.ContentLength != 0 {
		if err := decodeJSON(r, &in); err != nil {
			return "", err
		}
	}
	return in.Actor, nil
}

func (s *Server) handleRebasePreview(w http.ResponseWriter, r *http.Request) {
	if err := s.authorizeReviewChange(r); err != nil {
		writeErr(w, err)
		return
	}
	var in struct {
		Choices coordinator.RebaseChoices `json:"choices,omitempty"`
	}
	if r.ContentLength != 0 {
		if err := decodeJSON(r, &in); err != nil {
			writeErr(w, err)
			return
		}
	}
	result, err := s.coordinator.PreviewRebase(r.Context(), r.PathValue("id"), in.Choices)
	if err != nil {
		writeErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, result)
}

func (s *Server) handleRebaseChangeSet(w http.ResponseWriter, r *http.Request) {
	if err := s.authorizeReviewChange(r); err != nil {
		writeErr(w, err)
		return
	}
	var in struct {
		Choices coordinator.RebaseChoices `json:"choices,omitempty"`
		Token   string                    `json:"rebase_token"`
		Actor   string                    `json:"actor"`
	}
	if err := decodeJSON(r, &in); err != nil {
		writeErr(w, err)
		return
	}
	result, err := s.coordinator.RebaseChangeSet(r.Context(), r.PathValue("id"), in.Token, in.Actor, in.Choices)
	if err != nil {
		writeErr(w, err)
		return
	}
	writeJSON(w, http.StatusCreated, map[string]any{"changeset": result})
}

func (s *Server) handleRefreshChangeSet(w http.ResponseWriter, r *http.Request) {
	actor, err := s.reviewActor(r)
	if err != nil {
		writeErr(w, err)
		return
	}
	cs, err := s.coordinator.RefreshChangeSet(r.Context(), r.PathValue("id"), actor)
	if err != nil {
		writeErr(w, err)
		return
	}
	writeJSON(w, http.StatusCreated, map[string]any{"changeset": cs})
}

func (s *Server) handleWithdrawChangeSet(w http.ResponseWriter, r *http.Request) {
	actor, err := s.reviewActor(r)
	if err != nil {
		writeErr(w, err)
		return
	}
	cs, err := s.coordinator.WithdrawChangeSet(r.Context(), r.PathValue("id"), actor)
	if err != nil {
		writeErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, cs)
}

func (s *Server) handleListAudit(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	events, err := s.store.ListAuditEvents(r.Context(), store.AuditFilter{
		EntityType: q.Get("entity_type"),
		EntityID:   q.Get("entity_id"),
		Action:     q.Get("action"),
		Limit:      queryInt(r, "limit", 100),
		Offset:     queryInt(r, "offset", 0),
	})
	if err != nil {
		writeErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"events": events})
}

func (s *Server) handleListAPIKeys(w http.ResponseWriter, r *http.Request) {
	keys, err := s.store.ListAPIKeys(r.Context(), r.URL.Query().Get("team_id"))
	if err != nil {
		writeErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"api_keys": keys})
}

func (s *Server) handleCreateAPIKey(w http.ResponseWriter, r *http.Request) {
	if !s.isAdmin(r) {
		writeErr(w, domain.ErrForbidden)
		return
	}
	var in struct {
		Name           string     `json:"name"`
		TeamID         string     `json:"team_id"`
		Scopes         []string   `json:"scopes"`
		AgentName      string     `json:"agent_name"`
		AgentFramework string     `json:"agent_framework"`
		ExpiresAt      *time.Time `json:"expires_at"`
	}
	if err := decodeJSON(r, &in); err != nil {
		writeErr(w, err)
		return
	}
	if strings.TrimSpace(in.Name) == "" || in.TeamID == "" {
		writeErr(w, domain.InvalidInput("name and team_id are required"))
		return
	}
	raw := randomToken("tsr_")
	k := &domain.APIKey{
		KeyHash:        sha256Hex(raw),
		KeyPrefix:      raw[:12],
		Name:           strings.TrimSpace(in.Name),
		TeamID:         in.TeamID,
		Scopes:         in.Scopes,
		AgentName:      in.AgentName,
		AgentFramework: in.AgentFramework,
		ExpiresAt:      in.ExpiresAt,
	}
	if err := s.store.CreateAPIKey(r.Context(), k); err != nil {
		writeErr(w, err)
		return
	}
	writeJSON(w, http.StatusCreated, map[string]any{
		"api_key": k,
		"token":   raw, // shown once
	})
}

func (s *Server) handleRevokeAPIKey(w http.ResponseWriter, r *http.Request) {
	if err := s.store.RevokeAPIKey(r.Context(), r.PathValue("id")); err != nil {
		writeErr(w, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// Webhook paths, userinfo and query parameters often contain credentials.
func webhookOrigin(raw string) string {
	u, err := url.Parse(raw)
	if err != nil || u.Host == "" {
		return ""
	}
	return u.Scheme + "://" + u.Host
}

func (s *Server) handleListWebhooks(w http.ResponseWriter, r *http.Request) {
	list, err := s.store.ListWebhooks(r.Context(), r.URL.Query().Get("team_id"))
	if err != nil {
		writeErr(w, err)
		return
	}
	for i := range list {
		list[i].URL = webhookOrigin(list[i].URL)
	}
	writeJSON(w, http.StatusOK, map[string]any{"webhooks": list})
}

func (s *Server) handleCreateWebhook(w http.ResponseWriter, r *http.Request) {
	var in struct {
		TeamID  string   `json:"team_id"`
		Kind    string   `json:"kind"`
		URL     string   `json:"url"`
		Secret  string   `json:"secret"`
		Events  []string `json:"events"`
		Enabled *bool    `json:"enabled"`
	}
	if err := decodeJSON(r, &in); err != nil {
		writeErr(w, err)
		return
	}
	if strings.TrimSpace(in.URL) == "" {
		writeErr(w, domain.InvalidInput("url is required"))
		return
	}
	enabled := true
	if in.Enabled != nil {
		enabled = *in.Enabled
	}
	wh := &domain.WebhookConfig{
		TeamID:  in.TeamID,
		Kind:    in.Kind,
		URL:     strings.TrimSpace(in.URL),
		Secret:  in.Secret,
		Events:  in.Events,
		Enabled: enabled,
	}
	if err := s.store.CreateWebhook(r.Context(), wh); err != nil {
		writeErr(w, err)
		return
	}
	wh.URL = webhookOrigin(wh.URL)
	writeJSON(w, http.StatusCreated, wh)
}

func (s *Server) handleDeleteWebhook(w http.ResponseWriter, r *http.Request) {
	if err := s.store.DeleteWebhook(r.Context(), r.PathValue("id")); err != nil {
		writeErr(w, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// resolveService resolves a path parameter by UUID, service name, or OTel service name.
func (s *Server) resolveService(r *http.Request, ref string) (*domain.Service, error) {
	ctx := r.Context()
	env := strings.TrimSpace(r.URL.Query().Get("environment"))
	svc, err := s.store.GetService(ctx, ref)
	if err == nil && (env == "" || svc.Environment == env) {
		return svc, nil
	}
	if err != nil && !errors.Is(err, domain.ErrNotFound) {
		return nil, err
	}
	// Explicit environments are a hard boundary. An unscoped OTLP lookup
	// could otherwise send a staging publication to production.
	if env != "" {
		return s.store.GetServiceByName(ctx, ref, env)
	}
	svc, err = s.store.GetServiceByName(ctx, ref, "production")
	if errors.Is(err, domain.ErrNotFound) {
		return s.store.GetServiceByOTelName(ctx, ref)
	}
	return svc, err
}
