package coordinator

import (
	"context"
	"errors"
	"slices"
	"sort"
	"strings"

	"github.com/ashita-ai/tessera/internal/domain"
	"github.com/ashita-ai/tessera/internal/topology"
)

type consumerEvidence struct {
	breaking        *BreakingCoverage
	release         ReleaseEvidence
	known           map[operationScope]bool
	hasDependencies bool
	hasTraffic      bool
	gaps            []string
}

type breakingChange struct {
	interfaceID string
	name        string
	operation   string
	change      *domain.DiffChange
}

func (c *Coordinator) unknownCallers(breaking bool, evidence consumerEvidence) bool {
	return breaking && !evidence.hasDependencies && (evidence.hasTraffic || !c.allowZeroTrafficAutoPass)
}

// computeAffectedServices cross-references breaking changes against downstream dependencies
// (both declared and OTLP-observed) and filters out consumers unaffected by field-level usage.
func (c *Coordinator) computeAffectedServices(ctx context.Context, producerServiceID string, changes []domain.InterfaceChange, baselines map[string]*domain.Contract, proposed proposedOperations) ([]domain.AffectedService, consumerEvidence, error) {
	var evidence consumerEvidence
	// Keep the interface on every change. Operation names alone are not
	// unique across a service's public and internal interfaces.
	brokenOps := map[string][]breakingChange{}
	var all []breakingChange
	for _, iface := range changes {
		for i := range iface.Diff.Changes {
			ch := &iface.Diff.Changes[i]
			if ch.Severity != domain.SeverityBreaking {
				continue
			}
			operations := ch.AffectedOperations
			if ch.Operation != "" || len(operations) == 0 {
				// An empty key represents an interface-wide or unknown impact.
				operations = []string{ch.Operation}
			}
			for _, op := range operations {
				item := breakingChange{iface.InterfaceID, iface.InterfaceName, op, ch}
				brokenOps[op] = append(brokenOps[op], item)
				all = append(all, item)
			}
		}
	}
	if len(all) == 0 && len(changedInterfaces(changes)) == 0 {
		return []domain.AffectedService{}, evidence, nil
	}
	deps, err := c.store.ListDependencies(ctx, "", producerServiceID)
	if err != nil {
		return nil, evidence, err
	}
	changed := indexChanges(changes)
	requirements := reviewRequirements(deps, changed)
	builder := newEvidenceBuilder(deps)

	// Traces can precede publication. A concrete path may match a literal
	// on another interface more closely than a broken template. Also scope
	// interface-wide breaks (e.g. SLO or protobuf wire changes) to callers
	// of that interface when the operation identifies it unambiguously.
	activeOps := newActiveOperations()
	ifaces, err := c.store.ListInterfacesByService(ctx, producerServiceID)
	if err != nil {
		return nil, evidence, err
	}
	for _, iface := range ifaces {
		// Replay a publication against the exact contract which consumers
		// depended on. The replacement may have removed their route or field.
		if before, ok := baselines[iface.ID]; ok {
			if before != nil {
				activeOps.addContract(iface.ID, before)
			}
			continue
		}
		if iface.ActiveContractID == "" {
			continue
		}
		active, err := c.store.GetContract(ctx, iface.ActiveContractID)
		if err != nil {
			return nil, evidence, err
		}
		activeOps.addContract(iface.ID, active)
	}
	builder.added = proposed.additions(activeOps)
	deps = reconcileDependencies(deps, activeOps)
	observed, err := c.store.ListObservedOperations(ctx, producerServiceID)
	if err != nil {
		return nil, evidence, err
	}
	evidence = analyzeCoverage(deps, observed, brokenOps, activeOps)
	builder.observe(observed, activeOps, changed, evidence.known)
	type consumerAgg struct {
		ops     map[string]bool
		sources map[string]bool
		calls   int64
		reasons map[string]bool
		steps   map[domain.MigrationStep]stepEvidence
	}
	aggs := map[string]*consumerAgg{}
	aggregate := func(id string) *consumerAgg {
		agg := aggs[id]
		if agg == nil {
			agg = &consumerAgg{ops: map[string]bool{}, sources: map[string]bool{}, reasons: map[string]bool{}, steps: make(map[domain.MigrationStep]stepEvidence)}
			aggs[id] = agg
		}
		return agg
	}
	for id, rules := range requirements {
		agg := aggregate(id)
		agg.sources[string(domain.SourceDeclared)] = true
		for _, req := range rules {
			agg.ops[req.Operation] = true
			step := requirementStep(req)
			agg.steps[step] = stepEvidence{specific: true}
			agg.reasons[req.InterfaceName+" · "+step.Message] = true
		}
	}
	// A dependency can match several routes, each with its own migration
	// steps. It still represents just one set of calls.
	counted := make(map[string]bool)
	for _, dep := range deps {
		if dep.Status == domain.DepRejected {
			continue
		}
		builder.consider(dep, changed, activeOps)
		candidates := all
		if dep.OperationKey != "*" {
			candidates = slices.Concat(brokenOps[dep.OperationKey], brokenOps[""])
		}
		var agg *consumerAgg
		// Count evidence for a protected operation even when the schema
		// diff is compatible. Avoid guessing across shared operation keys.
		for _, req := range requirements[dep.ConsumerServiceID] {
			if dep.InterfaceID == req.InterfaceID && dep.OperationKey == req.Operation {
				agg = aggregate(dep.ConsumerServiceID)
				row := builder.dependency(dep, req.InterfaceID, req.InterfaceName, req.Operation)
				row.Disposition = "release_condition"
				row.ConditionID = req.ID
				step := requirementStep(req)
				info := agg.steps[step]
				if dep.Source == domain.SourceStatic && dep.CallSite != "" && (info.site == "" || dep.CallSite < info.site) {
					info.site = dep.CallSite
					agg.steps[step] = info
				}
				break
			}
		}
		for _, candidate := range candidates {
			if dep.InterfaceID != "" && dep.InterfaceID != candidate.interfaceID {
				continue
			}
			op := candidate.operation
			if op == "" {
				op = dep.OperationKey
				if activeOps.contains("", op) && !activeOps.contains(candidate.interfaceID, op) {
					continue
				}
			}
			ch := candidate.change
			// A wildcard relationship or a shared key may have a different
			// response on each operation and interface. Only filter against
			// the actual baseline that would be broken.
			excluded := activeOps.excludes(operationScope{candidate.interfaceID, op}, ch, dep.UsedFields)
			// Only record operation keys from the contract. Unmatched
			// telemetry may contain a concrete URL, even on a scoped link.
			key := op
			if candidate.operation == "" && !activeOps.contains(candidate.interfaceID, op) {
				key = ""
			}
			builder.dependency(dep, candidate.interfaceID, candidate.name, key).track(ch, excluded)
			if excluded {
				continue
			}
			if agg == nil {
				agg = aggregate(dep.ConsumerServiceID)
			}
			// A service-wide change can require review for an observed
			// path absent from the catalog. Bind the step to the evidence
			// identity without ever persisting the path as an operation.
			unresolved := ""
			if key == "" && dep.Source == domain.SourceOTLP {
				unresolved = dep.ID
				op = "*"
			}
			agg.ops[op] = true
			step := domain.MigrationStep{
				UnresolvedDependencyID: unresolved,
				InterfaceName:          candidate.name, Operation: op, Code: ch.Code, Path: ch.Path,
				FieldPath: ch.FieldPath, Message: ch.Message, Action: consumerAction(ch),
			}
			evidence := agg.steps[step]
			evidence.specific = evidence.specific || (unresolved == "" && identifiesOperation(dep))
			if dep.Source == domain.SourceStatic && dep.OperationKey != "*" && dep.CallSite != "" && (evidence.site == "" || dep.CallSite < evidence.site) {
				evidence.site = dep.CallSite
			}
			agg.steps[step] = evidence
			agg.reasons[candidate.name+" · "+ch.Message] = true
		}
		if agg != nil {
			agg.sources[string(dep.Source)] = true
			if dep.Source == domain.SourceOTLP && identifiesOperation(dep) && dep.CallCount > 0 && !counted[dep.ID] {
				agg.calls += dep.CallCount
				counted[dep.ID] = true
			}
		}
	}

	out := make([]domain.AffectedService, 0, len(aggs))
	for consumerID, agg := range aggs {
		cSvc, err := c.store.GetService(ctx, consumerID)
		if errors.Is(err, domain.ErrNotFound) {
			continue
		}
		if err != nil {
			return nil, evidence, err
		}
		ops := mapKeys(agg.ops)
		sources := mapKeys(agg.sources)
		out = append(out, domain.AffectedService{
			Requirements:       requirements[consumerID],
			ServiceID:          cSvc.ID,
			ServiceName:        cSvc.Name,
			OwnerTeamID:        cSvc.OwnerTeamID,
			OwnerTeamName:      cSvc.OwnerTeamName,
			AffectedOperations: ops,
			ObservedCalls:      agg.calls,
			DependencySources:  sources,
			Blocking:           true,
			MigrationSteps:     sortedSteps(agg.steps),
			Reason:             strings.Join(mapKeys(agg.reasons), " "),
		})
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].ObservedCalls != out[j].ObservedCalls {
			return out[i].ObservedCalls > out[j].ObservedCalls
		}
		if out[i].ServiceName == out[j].ServiceName {
			return out[i].ServiceID < out[j].ServiceID
		}
		return out[i].ServiceName < out[j].ServiceName
	})
	evidence.release = builder.finish(deps)
	evidence.breaking = breakingCoverage(all, evidence.release)
	return out, evidence, nil
}

// A declaration of "*" covers every operation in scope. Discovery and
// telemetry use "*" to represent a service link with no operation identity.
func identifiesOperation(dep domain.ServiceDependency) bool {
	return dep.Source == domain.SourceDeclared || dep.OperationKey != "*"
}

// A known dependency on one route cannot account for anonymous server
// spans on another. Compare normalized operations before field filtering:
// callers with explicit projections are still evidence for their operation.
func analyzeCoverage(deps []domain.ServiceDependency, observed []domain.ObservedOperation, broken map[string][]breakingChange, active *activeOperations) consumerEvidence {
	var evidence consumerEvidence
	known := make(map[operationScope]bool, len(deps))
	for _, dep := range deps {
		if dep.Status == domain.DepRejected {
			continue
		}
		if dep.Source == domain.SourceOTLP && dep.CallCount > 0 {
			evidence.hasTraffic = true
		}
		// A retired route or a mismatched interface cannot provide
		// coverage, even if a scanner or a trace once saw the operation.
		if !active.contains(dep.InterfaceID, dep.OperationKey) || dep.Status == domain.DepStale {
			continue
		}
		// A live service relationship can justify a usage check without
		// explaining anonymous observations of any specific route.
		evidence.hasDependencies = true
		if identifiesOperation(dep) {
			known[operationScope{dep.InterfaceID, dep.OperationKey}] = true
		}
	}
	gaps := map[string]bool{}
	for _, obs := range observed {
		if obs.CallCount <= 0 {
			continue
		}
		evidence.hasTraffic = true
		for _, op := range candidateOperations(obs.OperationKey, active.routes) {
			if known[operationScope{"", "*"}] || known[operationScope{"", op}] {
				continue
			}
			for _, scope := range []string{op, ""} {
				for _, change := range broken[scope] {
					id := change.interfaceID
					if scope == "" && !active.contains(id, op) {
						continue
					}
					if !known[operationScope{id, op}] && !known[operationScope{id, "*"}] {
						gaps[op] = true
						break
					}
				}
			}
		}
	}
	evidence.known = known
	evidence.gaps = mapKeys(gaps)
	return evidence
}

// Keep unmatched operations as evidence, including observations made
// before a producer published its first contract.
func candidateOperations(key string, routes map[string]domain.Operation) []string {
	if matches := topology.MatchContractRoutes(key, routes); len(matches) > 0 {
		return matches
	}
	return []string{key}
}

// Attach explicit projections to matching telemetry. The static scanner can
// infer a service relationship but cannot overrule a declaration of its scope.
// Keep observed operations that nobody declared, including unknown fields.
func reconcileDependencies(deps []domain.ServiceDependency, active *activeOperations) []domain.ServiceDependency {
	type key struct{ consumer, iface, op string }
	declared := map[key]domain.ServiceDependency{}
	hasDeclarations := map[string]bool{}
	unresolved := map[string]bool{}
	for i := range deps {
		d := &deps[i]
		if d.Source != domain.SourceDeclared {
			continue
		}
		if d.InterfaceID == "" && d.OperationKey != "*" {
			d.InterfaceID = active.uniqueOwner[d.OperationKey]
		}
		if d.Status == domain.DepActive {
			if !active.validDeclaration(*d) {
				unresolved[d.ConsumerServiceID] = true
				continue
			}
			// An explicit interface resolves a shared key for this declaration,
			// but cannot narrow an unscoped service link on another interface.
			if d.InterfaceID != "" && d.OperationKey != "*" && active.uniqueOwner[d.OperationKey] == "" {
				unresolved[d.ConsumerServiceID] = true
			}
			declared[key{d.ConsumerServiceID, d.InterfaceID, d.OperationKey}] = *d
			hasDeclarations[d.ConsumerServiceID] = true
		}
	}
	out := make([]domain.ServiceDependency, 0, len(deps))
	for _, d := range deps {
		if d.Source == domain.SourceStatic && d.OperationKey == "*" && d.InterfaceID == "" && hasDeclarations[d.ConsumerServiceID] && !unresolved[d.ConsumerServiceID] {
			continue
		}
		if d.Source != domain.SourceOTLP && d.Source != domain.SourceStatic {
			out = append(out, d)
			continue
		}
		// Resolve the interface and projection independently for each
		// possible route. A declaration on one must not narrow a sibling.
		for _, op := range candidateOperations(d.OperationKey, active.routesFor(d.InterfaceID)) {
			match := d
			match.OperationKey = op
			if match.InterfaceID == "" && op != "*" {
				match.InterfaceID = active.uniqueOwner[op]
			}
			if len(match.UsedFields) == 0 {
				// Resolve exact operations before wildcards, preferring
				// the specific interface. An unscoped observation cannot
				// inherit a sibling's projection for a shared operation.
				for _, candidate := range [...]key{
					{d.ConsumerServiceID, match.InterfaceID, op},
					{d.ConsumerServiceID, "", op},
					{d.ConsumerServiceID, match.InterfaceID, "*"},
					{d.ConsumerServiceID, "", "*"},
				} {
					if projection, ok := declared[candidate]; ok {
						match.UsedFields = projection.UsedFields
						match.DeclarationID = projection.ID
						break
					}
				}
			}
			out = append(out, match)
		}
	}
	return out
}

// Only a response projection can be ruled out by a consumer field list.
// A removed GraphQL root is the entire operation, even when it has a FieldPath.
func touchesFields(ch *domain.DiffChange, fields []string) bool {
	if len(fields) == 0 || ch.Direction != "response" || ch.FieldPath == "" || (ch.Operation != "" && ch.Operation == ch.Path) {
		return true
	}
	fp := normalizeField(ch.FieldPath)
	if ch.Code == "RESPONSE_CLOSED_FIELD_ADDED" {
		// No current projection can name a previously forbidden field.
		// A strict decoder for its enclosing object can reject the payload.
		parent := strings.LastIndexByte(fp, '.')
		if parent < 0 {
			return true
		}
		fp = fp[:parent]
	}
	for _, field := range fields {
		u := normalizeField(field)
		if u == "" || fp == "" || fieldPathsOverlap(u, fp, ch.ExcludedKeys) {
			return true
		}
	}
	return false
}

// Parent selections cover their children. A dictionary wildcard covers
// exactly one key at that depth (labels.*.id includes labels.us.id).
func fieldPathsOverlap(a, b string, excluded map[int][]string) bool {
	for depth := 0; ; depth++ {
		left, restA, moreA := strings.Cut(a, ".")
		right, restB, moreB := strings.Cut(b, ".")
		// JSON property names are case-sensitive. Only an exact name can
		// rule out a match, even though projections normally fold case.
		if right == "*" && left != "*" {
			if _, found := slices.BinarySearch(excluded[depth], left); found {
				return false
			}
		}
		if !strings.EqualFold(left, right) && left != "*" && right != "*" {
			return false
		}
		if !moreA || !moreB {
			return true
		}
		a, b = restA, restB
	}
}

func normalizeField(path string) string {
	return strings.TrimPrefix(strings.ReplaceAll(strings.TrimSpace(path), "[]", ""), ".")
}

func mapKeys(m map[string]bool) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}
