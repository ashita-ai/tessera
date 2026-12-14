package topology

import (
	"cmp"
	"context"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/ashita-ai/tessera/internal/domain"
	"github.com/ashita-ai/tessera/internal/store"
)

// DriftAnalyzer reconciles declared service contracts & dependencies against live OTLP telemetry.
type DriftAnalyzer struct {
	store        store.Store
	zombieWindow time.Duration
}

// NewDriftAnalyzer constructs a DriftAnalyzer.
func NewDriftAnalyzer(st store.Store, zombieWindow time.Duration) *DriftAnalyzer {
	if zombieWindow <= 0 {
		zombieWindow = 30 * 24 * time.Hour
	}
	return &DriftAnalyzer{store: st, zombieWindow: zombieWindow}
}

// Analyze inspects a single service (when serviceID != "") or all services and returns
// shadow endpoints, zombie endpoints, undeclared consumers, stale dependencies, and SLO breaches.
func (a *DriftAnalyzer) Analyze(ctx context.Context, serviceID string) (*domain.DriftReport, error) {
	var report *domain.DriftReport
	err := a.store.WithSnapshot(ctx, func(st store.Store) error {
		var err error
		report, err = analyzeDrift(ctx, st, serviceID, a.zombieWindow)
		return err
	})
	return report, err
}

func analyzeDrift(ctx context.Context, st store.Store, serviceID string, window time.Duration) (*domain.DriftReport, error) {
	now := time.Now().UTC()
	cutoff := now.Add(-window)
	var services []domain.Service
	if serviceID != "" {
		s, err := st.GetService(ctx, serviceID)
		if err != nil {
			return nil, err
		}
		services = []domain.Service{*s}
	} else {
		var err error
		services, err = listServices(ctx, st, "")
		if err != nil {
			return nil, err
		}
	}

	allSvcs := services
	if serviceID != "" {
		var err error
		allSvcs, err = listServices(ctx, st, "")
		if err != nil {
			return nil, err
		}
	}
	svcNameByID := map[string]string{}
	for _, s := range allSvcs {
		svcNameByID[s.ID] = s.Name
	}

	report := &domain.DriftReport{
		GeneratedAt: now,
		ServiceID:   serviceID,
		Findings:    []domain.DriftFinding{},
		Counts:      map[string]int{},
	}

	add := func(f domain.DriftFinding) {
		report.Findings = append(report.Findings, f)
		report.Counts[string(f.Kind)]++
	}

	// Fetch each kind of evidence in bulk. The workspace view is polled
	// by the dashboard and must not fetch raw specs for every service.
	ids := make([]string, 0, len(services))
	for _, svc := range services {
		ids = append(ids, svc.ID)
	}
	contracts, err := st.ActiveContractSummaries(ctx, ids)
	if err != nil {
		return nil, err
	}
	var observations []domain.ObservedOperation
	if serviceID != "" {
		observations, err = st.ListObservedOperations(ctx, serviceID)
	} else {
		observations, err = st.ListAllObservedOperations(ctx)
	}
	if err != nil {
		return nil, err
	}
	deps, err := st.ListDependencies(ctx, "", serviceID)
	if err != nil {
		return nil, err
	}
	byProducer := map[string][]domain.ServiceDependency{}
	byService := map[string][]domain.ObservedOperation{}
	for _, d := range deps {
		byProducer[d.ProducerServiceID] = append(byProducer[d.ProducerServiceID], d)
	}
	for _, obs := range observations {
		byService[obs.ServiceID] = append(byService[obs.ServiceID], obs)
	}
	for _, svc := range services {
		active := map[string]*store.ActiveContractSummary{}
		protocolPublished := map[domain.Protocol]time.Time{}
		for i := range contracts[svc.ID] {
			c := &contracts[svc.ID][i]
			if c.PublishedAt.After(protocolPublished[c.Protocol]) {
				protocolPublished[c.Protocol] = c.PublishedAt
			}
			for _, key := range c.OperationKeys {
				if prev := active[key]; prev == nil || c.PublishedAt.After(prev.PublishedAt) {
					active[key] = c
				}
			}
		}
		operationDrift(svc, byService[svc.ID], active, protocolPublished, cutoff, add)
		if rows := byProducer[svc.ID]; len(rows) > 0 {
			dependencyDrift(svc, rows, svcNameByID, indexRoutes(contracts[svc.ID]), cutoff, add)
		}
	}

	slices.SortFunc(report.Findings, func(x, y domain.DriftFinding) int {
		return cmp.Or(cmp.Compare(x.ServiceName, y.ServiceName), cmp.Compare(x.Kind, y.Kind),
			cmp.Compare(x.ConsumerName, y.ConsumerName), cmp.Compare(x.OperationKey, y.OperationKey), cmp.Compare(x.InterfaceID, y.InterfaceID), cmp.Compare(x.Message, y.Message))
	})
	return report, nil
}

func operationDrift(svc domain.Service, obsOps []domain.ObservedOperation, active map[string]*store.ActiveContractSummary, protocolPublished map[domain.Protocol]time.Time, cutoff time.Time, add func(domain.DriftFinding)) {
	observedKeys := map[string]bool{}
	early, recent := map[domain.Protocol]bool{}, map[domain.Protocol]bool{}
	for _, obs := range obsOps {
		if obs.CallCount <= 0 {
			continue
		}
		if !obs.FirstSeenAt.IsZero() && !obs.FirstSeenAt.After(cutoff) {
			early[obs.Protocol] = true
		}
		if obs.LastSeenAt.Before(cutoff) {
			continue
		}
		recent[obs.Protocol] = true
		matchedKey, _ := MatchContractRoute(obs.OperationKey, active)
		if matchedKey == "" {
			if len(active) > 0 && !obs.LastSeenAt.Before(protocolPublished[obs.Protocol]) {
				add(domain.DriftFinding{
					Kind:          domain.DriftShadowOperation,
					Severity:      domain.SeverityWarning,
					ServiceID:     svc.ID,
					ServiceName:   svc.Name,
					OperationKey:  obs.OperationKey,
					ObservedCalls: obs.CallCount,
					ObservedP99Ms: obs.LatencyP99Ms,
					Message:       fmt.Sprintf("Shadow endpoint %q on %s received %d call(s) but is not in any published contract", obs.OperationKey, svc.Name, obs.CallCount),
				})
			}
		} else {
			observedKeys[matchedKey] = true
			if obs.LastSeenAt.Before(active[matchedKey].PublishedAt) {
				continue
			}
			if g := active[matchedKey].Guarantees; g != nil {
				if g.LatencyP99Ms != nil && obs.LatencyP99Ms > *g.LatencyP99Ms {
					add(domain.DriftFinding{
						Kind:          domain.DriftSLOBreach,
						Severity:      domain.SeverityBreaking,
						ServiceID:     svc.ID,
						ServiceName:   svc.Name,
						OperationKey:  matchedKey,
						ObservedCalls: obs.CallCount,
						ObservedP99Ms: obs.LatencyP99Ms,
						ExpectedP99Ms: *g.LatencyP99Ms,
						Message:       fmt.Sprintf("SLO breach on %s (%s): observed p99 %.1fms exceeds contracted %.1fms", svc.Name, matchedKey, obs.LatencyP99Ms, *g.LatencyP99Ms),
					})
				}
				if g.MaxErrorRatePct != nil && obs.CallCount > 0 {
					errPct := (float64(obs.ErrorCount) / float64(obs.CallCount)) * 100.0
					if errPct > *g.MaxErrorRatePct {
						add(domain.DriftFinding{
							Kind:          domain.DriftSLOBreach,
							Severity:      domain.SeverityBreaking,
							ServiceID:     svc.ID,
							ServiceName:   svc.Name,
							OperationKey:  matchedKey,
							ObservedCalls: obs.CallCount,
							Message:       fmt.Sprintf("SLO breach on %s (%s): error rate %.2f%% exceeds contracted %.2f%%", svc.Name, matchedKey, errPct, *g.MaxErrorRatePct),
						})
					}
				}
			}
		}
	}

	// Absence of traffic is only meaningful after a full window with
	// telemetry on this protocol. A new scan or a silent collector does
	// not establish that an operation has been unused.
	for opKey := range active {
		proto := active[opKey].Protocol
		if observedKeys[opKey] || !early[proto] || !recent[proto] || active[opKey].PublishedAt.After(cutoff) {
			continue
		}
		add(domain.DriftFinding{
			Kind: domain.DriftZombieOperation, Severity: domain.SeverityInfo,
			ServiceID: svc.ID, ServiceName: svc.Name, OperationKey: opKey,
			Message: fmt.Sprintf("No calls observed for %q on %s since %s. Verify trace coverage and consumer usage before retiring it.", opKey, svc.Name, cutoff.Format(time.RFC3339)),
		})
	}
}

func dependencyDrift(svc domain.Service, deps []domain.ServiceDependency, names map[string]string, routes contractRoutes, cutoff time.Time, add func(domain.DriftFinding)) {
	c := coverageFor(routes)
	for i := range deps {
		c.record(&deps[i])
	}
	missing := map[callScope]domain.DriftFinding{}
	seen := map[callScope]bool{}
	unknownOp := map[caller]bool{}
	unknownOwner := map[callScope]bool{}
	earlyTraffic := false
	for _, d := range deps {
		if d.Source != domain.SourceOTLP || d.Status == domain.DepRejected || names[d.ConsumerServiceID] == "" || d.CallCount <= 0 {
			continue
		}
		if !d.FirstSeenAt.IsZero() && !d.FirstSeenAt.After(cutoff) {
			earlyTraffic = true
		}
		if d.LastSeenAt.Before(cutoff) {
			continue
		}
		key := c.match(&d)
		// A missing operation or interface cannot prove a scoped
		// declaration is stale, even if it cannot prove coverage either.
		if key.op == "*" {
			unknownOp[caller{key.consumer, key.iface}] = true
		}
		if key.iface == "" {
			unknownOwner[key] = true
			unknownOwner[callScope{key.consumer, "", "*"}] = true
		}
		seen[key] = true
		seen[callScope{key.consumer, key.iface, "*"}] = true
		seen[callScope{key.consumer, "", key.op}] = true
		seen[callScope{key.consumer, "", "*"}] = true
		if d.DeclarationID != "" {
			continue
		}
		// Preserve the explicitly observed scope on promotion. An inferred
		// owner can change if a second interface is subsequently published.
		group := callScope{key.consumer, d.InterfaceID, key.op}
		f := missing[group]
		f.Kind, f.Severity = domain.DriftUndeclaredConsumer, domain.SeverityWarning
		f.ServiceID, f.ServiceName = svc.ID, svc.Name
		f.ConsumerServiceID, f.ConsumerName = key.consumer, names[key.consumer]
		f.InterfaceID, f.InterfaceName = d.InterfaceID, d.InterfaceName
		f.OperationKey, f.PromotionIssue = key.op, d.PromotionIssue
		f.ObservedCalls += d.CallCount
		missing[group] = f
	}
	for _, f := range missing {
		f.Message = fmt.Sprintf("%s called %s on %s %d time(s) without a declaration", f.ConsumerName, f.OperationKey, svc.Name, f.ObservedCalls)
		add(f)
	}
	if !earlyTraffic || len(seen) == 0 {
		return
	}
	for _, d := range deps {
		if d.Source != domain.SourceDeclared || d.Status != domain.DepActive || d.FirstSeenAt.IsZero() || d.FirstSeenAt.After(cutoff) || d.CallCount != 0 {
			continue
		}
		key := callScope{d.ConsumerServiceID, d.InterfaceID, d.OperationKey}
		if names[key.consumer] == "" || seen[key] || unknownOwner[callScope{key.consumer, "", key.op}] ||
			unknownOp[caller{key.consumer, key.iface}] || unknownOp[caller{key.consumer, ""}] {
			continue
		}
		add(domain.DriftFinding{
			Kind: domain.DriftStaleDependency, Severity: domain.SeverityInfo,
			ServiceID: svc.ID, ServiceName: svc.Name, ConsumerServiceID: key.consumer, ConsumerName: names[key.consumer],
			InterfaceID: d.InterfaceID, InterfaceName: d.InterfaceName, OperationKey: key.op,
			Message: fmt.Sprintf("%s declared %s on %s but has no observed calls since %s", names[key.consumer], key.op, svc.Name, cutoff.Format(time.RFC3339)),
		})
	}
}

// MatchContractOp checks exact match first, then OpenAPI template match (e.g. "GET /orders/42" -> "GET /orders/{id}").
func MatchContractOp(observed string, contracted map[string]domain.Operation) string {
	best, _ := MatchContractRoute(observed, contracted)
	return best
}

// MatchContractRoute also reports whether multiple distinct templates tie
// for the best match. A deterministic display label is insufficient to
// choose the scope of a permanent declaration.
func MatchContractRoute[T any](observed string, contracted map[string]T) (string, bool) {
	if _, ok := contracted[observed]; ok {
		return observed, false
	}
	obsParts := strings.SplitN(observed, " ", 2)
	if len(obsParts) != 2 {
		return "", false
	}
	obsMethod, obsPath := obsParts[0], strings.Trim(obsParts[1], "/")
	obsSegs := strings.Split(obsPath, "/")
	// Prefer concrete segments over placeholders. For equally specific
	// templates, use lexical order so every consumer sees the same result.
	best, specificity := "", -1
	ambiguous := false
	for key := range contracted {
		cParts := strings.SplitN(key, " ", 2)
		if len(cParts) != 2 || cParts[0] != obsMethod {
			continue
		}
		literals, match := routeSpecificity(obsSegs, cParts[1])
		if !match || literals < specificity {
			continue
		}
		ambiguous = literals == specificity
		if !ambiguous || key < best {
			best, specificity = key, literals
		}
	}
	return best, ambiguous
}

// Count literal segments so route attribution and drift use the same rules.
func routeSpecificity(observed []string, template string) (int, bool) {
	segments := strings.Split(strings.Trim(template, "/"), "/")
	if len(segments) != len(observed) {
		return 0, false
	}
	literals := 0
	for i, segment := range segments {
		if observed[i] != "" && len(segment) > 2 && strings.HasPrefix(segment, "{") && strings.HasSuffix(segment, "}") {
			continue
		}
		if segment != observed[i] {
			return 0, false
		}
		literals++
	}
	return literals, true
}
