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
	now := time.Now().UTC()
	cutoff := now.Add(-a.zombieWindow)
	var services []domain.Service
	if serviceID != "" {
		s, err := a.store.GetService(ctx, serviceID)
		if err != nil {
			return nil, err
		}
		services = []domain.Service{*s}
	} else {
		var err error
		services, err = listServices(ctx, a.store, "")
		if err != nil {
			return nil, err
		}
	}

	allSvcs := services
	if serviceID != "" {
		var err error
		allSvcs, err = listServices(ctx, a.store, "")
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

	for _, svc := range services {
		ifaces, err := a.store.ListInterfacesByService(ctx, svc.ID)
		if err != nil {
			return nil, err
		}
		obsOps, err := a.store.ListObservedOperations(ctx, svc.ID)
		if err != nil {
			return nil, err
		}

		// Index contracted operations & SLO guarantees across all interfaces of this service.
		contractOps := map[string]domain.Operation{}
		active := map[string]*domain.Contract{}
		protocolPublished := map[domain.Protocol]time.Time{}
		for _, iface := range ifaces {
			if iface.ActiveContractID == "" {
				continue
			}
			c, err := a.store.GetContract(ctx, iface.ActiveContractID)
			if err != nil {
				return nil, err
			}
			if c.PublishedAt.After(protocolPublished[c.Protocol]) {
				protocolPublished[c.Protocol] = c.PublishedAt
			}
			for _, op := range c.Operations {
				contractOps[op.Key] = op
				if prev := active[op.Key]; prev == nil || c.PublishedAt.After(prev.PublishedAt) {
					active[op.Key] = c
				}
			}
		}

		operationDrift(svc, obsOps, contractOps, active, protocolPublished, cutoff, add)
		deps, err := a.store.ListDependencies(ctx, "", svc.ID)
		if err != nil {
			return nil, err
		}
		dependencyDrift(svc, deps, svcNameByID, contractOps, cutoff, add)
	}

	slices.SortFunc(report.Findings, func(x, y domain.DriftFinding) int {
		return cmp.Or(cmp.Compare(x.ServiceName, y.ServiceName), cmp.Compare(x.Kind, y.Kind),
			cmp.Compare(x.ConsumerName, y.ConsumerName), cmp.Compare(x.OperationKey, y.OperationKey), cmp.Compare(x.Message, y.Message))
	})
	return report, nil
}

func operationDrift(svc domain.Service, obsOps []domain.ObservedOperation, contractOps map[string]domain.Operation, active map[string]*domain.Contract, protocolPublished map[domain.Protocol]time.Time, cutoff time.Time, add func(domain.DriftFinding)) {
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
		matchedKey := MatchContractOp(obs.OperationKey, contractOps)
		if matchedKey == "" {
			if len(contractOps) > 0 && !obs.LastSeenAt.Before(protocolPublished[obs.Protocol]) {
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
	for opKey := range contractOps {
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

func dependencyDrift(svc domain.Service, deps []domain.ServiceDependency, svcNameByID map[string]string, contractOps map[string]domain.Operation, cutoff time.Time, add func(domain.DriftFinding)) {
	// Preserve operation scope so declaring one route does not conceal
	// traffic on undeclared routes from the same service.
	type usage struct{ consumer, op string }
	declared := map[usage]bool{}
	eligible := map[usage]bool{}
	earlyTraffic := false
	observed := map[usage]int64{}
	hasTraffic := map[string]bool{}
	for _, d := range deps {
		if d.Status == domain.DepRejected || svcNameByID[d.ConsumerServiceID] == "" {
			continue
		}
		key := usage{d.ConsumerServiceID, d.OperationKey}
		if matched := MatchContractOp(key.op, contractOps); matched != "" {
			key.op = matched
		}
		switch d.Source {
		case domain.SourceDeclared:
			declared[key] = true
			eligible[key] = !d.FirstSeenAt.IsZero() && !d.FirstSeenAt.After(cutoff) && d.CallCount == 0
		case domain.SourceOTLP:
			if d.CallCount <= 0 {
				continue
			}
			if !d.FirstSeenAt.IsZero() && !d.FirstSeenAt.After(cutoff) {
				earlyTraffic = true
			}
			if !d.LastSeenAt.Before(cutoff) {
				observed[key] += d.CallCount
				hasTraffic[key.consumer] = true
			}
		}
	}
	for key, calls := range observed {
		if declared[key] || declared[usage{key.consumer, "*"}] {
			continue
		}
		name := svcNameByID[key.consumer]
		add(domain.DriftFinding{
			Kind: domain.DriftUndeclaredConsumer, Severity: domain.SeverityWarning,
			ServiceID: svc.ID, ServiceName: svc.Name, ConsumerServiceID: key.consumer, ConsumerName: name,
			OperationKey: key.op, ObservedCalls: calls,
			Message: fmt.Sprintf("%s called %s on %s %d time(s) without a declaration", name, key.op, svc.Name, calls),
		})
	}
	if earlyTraffic && len(observed) > 0 {
		for key := range declared {
			if !eligible[key] || observed[key] > 0 || observed[usage{key.consumer, "*"}] > 0 || (key.op == "*" && hasTraffic[key.consumer]) {
				continue
			}
			name := svcNameByID[key.consumer]
			add(domain.DriftFinding{
				Kind: domain.DriftStaleDependency, Severity: domain.SeverityInfo,
				ServiceID: svc.ID, ServiceName: svc.Name, ConsumerServiceID: key.consumer, ConsumerName: name,
				OperationKey: key.op,
				Message:      fmt.Sprintf("%s declared %s on %s but has no observed calls since %s", name, key.op, svc.Name, cutoff.Format(time.RFC3339)),
			})
		}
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
func MatchContractRoute(observed string, contracted map[string]domain.Operation) (string, bool) {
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
