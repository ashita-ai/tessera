package discovery

import (
	"cmp"
	"context"
	"errors"
	"io/fs"
	"path/filepath"
	"slices"
	"strings"

	"github.com/ashita-ai/tessera/internal/domain"
	"github.com/ashita-ai/tessera/internal/store"
)

const relinkOriginPrefix = "relink:"

// RelinkReport summarizes a store-wide cross-repo relinking pass.
type RelinkReport struct {
	OriginsProcessed     int `json:"origins_processed"`
	CrossRepoEdgesLinked int `json:"cross_repo_edges_linked"`
	ServicesIndexed      int `json:"services_indexed"`
}

type relinkProducer struct {
	service     domain.Service
	routes      map[string]domain.Operation
	routeIfaces map[string]string
	basePaths   []string
	hosts       map[string]bool
}

func (p *relinkProducer) matchesHost(host string) bool {
	if p == nil || host == "" {
		return false
	}
	h := strings.ToLower(strings.TrimSuffix(strings.TrimSpace(host), "."))
	if h == "" {
		return false
	}
	if p.hosts[h] {
		return true
	}
	if name, ns := kubeDNSParts(h); name != "" && ns != "" && p.hosts[name] {
		return true
	}
	return false
}

type relinkGRPCEntry struct {
	serviceID    string
	interfaceID  string
	operationKey string
	method       string
}

type relinkTopicProducer struct {
	serviceID string
	opKey     string
	tier      int
}

type relinkWorkflowProducer struct {
	serviceID string
	queue     string
	opKey     string
}

// RelinkStore resolves persisted outbound calls against all active services,
// contracts, runtime exposed routes, and endpoints in st, writing cross-service
// static dependencies per source origin under "relink:<origin>" and pruning
// stale relink origins whose source calls were removed.
func RelinkStore(ctx context.Context, st store.Store) (*RelinkReport, error) {
	services, err := listAllActiveServices(ctx, st)
	if err != nil {
		return nil, err
	}
	svcByID := make(map[string]domain.Service, len(services))
	serviceIDs := make([]string, 0, len(services))
	for _, s := range services {
		svcByID[s.ID] = s
		serviceIDs = append(serviceIDs, s.ID)
	}

	summaries, err := st.ActiveContractSummaries(ctx, serviceIDs)
	if err != nil {
		return nil, err
	}
	endpoints, err := st.ListServiceEndpoints(ctx)
	if err != nil {
		return nil, err
	}
	calls, err := st.ListOutboundCalls(ctx)
	if err != nil {
		return nil, err
	}
	allDeps, err := st.ListAllDependencies(ctx)
	if err != nil {
		return nil, err
	}
	directStatic, err := st.ListDirectStaticDependencyKeys(ctx)
	if err != nil {
		return nil, err
	}
	existingRelinkOrigins, err := st.ListDiscoveryOrigins(ctx, relinkOriginPrefix)
	if err != nil {
		return nil, err
	}

	declaredDeps := map[string]map[string]bool{}
	for _, d := range allDeps {
		if d.Source != domain.SourceDeclared || d.Status == domain.DepRejected {
			continue
		}
		if declaredDeps[d.ConsumerServiceID] == nil {
			declaredDeps[d.ConsumerServiceID] = map[string]bool{}
		}
		declaredDeps[d.ConsumerServiceID][d.ProducerServiceID] = true
	}

	endpointsBySvc := map[string][]domain.ServiceEndpoint{}
	for _, ep := range endpoints {
		endpointsBySvc[ep.ServiceID] = append(endpointsBySvc[ep.ServiceID], ep)
	}

	retractedHosts, err := retractMisattributedClientSnapshots(ctx, st, services, summaries, endpointsBySvc, calls)
	if err != nil {
		return nil, err
	}

	producers := make([]*relinkProducer, 0, len(services))
	producerByID := make(map[string]*relinkProducer, len(services))
	grpcByFull := map[string][]relinkGRPCEntry{}
	grpcByShort := map[string][]relinkGRPCEntry{}
	topicByHost := map[string][]relinkTopicProducer{}
	topicByName := map[string][]relinkTopicProducer{}
	declaredTopicByName := map[string][]relinkTopicProducer{}
	topicByEnv := map[string][]relinkTopicProducer{}
	workflowByOp := map[string][]relinkWorkflowProducer{}

	for _, svc := range services {
		if svc.Kind != "" && svc.Kind != domain.NodeService {
			continue
		}
		hosts := map[string]bool{strings.ToLower(svc.Name): true}
		if svc.OTelServiceName != "" {
			hosts[strings.ToLower(svc.OTelServiceName)] = true
		}
		var basePaths []string
		for _, ep := range endpointsBySvc[svc.ID] {
			switch ep.Source {
			case "topic", "queue":
				broker, name, ok := strings.Cut(strings.TrimSpace(ep.Host), ":")
				if !ok || broker == "" || name == "" {
					continue
				}
				opKey := "TOPIC " + name
				if ep.Source == "queue" {
					opKey = "QUEUE " + name
				}
				tier := 1
				if strings.HasPrefix(name, "$") {
					tier = 2
				}
				entry := relinkTopicProducer{serviceID: svc.ID, opKey: opKey, tier: tier}
				hk := ep.Source + "\x00" + strings.ToLower(strings.TrimSpace(ep.Host))
				topicByHost[hk] = append(topicByHost[hk], entry)
				nk := ep.Source + "\x00" + strings.ToLower(name)
				topicByName[nk] = append(topicByName[nk], entry)
				if strings.EqualFold(broker, "declared") {
					declaredTopicByName[nk] = append(declaredTopicByName[nk], entry)
				}
				if envVar := strings.ToUpper(strings.TrimSpace(ep.BasePath)); envVar != "" && !isGenericQueueEnvVar(envVar) {
					ek := ep.Source + "\x00" + strings.ToLower(broker) + "\x00" + envVar
					topicByEnv[ek] = append(topicByEnv[ek], entry)
				}
				continue
			case "workflow":
				engine, queue, ok := strings.Cut(strings.TrimSpace(ep.Host), ":")
				opKey := strings.TrimSpace(ep.BasePath)
				if !ok || engine == "" || opKey == "" {
					continue
				}
				wk := strings.ToLower(engine) + "\x00" + opKey
				workflowByOp[wk] = append(workflowByOp[wk], relinkWorkflowProducer{
					serviceID: svc.ID,
					queue:     queue,
					opKey:     opKey,
				})
				continue
			}
			if h := strings.ToLower(strings.TrimSuffix(strings.TrimSpace(ep.Host), ".")); h != "" {
				if ep.Source == "openapi" && retractedHosts[svc.ID][h] {
					continue
				}
				hosts[h] = true
			}
			if bp := cleanServerBasePath(ep.BasePath); bp != "" && !slices.Contains(basePaths, bp) {
				basePaths = append(basePaths, bp)
			}
		}
		slices.Sort(basePaths)

		prod := &relinkProducer{
			service:     svc,
			routes:      map[string]domain.Operation{},
			routeIfaces: map[string]string{},
			basePaths:   basePaths,
			hosts:       hosts,
		}
		declaredShapes := map[string]bool{}
		ambiguousRouteIface := map[string]bool{}

		for _, summary := range summaries[svc.ID] {
			switch summary.Protocol {
			case domain.ProtocolOpenAPI:
				for _, opKey := range summary.OperationKeys {
					if opKey == "" {
						continue
					}
					declaredShapes[routeShape(opKey)] = true
					if method, p, ok := strings.Cut(opKey, " "); ok {
						for _, bp := range basePaths {
							declaredShapes[routeShape(method+" "+normalizeRoutePath(bp+p))] = true
						}
					}
					prod.routes[opKey] = domain.Operation{Key: opKey}
					if prev, exists := prod.routeIfaces[opKey]; exists && prev != summary.InterfaceID {
						ambiguousRouteIface[opKey] = true
						prod.routeIfaces[opKey] = ""
					} else if !ambiguousRouteIface[opKey] {
						prod.routeIfaces[opKey] = summary.InterfaceID
					}
				}
			case domain.ProtocolGRPC:
				for _, opKey := range summary.OperationKeys {
					full, method, ok := strings.Cut(opKey, "/")
					if !ok || method == "" {
						continue
					}
					shortSvc := full[strings.LastIndexByte(full, '.')+1:]
					entry := relinkGRPCEntry{
						serviceID:    svc.ID,
						interfaceID:  summary.InterfaceID,
						operationKey: opKey,
						method:       method,
					}
					fullKey := strings.ToLower(opKey)
					grpcByFull[fullKey] = append(grpcByFull[fullKey], entry)
					shortKey := strings.ToLower(shortSvc + "/" + method)
					grpcByShort[shortKey] = append(grpcByShort[shortKey], entry)
				}
			}
		}
		if svc.RuntimeNeeds != nil {
			for _, route := range svc.RuntimeNeeds.ExposedRoutes {
				if !isHTTPKey(route) {
					continue
				}
				if !declaredShapes[routeShape(route)] {
					prod.routes[route] = domain.Operation{Key: route}
				}
			}
		}

		producers = append(producers, prod)
		producerByID[svc.ID] = prod
	}

	slices.SortFunc(producers, func(a, b *relinkProducer) int {
		return cmp.Or(cmp.Compare(a.service.Name, b.service.Name), cmp.Compare(a.service.ID, b.service.ID))
	})

	callsByOrigin := map[string][]domain.OutboundCall{}
	for _, call := range calls {
		if call.Origin == "" || strings.HasPrefix(call.Origin, relinkOriginPrefix) {
			continue
		}
		callsByOrigin[call.Origin] = append(callsByOrigin[call.Origin], call)
	}

	report := &RelinkReport{
		ServicesIndexed: len(producers),
	}
	processedOrigins := map[string]bool{}

	type svcPair struct{ consumerID, producerID string }
	directExactPairs := map[svcPair]bool{}
	for k := range directStatic {
		if k.OperationKey != "" && k.OperationKey != "*" {
			directExactPairs[svcPair{k.ConsumerServiceID, k.ProducerServiceID}] = true
		}
	}
	relinkedExactPairs := map[svcPair]bool{}
	depsByOrigin := make(map[string][]domain.ServiceDependency, len(callsByOrigin))
	originOrder := sortedKeys(callsByOrigin)

	for _, origin := range originOrder {
		originCalls := callsByOrigin[origin]
		type edgeKey struct {
			consumerID  string
			producerID  string
			interfaceID string
			opKey       string
		}
		edgeIndex := map[edgeKey]int{}
		var deps []domain.ServiceDependency
		addEdge := func(dep domain.ServiceDependency) {
			if dep.ConsumerServiceID == "" || dep.ProducerServiceID == "" || dep.ConsumerServiceID == dep.ProducerServiceID {
				return
			}
			if dep.OperationKey == "" {
				dep.OperationKey = "*"
			}
			if directStatic[store.StaticDependencyKey{
				ConsumerServiceID: dep.ConsumerServiceID,
				ProducerServiceID: dep.ProducerServiceID,
				OperationKey:      dep.OperationKey,
			}] {
				return
			}
			k := edgeKey{dep.ConsumerServiceID, dep.ProducerServiceID, dep.InterfaceID, dep.OperationKey}
			if idx, exists := edgeIndex[k]; exists {
				if deps[idx].CallSite == "" && dep.CallSite != "" {
					deps[idx].CallSite = dep.CallSite
				} else if dep.CallSite != "" && dep.CallSite < deps[idx].CallSite {
					deps[idx].CallSite = dep.CallSite
				}
				if dep.Confidence > deps[idx].Confidence {
					deps[idx].Confidence = dep.Confidence
				}
				return
			}
			edgeIndex[k] = len(deps)
			deps = append(deps, dep)
			if dep.OperationKey != "*" {
				relinkedExactPairs[svcPair{dep.ConsumerServiceID, dep.ProducerServiceID}] = true
			}
		}

		for _, call := range originCalls {
			consumerSvc, ok := svcByID[call.ConsumerServiceID]
			if !ok {
				continue
			}
			site := validRelinkCallSite(call.CallSite)

			switch call.Protocol {
			case "http":
				winner, opKey, ifaceID := matchRelinkHTTP(consumerSvc, call, producers, producerByID, declaredDeps[consumerSvc.ID])
				if winner != nil && opKey != "" {
					addEdge(domain.ServiceDependency{
						ConsumerServiceID: consumerSvc.ID,
						ProducerServiceID: winner.service.ID,
						InterfaceID:       ifaceID,
						OperationKey:      opKey,
						Source:            domain.SourceStatic,
						Status:            domain.DepActive,
						CallSite:          site,
						Confidence:        0.85,
					})
				}
			case "grpc":
				winnerID, opKey, ifaceID := matchRelinkGRPC(consumerSvc.ID, call, grpcByFull, grpcByShort, producerByID)
				if winnerID != "" && opKey != "" {
					addEdge(domain.ServiceDependency{
						ConsumerServiceID: consumerSvc.ID,
						ProducerServiceID: winnerID,
						InterfaceID:       ifaceID,
						OperationKey:      opKey,
						Source:            domain.SourceStatic,
						Status:            domain.DepActive,
						CallSite:          site,
						Confidence:        0.85,
					})
				}
			case "host":
				if call.TargetHost == "" {
					continue
				}
				var matched *relinkProducer
				ambiguous := false
				for _, prod := range producers {
					if prod.service.ID == consumerSvc.ID {
						continue
					}
					if prod.matchesHost(call.TargetHost) {
						if matched != nil {
							ambiguous = true
							break
						}
						matched = prod
					}
				}
				if matched != nil && !ambiguous {
					addEdge(domain.ServiceDependency{
						ConsumerServiceID: consumerSvc.ID,
						ProducerServiceID: matched.service.ID,
						OperationKey:      "*",
						Source:            domain.SourceStatic,
						Status:            domain.DepActive,
						CallSite:          site,
						Confidence:        0.80,
					})
				}
			case "env":
				if call.TargetHost != "" {
					var matched *relinkProducer
					ambiguous := false
					for _, prod := range producers {
						if prod.service.ID == consumerSvc.ID {
							continue
						}
						if prod.matchesHost(call.TargetHost) {
							if matched != nil {
								ambiguous = true
								break
							}
							matched = prod
						}
					}
					if matched != nil && !ambiguous {
						addEdge(domain.ServiceDependency{
							ConsumerServiceID: consumerSvc.ID,
							ProducerServiceID: matched.service.ID,
							OperationKey:      "*",
							Source:            domain.SourceStatic,
							Status:            domain.DepActive,
							CallSite:          site,
							Confidence:        0.85,
						})
					}
					continue
				}
				for _, prod := range relinkEnvServices(call.TargetEnv, producers) {
					if prod.service.ID == consumerSvc.ID {
						continue
					}
					if isFrontendServiceName(prod.service.Name, prod.service.RepoPath) && strings.HasSuffix(strings.ToUpper(call.TargetEnv), "FRONTEND_URL") {
						continue
					}
					addEdge(domain.ServiceDependency{
						ConsumerServiceID: consumerSvc.ID,
						ProducerServiceID: prod.service.ID,
						OperationKey:      "*",
						Source:            domain.SourceStatic,
						Status:            domain.DepActive,
						CallSite:          site,
						Confidence:        0.80,
					})
				}
			case "topic", "queue":
				broker, name, _ := strings.Cut(strings.TrimSpace(call.TargetHost), ":")
				hk := call.Protocol + "\x00" + strings.ToLower(strings.TrimSpace(call.TargetHost))
				nk := call.Protocol + "\x00" + strings.ToLower(name)
				var candidates []relinkTopicProducer
				if strings.EqualFold(broker, "declared") {
					candidates = topicByName[nk]
				} else {
					candidates = append(candidates, topicByHost[hk]...)
					candidates = append(candidates, declaredTopicByName[nk]...)
				}
				matchedByEnv := false
				if len(candidates) == 0 {
					envVar := strings.ToUpper(strings.TrimSpace(call.TargetEnv))
					if broker != "" && envVar != "" && !isGenericQueueEnvVar(envVar) {
						ek := call.Protocol + "\x00" + strings.ToLower(broker) + "\x00" + envVar
						candidates = topicByEnv[ek]
						matchedByEnv = len(candidates) > 0
					}
				}
				if len(candidates) == 0 {
					continue
				}
				bySvc := map[string]relinkTopicProducer{}
				for _, prod := range candidates {
					if prod.serviceID == consumerSvc.ID {
						continue
					}
					prev, exists := bySvc[prod.serviceID]
					if !exists || prod.tier < prev.tier {
						bySvc[prod.serviceID] = prod
					}
				}
				if len(bySvc) == 0 || len(bySvc) > maxQueueFanOut {
					continue
				}
				callTier := 1
				if strings.Contains(call.TargetHost, ":$") {
					callTier = 2
				}
				for _, prodID := range sortedKeys(bySvc) {
					prod := bySvc[prodID]
					opKey := call.OperationKey
					if prod.tier == 1 && (callTier > 1 || opKey == "") {
						opKey = prod.opKey
					}
					conf := 0.90
					if matchedByEnv || prod.tier > 1 || callTier > 1 {
						conf = 0.75
					}
					addEdge(domain.ServiceDependency{
						ConsumerServiceID: consumerSvc.ID,
						ProducerServiceID: prodID,
						OperationKey:      opKey,
						Source:            domain.SourceStatic,
						Status:            domain.DepActive,
						CallSite:          site,
						Confidence:        conf,
					})
				}
			case "workflow":
				engine, callQueue, ok := strings.Cut(strings.TrimSpace(call.TargetHost), ":")
				if !ok || engine == "" || call.OperationKey == "" {
					continue
				}
				wk := strings.ToLower(engine) + "\x00" + call.OperationKey
				candidates := workflowByOp[wk]
				if len(candidates) == 0 {
					continue
				}
				seenProd := map[string]bool{}
				for _, prod := range candidates {
					if prod.serviceID == consumerSvc.ID {
						continue
					}
					if callQueue != "" && prod.queue != "" && callQueue != prod.queue {
						continue
					}
					seenProd[prod.serviceID] = true
				}
				if len(seenProd) == 0 || len(seenProd) > maxWorkflowFanOut {
					continue
				}
				for _, prodID := range sortedKeys(seenProd) {
					addEdge(domain.ServiceDependency{
						ConsumerServiceID: consumerSvc.ID,
						ProducerServiceID: prodID,
						OperationKey:      call.OperationKey,
						Source:            domain.SourceStatic,
						Status:            domain.DepActive,
						CallSite:          site,
						Confidence:        0.90,
					})
				}
			}
		}

		depsByOrigin[origin] = deps
	}

	// Suppress redundant static wildcard "*" edges whenever exact operation edges
	// exist for the same (consumer, producer) pair.
	for _, origin := range originOrder {
		deps := depsByOrigin[origin]
		filtered := deps[:0]
		for _, dep := range deps {
			pair := svcPair{dep.ConsumerServiceID, dep.ProducerServiceID}
			if (dep.OperationKey == "" || dep.OperationKey == "*") &&
				(relinkedExactPairs[pair] || directExactPairs[pair]) {
				continue
			}
			filtered = append(filtered, dep)
		}
		deps = filtered

		slices.SortFunc(deps, func(a, b domain.ServiceDependency) int {
			return cmp.Or(
				cmp.Compare(a.ConsumerServiceID, b.ConsumerServiceID),
				cmp.Compare(a.ProducerServiceID, b.ProducerServiceID),
				cmp.Compare(a.InterfaceID, b.InterfaceID),
				cmp.Compare(a.OperationKey, b.OperationKey),
			)
		})

		relinkOrigin := relinkOriginPrefix + origin
		if err := st.ReplaceDiscovery(ctx, store.DiscoverySnapshot{
			Origin:       relinkOrigin,
			Dependencies: deps,
		}); err != nil {
			return nil, err
		}
		processedOrigins[relinkOrigin] = true
		report.OriginsProcessed++
		report.CrossRepoEdgesLinked += len(deps)
	}

	for _, staleOrigin := range existingRelinkOrigins {
		if processedOrigins[staleOrigin] {
			continue
		}
		if err := st.ReplaceDiscovery(ctx, store.DiscoverySnapshot{
			Origin: staleOrigin,
		}); err != nil {
			return nil, err
		}
		report.OriginsProcessed++
	}

	// Prune any previously persisted static "*" edges for (consumer, producer)
	// pairs that RelinkStore just linked with exact operation edges.
	for _, d := range allDeps {
		if d.Source != domain.SourceStatic || (d.OperationKey != "" && d.OperationKey != "*") {
			continue
		}
		if !relinkedExactPairs[svcPair{d.ConsumerServiceID, d.ProducerServiceID}] {
			continue
		}
		if err := st.DeleteDependency(ctx, d.ID); err != nil && !errors.Is(err, domain.ErrNotFound) {
			return nil, err
		}
	}

	return report, nil
}

type relinkOpenAPIIface struct {
	svc   domain.Service
	iface domain.ServiceInterface
	inv   specInventory
}

// retractMisattributedClientSnapshots retracts active OpenAPI interfaces on a
// consumer service B that were published before producer A was imported: when B
// has zero local handler evidence implementing any operation in the spec, A has
// real local route implementations matching the spec, and B makes outbound HTTP
// calls matching A's operations.
func retractMisattributedClientSnapshots(
	ctx context.Context,
	st store.Store,
	services []domain.Service,
	summaries map[string][]store.ActiveContractSummary,
	endpointsBySvc map[string][]domain.ServiceEndpoint,
	calls []domain.OutboundCall,
) (map[string]map[string]bool, error) {
	httpCallsByConsumer := map[string][]domain.OutboundCall{}
	for _, call := range calls {
		if call.Protocol == "http" && call.OperationKey != "" {
			httpCallsByConsumer[call.ConsumerServiceID] = append(httpCallsByConsumer[call.ConsumerServiceID], call)
		}
	}
	if len(httpCallsByConsumer) == 0 {
		return nil, nil
	}

	var candidates []relinkOpenAPIIface
	for _, svc := range services {
		if svc.Kind != "" && svc.Kind != domain.NodeService {
			continue
		}
		hasOpenAPI := false
		for _, s := range summaries[svc.ID] {
			if s.Protocol == domain.ProtocolOpenAPI {
				hasOpenAPI = true
				break
			}
		}
		if !hasOpenAPI {
			continue
		}
		ifaces, err := st.ListInterfacesByService(ctx, svc.ID)
		if err != nil {
			return nil, err
		}
		var exposedShapes map[string]bool
		var prodSig *codeSignals
		if svc.RuntimeNeeds != nil && len(svc.RuntimeNeeds.ExposedRoutes) > 0 {
			prodSig = newCodeSignals()
			exposedShapes = make(map[string]bool, len(svc.RuntimeNeeds.ExposedRoutes))
			for _, r := range svc.RuntimeNeeds.ExposedRoutes {
				prodSig.routes[r] = true
				exposedShapes[routeShape(r)] = true
			}
		}
		var svcBasePaths []string
		for _, ep := range endpointsBySvc[svc.ID] {
			if bp := cleanServerBasePath(ep.BasePath); bp != "" && !slices.Contains(svcBasePaths, bp) {
				svcBasePaths = append(svcBasePaths, bp)
			}
		}
		for _, iface := range ifaces {
			if iface.Protocol != domain.ProtocolOpenAPI || iface.ActiveContractID == "" {
				continue
			}
			contract, err := st.GetContract(ctx, iface.ActiveContractID)
			if err != nil || contract == nil || contract.RawSpec == "" {
				continue
			}
			inv := inventory(AutoDetectSpec{
				ServiceName: svc.Name,
				RelPath:     iface.Name,
				Protocol:    domain.ProtocolOpenAPI,
				Content:     contract.RawSpec,
			}, prodSig)
			for _, bp := range svcBasePaths {
				if !slices.Contains(inv.basePaths, bp) {
					inv.basePaths = append(inv.basePaths, bp)
				}
			}
			if len(inv.implemented) == 0 && len(exposedShapes) > 0 {
				for key := range inv.operations {
					if method, p, ok := strings.Cut(key, " "); ok {
						for _, bp := range inv.basePaths {
							if exposedShapes[routeShape(method+" "+normalizeRoutePath(bp+p))] {
								inv.implemented[key] = true
								break
							}
						}
					}
				}
			}
			if len(inv.operations) == 0 {
				continue
			}
			candidates = append(candidates, relinkOpenAPIIface{
				svc:   svc,
				iface: iface,
				inv:   inv,
			})
		}
	}
	if len(candidates) < 2 {
		return nil, nil
	}

	retractedHosts := map[string]map[string]bool{}
	retractedIfaces := map[string]bool{}
	for _, cand := range candidates {
		if len(cand.inv.implemented) > 0 {
			continue
		}
		consumerCalls := httpCallsByConsumer[cand.svc.ID]
		if len(consumerCalls) == 0 {
			continue
		}
		matchedProdID := ""
		ambiguous := false
		for _, other := range candidates {
			if other.svc.ID == cand.svc.ID || len(other.inv.implemented) == 0 {
				continue
			}
			if crossRepoSnapshotOverlap(cand.inv, other.inv) == 0 {
				continue
			}
			otherOps := make(map[string]domain.Operation, len(other.inv.operations))
			for k := range other.inv.operations {
				otherOps[k] = domain.Operation{Key: k}
			}
			called := false
			for _, call := range consumerCalls {
				if matchHTTPRouteWithBasePaths(call.OperationKey, otherOps, other.inv.basePaths) != "" {
					called = true
					break
				}
			}
			if !called {
				continue
			}
			if matchedProdID != "" && matchedProdID != other.svc.ID {
				ambiguous = true
				break
			}
			matchedProdID = other.svc.ID
		}
		if matchedProdID == "" || ambiguous {
			continue
		}
		if err := st.WithServiceTx(ctx, cand.svc.ID, func(tx store.Store) error {
			if err := tx.DeprecateActiveContracts(ctx, cand.iface.ID); err != nil {
				return err
			}
			updated := cand.iface
			updated.ActiveContractID = ""
			return tx.UpdateInterface(ctx, &updated)
		}); err != nil {
			return nil, err
		}
		retractedIfaces[cand.iface.ID] = true
		if len(cand.inv.hosts) > 0 {
			if retractedHosts[cand.svc.ID] == nil {
				retractedHosts[cand.svc.ID] = map[string]bool{}
			}
			for h := range cand.inv.hosts {
				retractedHosts[cand.svc.ID][h] = true
			}
		}
	}
	if len(retractedIfaces) > 0 {
		for svcID, list := range summaries {
			kept := list[:0]
			for _, s := range list {
				if !retractedIfaces[s.InterfaceID] {
					kept = append(kept, s)
				}
			}
			if len(kept) == 0 {
				delete(summaries, svcID)
			} else {
				summaries[svcID] = kept
			}
		}
	}
	return retractedHosts, nil
}

func listAllActiveServices(ctx context.Context, st store.Store) ([]domain.Service, error) {
	filter := store.ServiceFilter{Limit: 1000}
	var out []domain.Service
	for {
		page, err := st.ListServices(ctx, filter)
		if err != nil {
			return nil, err
		}
		out = append(out, page...)
		if len(page) < filter.Limit {
			return out, nil
		}
		filter.Offset += len(page)
	}
}

func matchRelinkHTTP(
	consumer domain.Service,
	call domain.OutboundCall,
	producers []*relinkProducer,
	producerByID map[string]*relinkProducer,
	declared map[string]bool,
) (*relinkProducer, string, string) {
	if call.OperationKey == "" {
		return nil, "", ""
	}
	// If the consumer itself exposes this route and the call has no host/env,
	// treat it as a self-call rather than guessing a peer.
	if call.TargetHost == "" && call.TargetEnv == "" {
		if self := producerByID[consumer.ID]; self != nil && len(self.routes) > 0 {
			if matchHTTPRouteWithBasePaths(call.OperationKey, self.routes, self.basePaths) != "" {
				return nil, "", ""
			}
		}
	}

	var hints map[string]bool
	strictEnv := false
	allowEnvFallback := false
	if call.TargetHost == "" && call.TargetEnv != "" {
		if matched := relinkEnvServices(call.TargetEnv, producers); len(matched) > 0 {
			hints = make(map[string]bool, len(matched))
			for _, p := range matched {
				hints[p.service.ID] = true
			}
			strictEnv = true
		} else {
			hints = declared
			if isGenericBaseEnv(call.TargetEnv) && !isProbe(call.OperationKey) && isMultiSegmentPath(call.OperationKey) {
				allowEnvFallback = true
			} else {
				strictEnv = true
			}
		}
	} else {
		hints = declared
	}

	strongest := 0
	var winner *relinkProducer
	var winnerOp, winnerIface string

	for _, prod := range producers {
		if prod.service.ID == consumer.ID || len(prod.routes) == 0 {
			continue
		}
		score := 1
		switch {
		case call.TargetHost != "":
			if !prod.matchesHost(call.TargetHost) {
				continue
			}
			score = 3
		case hints[prod.service.ID]:
			score = 2
		case call.TargetEnv != "" && (strictEnv || !allowEnvFallback):
			continue
		case isProbe(call.OperationKey):
			continue
		}
		op := matchHTTPRouteWithBasePaths(call.OperationKey, prod.routes, prod.basePaths)
		if op == "" {
			continue
		}
		if score > strongest {
			strongest = score
			winner = prod
			winnerOp = op
			winnerIface = prod.routeIfaces[op]
		} else if score == strongest {
			winner = nil
			winnerOp = ""
			winnerIface = ""
		}
	}
	if winner == nil {
		return nil, "", ""
	}
	if call.TargetHost == "" && call.TargetEnv == "" && consumer.Language == "go" &&
		strings.Count(strings.TrimSuffix(call.OperationKey, "/{}"), "/") == 1 && !declared[winner.service.ID] {
		return nil, "", ""
	}
	return winner, winnerOp, winnerIface
}

func matchRelinkGRPC(
	consumerID string,
	call domain.OutboundCall,
	grpcByFull map[string][]relinkGRPCEntry,
	grpcByShort map[string][]relinkGRPCEntry,
	producerByID map[string]*relinkProducer,
) (producerID, opKey, ifaceID string) {
	svcPart, methodPart, ok := strings.Cut(call.OperationKey, "/")
	if !ok || svcPart == "" || methodPart == "" {
		return "", "", ""
	}
	key := strings.ToLower(call.OperationKey)
	var entries []relinkGRPCEntry
	if strings.Contains(svcPart, ".") {
		entries = grpcByFull[key]
	} else {
		entries = grpcByShort[key]
	}
	if len(entries) == 0 {
		return "", "", ""
	}
	ext := ""
	if file, _, hasLine := strings.Cut(call.CallSite, ":"); hasLine {
		ext = strings.ToLower(filepath.Ext(file))
	}

	type target struct {
		serviceID string
		opKey     string
	}
	seen := map[target]string{}
	ambiguousIface := map[target]bool{}
	for _, entry := range entries {
		if entry.serviceID == consumerID {
			continue
		}
		if entry.method != methodPart {
			if ext == ".go" || ext == ".py" || len(entry.method) == 0 || methodPart != strings.ToLower(entry.method[:1])+entry.method[1:] {
				continue
			}
		}
		if call.TargetHost != "" && !producerByID[entry.serviceID].matchesHost(call.TargetHost) {
			continue
		}
		t := target{entry.serviceID, entry.operationKey}
		if prev, exists := seen[t]; exists && prev != entry.interfaceID {
			ambiguousIface[t] = true
			seen[t] = ""
		} else if !ambiguousIface[t] {
			seen[t] = entry.interfaceID
		}
	}
	if len(seen) != 1 {
		return "", "", ""
	}
	for t, iid := range seen {
		return t.serviceID, t.opKey, iid
	}
	return "", "", ""
}

func relinkEnvServices(envKey string, producers []*relinkProducer) []*relinkProducer {
	upper := stripFrontendEnvPrefix(strings.ToUpper(strings.TrimSpace(envKey)))
	stem := ""
	for _, suf := range []string{"_SERVICE_URL", "_API_URL", "_BASE_URL", "_SVC_URL", "_ENDPOINT", "_GRPC_ADDR", "_URL", "_ADDR", "_HOST"} {
		if strings.HasSuffix(upper, suf) {
			stem = strings.TrimSuffix(upper, suf)
			break
		}
	}
	if stem == "" || stem == "DATABASE" || stem == "REDIS" || stem == "KAFKA" || stem == "RABBITMQ" || stem == "AMQP" || stem == "MONGO" || stem == "MONGODB" || stem == "MYSQL" || stem == "POSTGRES" || stem == "NATS" || stem == "SLACK_WEBHOOK" || stem == "BASE" || stem == "PUBLIC" || stem == "SITE" || stem == "APP" || stem == "SERVER" || stem == "API" || stem == "HTTP" || stem == "OTLP" || stem == "OTLP_GRPC" || stem == "TESSERA" || stem == "SUPABASE" || stem == "POSTHOG" || stem == "BETTER_STACK_INGESTING" || stem == "BETTER_STACK_QUERY" {
		return nil
	}
	normStem := strings.ToLower(strings.ReplaceAll(stem, "_", "-"))
	full := strings.ToLower(strings.ReplaceAll(strings.TrimSuffix(upper, "_URL"), "_", "-"))
	for _, want := range []string{full, normStem} {
		var exact []*relinkProducer
		for _, p := range producers {
			if strings.EqualFold(p.service.Name, want) || strings.EqualFold(p.service.OTelServiceName, want) {
				exact = append(exact, p)
			}
		}
		if len(exact) > 0 {
			return exact
		}
	}
	var out []*relinkProducer
	for _, p := range producers {
		ln := strings.ToLower(p.service.Name)
		if ln == normStem ||
			ln == normStem+"-api" ||
			ln == normStem+"-svc" ||
			ln == normStem+"-service" ||
			ln == normStem+"-worker" ||
			(len(normStem) >= 5 && strings.HasSuffix(ln, "-"+normStem)) ||
			strings.TrimSuffix(strings.TrimSuffix(strings.TrimSuffix(ln, "-api"), "-svc"), "-service") == normStem {
			out = append(out, p)
		}
	}
	return out
}

func isFrontendServiceName(name, repoPath string) bool {
	ln := strings.ToLower(name)
	rp := strings.ToLower(repoPath)
	return rp == "ui" || rp == "frontend" || rp == "web" ||
		strings.HasPrefix(rp, "apps/web") ||
		ln == "ui" || ln == "frontend" || strings.HasSuffix(ln, "-ui") || strings.HasSuffix(ln, "-web") || strings.HasSuffix(ln, "-frontend")
}

func validRelinkCallSite(site string) string {
	if site != "" && len(site) <= 4096 && fs.ValidPath(site) && sourceSite.MatchString(site) {
		return site
	}
	return ""
}
