package topology

import (
	"context"
	"fmt"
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
	var services []domain.Service
	if serviceID != "" {
		s, err := a.store.GetService(ctx, serviceID)
		if err != nil {
			return nil, err
		}
		services = []domain.Service{*s}
	} else {
		var err error
		services, err = a.store.ListServices(ctx, store.ServiceFilter{Limit: 1000})
		if err != nil {
			return nil, err
		}
	}

	allSvcs, _ := a.store.ListServices(ctx, store.ServiceFilter{Limit: 1000})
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
		opGuarantees := map[string]*domain.ServiceGuarantees{}
		for _, iface := range ifaces {
			if iface.ActiveContractID == "" {
				continue
			}
			c, err := a.store.GetContract(ctx, iface.ActiveContractID)
			if err != nil {
				continue
			}
			for _, op := range c.Operations {
				contractOps[op.Key] = op
				if c.Guarantees != nil {
					opGuarantees[op.Key] = c.Guarantees
				}
			}
		}

		// 1. Shadow operations & SLO breaches
		observedKeys := map[string]domain.ObservedOperation{}
		for _, obs := range obsOps {
			matchedKey := matchContractOp(obs.OperationKey, contractOps)
			if matchedKey == "" {
				if len(contractOps) > 0 {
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
				observedKeys[matchedKey] = obs
				if g := opGuarantees[matchedKey]; g != nil {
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

		// 2. Zombie operations (only flag when the service actually emits OTLP telemetry)
		if len(obsOps) > 0 {
			for opKey := range contractOps {
				obs, seen := observedKeys[opKey]
				if !seen || now.Sub(obs.LastSeenAt) > a.zombieWindow {
					add(domain.DriftFinding{
						Kind:         domain.DriftZombieOperation,
						Severity:     domain.SeverityInfo,
						ServiceID:    svc.ID,
						ServiceName:  svc.Name,
						OperationKey: opKey,
						Message:      fmt.Sprintf("Zombie operation %q on %s has zero observed traffic in the last %d days (candidate for safe removal)", opKey, svc.Name, int(a.zombieWindow.Hours()/24)),
					})
				}
			}
		}

		// 3. Undeclared consumers & stale declared dependencies
		deps, err := a.store.ListDependencies(ctx, "", svc.ID)
		if err != nil {
			return nil, err
		}
		declaredConsumers := map[string]domain.ServiceDependency{}
		otlpConsumers := map[string]domain.ServiceDependency{}
		for _, d := range deps {
			if d.Status == domain.DepRejected {
				continue
			}
			switch d.Source {
			case domain.SourceDeclared:
				declaredConsumers[d.ConsumerServiceID] = d
			case domain.SourceOTLP:
				existing := otlpConsumers[d.ConsumerServiceID]
				existing.ConsumerServiceID = d.ConsumerServiceID
				existing.CallCount += d.CallCount
				if d.LastSeenAt.After(existing.LastSeenAt) {
					existing.LastSeenAt = d.LastSeenAt
				}
				otlpConsumers[d.ConsumerServiceID] = existing
			}
		}

		for consumerID, obsDep := range otlpConsumers {
			if _, declared := declaredConsumers[consumerID]; !declared {
				cName := svcNameByID[consumerID]
				add(domain.DriftFinding{
					Kind:              domain.DriftUndeclaredConsumer,
					Severity:          domain.SeverityWarning,
					ServiceID:         svc.ID,
					ServiceName:       svc.Name,
					ConsumerServiceID: consumerID,
					ConsumerName:      cName,
					ObservedCalls:     obsDep.CallCount,
					Message:           fmt.Sprintf("Undeclared consumer %q called %q %d time(s) in live traffic", cName, svc.Name, obsDep.CallCount),
				})
			}
		}

		if len(otlpConsumers) > 0 {
			for consumerID := range declaredConsumers {
				if _, seen := otlpConsumers[consumerID]; !seen {
					cName := svcNameByID[consumerID]
					add(domain.DriftFinding{
						Kind:              domain.DriftStaleDependency,
						Severity:          domain.SeverityInfo,
						ServiceID:         svc.ID,
						ServiceName:       svc.Name,
						ConsumerServiceID: consumerID,
						ConsumerName:      cName,
						Message:           fmt.Sprintf("Declared consumer %q has zero observed calls to %q", cName, svc.Name),
					})
				}
			}
		}
	}

	return report, nil
}

// matchContractOp checks exact match first, then OpenAPI template match (e.g. "GET /orders/42" -> "GET /orders/{id}").
func matchContractOp(observed string, contracted map[string]domain.Operation) string {
	if _, ok := contracted[observed]; ok {
		return observed
	}
	obsParts := strings.SplitN(observed, " ", 2)
	if len(obsParts) != 2 {
		return ""
	}
	obsMethod, obsPath := obsParts[0], strings.Trim(obsParts[1], "/")
	obsSegs := strings.Split(obsPath, "/")
	for key := range contracted {
		cParts := strings.SplitN(key, " ", 2)
		if len(cParts) != 2 || cParts[0] != obsMethod {
			continue
		}
		cSegs := strings.Split(strings.Trim(cParts[1], "/"), "/")
		if len(cSegs) != len(obsSegs) {
			continue
		}
		match := true
		for i := range cSegs {
			if strings.HasPrefix(cSegs[i], "{") && strings.HasSuffix(cSegs[i], "}") {
				continue
			}
			if cSegs[i] != obsSegs[i] {
				match = false
				break
			}
		}
		if match {
			return key
		}
	}
	return ""
}
