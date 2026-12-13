package discovery

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"os/exec"
	"sort"
	"strings"
	"time"

	"github.com/ashita-ai/tessera/internal/domain"
	"github.com/ashita-ai/tessera/internal/store"
)

// DiscoverDocker inspects running Docker containers via `docker ps` + `docker inspect`,
// classifies services/databases/queues, infers runtime needs and topology edges from env vars
// and Docker Compose labels, and optionally imports them into Tessera.
func DiscoverDocker(ctx context.Context, st store.Store, autoImport bool) (*domain.InfraDiscoveryResponse, error) {
	if _, err := exec.LookPath("docker"); err != nil {
		return nil, domain.InvalidInput("docker CLI not found in PATH; install Docker or OrbStack to discover running containers")
	}

	psCtx, cancelPS := context.WithTimeout(ctx, 10*time.Second)
	defer cancelPS()
	psOut, err := runInfraCmd(psCtx, "docker", "ps", "--format", "{{json .}}")
	if err != nil {
		return nil, domain.InvalidInput(fmt.Sprintf("docker daemon not reachable: %s", strings.TrimSpace(psOut)))
	}

	var ids []string
	for _, line := range strings.Split(psOut, "\n") {
		line = strings.TrimSpace(line)
		if line == "" {
			continue
		}
		var row struct {
			ID string `json:"ID"`
		}
		if json.Unmarshal([]byte(line), &row) == nil && row.ID != "" {
			ids = append(ids, row.ID)
		}
	}

	if len(ids) == 0 {
		return &domain.InfraDiscoveryResponse{
			Source:   "docker",
			Imported: false,
			Nodes:    []domain.InfraNode{},
			Edges:    []domain.InferredDepInfo{},
			Warnings: []string{"No running Docker containers found"},
		}, nil
	}

	inspCtx, cancelInsp := context.WithTimeout(ctx, 15*time.Second)
	defer cancelInsp()
	args := append([]string{"inspect"}, ids...)
	inspOut, err := runInfraCmd(inspCtx, "docker", args...)
	if err != nil {
		return nil, fmt.Errorf("docker inspect failed: %w (%s)", err, strings.TrimSpace(inspOut))
	}

	res, err := ParseDockerInspectJSON([]byte(inspOut))
	if err != nil {
		return nil, err
	}

	if autoImport && st != nil {
		rep, err := importInfraDiscovery(ctx, st, res)
		if err != nil {
			return res, err
		}
		res.Imported = true
		res.Report = rep
	}
	return res, nil
}

// ParseDockerInspectJSON parses `docker inspect` JSON output into InfraNodes and inferred edges.
func ParseDockerInspectJSON(raw []byte) (*domain.InfraDiscoveryResponse, error) {
	var containers []struct {
		ID     string `json:"Id"`
		Name   string `json:"Name"`
		Config struct {
			Image  string            `json:"Image"`
			Env    []string          `json:"Env"`
			Labels map[string]string `json:"Labels"`
		} `json:"Config"`
		HostConfig struct {
			RestartPolicy struct {
				Name string `json:"Name"`
			} `json:"RestartPolicy"`
		} `json:"HostConfig"`
	}
	if err := json.Unmarshal(raw, &containers); err != nil {
		return nil, fmt.Errorf("parse docker inspect json: %w", err)
	}

	type containerRec struct {
		node    domain.InfraNode
		envList []envEntry
		aliases []string
	}
	byName := map[string]*containerRec{}
	aliasMap := map[string]string{} // container name / compose service -> canonical node name

	for _, c := range containers {
		if isOneShotComposeHelper(c.Config.Image, c.HostConfig.RestartPolicy.Name) {
			continue
		}
		kind, skip := classifyImageKind(c.Config.Image)
		if skip {
			continue
		}
		rawName := strings.TrimPrefix(strings.TrimSpace(c.Name), "/")
		composeSvc := strings.TrimSpace(c.Config.Labels["com.docker.compose.service"])
		composeProj := strings.TrimSpace(c.Config.Labels["com.docker.compose.project"])

		nodeName := rawName
		if composeSvc != "" {
			nodeName = composeSvc
		}
		if nodeName == "" {
			continue
		}

		tags := []string{"live-infra", "docker"}
		if composeProj != "" {
			tags = append(tags, "compose:"+composeProj)
		}
		if kind != domain.NodeService {
			tags = append(tags, string(kind))
		}

		sig := newCodeSignals()
		var envs []envEntry
		for _, item := range c.Config.Env {
			k, v, ok := strings.Cut(item, "=")
			if !ok {
				continue
			}
			k = strings.TrimSpace(k)
			if k == "" || ignoredEnvVars[k] {
				continue
			}
			envs = append(envs, envEntry{key: k, value: v, src: "docker:env"})
			sig.envVars[k] = true
			checkEnvKeyAndValue(sig, k, v)
		}

		var needs *domain.RuntimeNeeds
		if kind == domain.NodeService {
			needs = &domain.RuntimeNeeds{
				EnvVars:      sortedKeys(sig.envVars),
				Databases:    sortedKeys(sig.databases),
				Queues:       sortedKeys(sig.queues),
				ExternalAPIs: sortedKeys(sig.externalAPIs),
			}
		}

		var owners []string
		for _, lk := range []string{"owner", "team", "com.tessera.owner", "org.opencontainers.image.authors"} {
			if v := strings.TrimSpace(c.Config.Labels[lk]); v != "" {
				owners = append(owners, v)
				break
			}
		}
		if needs != nil && len(owners) > 0 {
			needs.InferredOwners = owners
		}

		rec := &containerRec{
			node: domain.InfraNode{
				Name:           nodeName,
				Kind:           kind,
				Image:          c.Config.Image,
				Namespace:      composeProj,
				Runtime:        "docker",
				InferredOwners: owners,
				RuntimeNeeds:   needs,
				Tags:           tags,
			},
			envList: envs,
			aliases: []string{strings.ToLower(nodeName), strings.ToLower(rawName)},
		}
		byName[nodeName] = rec
		for _, a := range rec.aliases {
			if a != "" {
				aliasMap[a] = nodeName
			}
		}
	}

	// Build service lookup for host/env matching
	svcLookup := map[string]*serviceRecord{}
	for alias, canonical := range aliasMap {
		svcLookup[alias] = &serviceRecord{name: canonical, kind: byName[canonical].node.Kind}
	}

	edgeDedup := map[string]bool{}
	edges := []domain.InferredDepInfo{}
	addEdge := func(consumer, producer, source, evidence string) {
		if consumer == "" || producer == "" || consumer == producer {
			return
		}
		key := consumer + "->" + producer
		if edgeDedup[key] {
			return
		}
		edgeDedup[key] = true
		edges = append(edges, domain.InferredDepInfo{
			Consumer:     consumer,
			Producer:     producer,
			OperationKey: "*",
			Source:       source,
			Evidence:     evidence,
		})
	}

	// Wire container -> container and container -> external API edges from env vars
	names := make([]string, 0, len(byName))
	for n := range byName {
		names = append(names, n)
	}
	sort.Strings(names)

	extraExternal := map[string]domain.InfraNode{}
	for _, name := range names {
		rec := byName[name]
		if rec.node.Kind != domain.NodeService {
			continue
		}
		for _, ev := range rec.envList {
			targets := extractReferencedServices(ev.value, svcLookup)
			for _, t := range targets {
				if canonical, ok := aliasMap[t]; ok {
					addEdge(name, canonical, "docker:env", fmt.Sprintf("%s=%s", ev.key, redactSecretVal(ev.key, ev.value)))
				}
			}
			// Direct host match for *_HOST / *_ADDR env vars (e.g. REDIS_HOST=redis)
			upperK := strings.ToUpper(ev.key)
			if strings.HasSuffix(upperK, "_HOST") || strings.HasSuffix(upperK, "_ADDR") || strings.HasSuffix(upperK, "_SERVER") {
				cleanV := strings.ToLower(strings.TrimSpace(ev.value))
				if idx := strings.IndexByte(cleanV, ':'); idx > 0 {
					cleanV = cleanV[:idx]
				}
				if canonical, ok := aliasMap[cleanV]; ok {
					addEdge(name, canonical, "docker:env", fmt.Sprintf("%s=%s", ev.key, ev.value))
				}
			}
		}
		// Wire external APIs inferred from env vars
		if rec.node.RuntimeNeeds != nil {
			for _, ext := range rec.node.RuntimeNeeds.ExternalAPIs {
				if _, exists := byName[ext]; !exists {
					extraExternal[ext] = domain.InfraNode{
						Name:    ext,
						Kind:    domain.NodeExternal,
						Runtime: "docker",
						Tags:    []string{"live-infra", "docker", "external"},
					}
				}
				addEdge(name, ext, "docker:env", "external API env var")
			}
		}
	}

	nodes := make([]domain.InfraNode, 0, len(byName)+len(extraExternal))
	for _, n := range names {
		nodes = append(nodes, byName[n].node)
	}
	extNames := make([]string, 0, len(extraExternal))
	for n := range extraExternal {
		extNames = append(extNames, n)
	}
	sort.Strings(extNames)
	for _, n := range extNames {
		nodes = append(nodes, extraExternal[n])
	}

	sort.Slice(edges, func(i, j int) bool {
		if edges[i].Consumer != edges[j].Consumer {
			return edges[i].Consumer < edges[j].Consumer
		}
		return edges[i].Producer < edges[j].Producer
	})

	return &domain.InfraDiscoveryResponse{
		Source:   "docker",
		Imported: false,
		Nodes:    nodes,
		Edges:    edges,
	}, nil
}

// DiscoverKubernetes inspects a live Kubernetes cluster using `kubectl get deployments,statefulsets,services -o json`,
// classifies workloads and datastores, extracts label owners and DNS env references, and optionally imports them.
func DiscoverKubernetes(ctx context.Context, st store.Store, kubeContext, namespace string, autoImport bool) (*domain.InfraDiscoveryResponse, error) {
	if _, err := exec.LookPath("kubectl"); err != nil {
		return nil, domain.InvalidInput("kubectl CLI not found in PATH; install kubectl and configure a kubeconfig context")
	}

	args := []string{"get", "deployments,statefulsets,services", "-o", "json"}
	if strings.TrimSpace(kubeContext) != "" {
		if strings.HasPrefix(strings.TrimSpace(kubeContext), "-") {
			return nil, domain.InvalidInput("invalid kube context")
		}
		args = append(args, "--context", strings.TrimSpace(kubeContext))
	}
	ns := strings.TrimSpace(namespace)
	if ns != "" {
		if strings.HasPrefix(ns, "-") {
			return nil, domain.InvalidInput("invalid namespace")
		}
		args = append(args, "-n", ns)
	} else {
		args = append(args, "--all-namespaces")
	}

	kCtx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	out, err := runInfraCmd(kCtx, "kubectl", args...)
	if err != nil {
		return nil, domain.InvalidInput(fmt.Sprintf("kubectl cluster query failed: %s", strings.TrimSpace(out)))
	}

	res, err := ParseKubernetesListJSON([]byte(out), ns)
	if err != nil {
		return nil, err
	}

	if autoImport && st != nil {
		rep, err := importInfraDiscovery(ctx, st, res)
		if err != nil {
			return res, err
		}
		res.Imported = true
		res.Report = rep
	}
	return res, nil
}

// ParseKubernetesListJSON parses `kubectl get deployments,statefulsets,services -o json` output.
func ParseKubernetesListJSON(raw []byte, targetNamespace string) (*domain.InfraDiscoveryResponse, error) {
	var list struct {
		Items []struct {
			Kind     string `json:"kind"`
			Metadata struct {
				Name      string            `json:"name"`
				Namespace string            `json:"namespace"`
				Labels    map[string]string `json:"labels"`
			} `json:"metadata"`
			Spec struct {
				Template struct {
					Spec struct {
						Containers     []k8sJSONContainer `json:"containers"`
						InitContainers []k8sJSONContainer `json:"initContainers"`
					} `json:"spec"`
				} `json:"template"`
			} `json:"spec"`
		} `json:"items"`
	}
	if err := json.Unmarshal(raw, &list); err != nil {
		return nil, fmt.Errorf("parse kubectl json: %w", err)
	}

	type k8sRec struct {
		node    domain.InfraNode
		envList []envEntry
	}
	byName := map[string]*k8sRec{}
	k8sServiceNames := map[string]string{} // k8s Service name -> node name

	systemNS := map[string]bool{
		"kube-system": true, "kube-public": true, "kube-node-lease": true,
	}

	for _, item := range list.Items {
		ns := item.Metadata.Namespace
		if targetNamespace == "" && systemNS[ns] {
			continue
		}
		name := strings.TrimSpace(item.Metadata.Name)
		if name == "" || name == "kubernetes" {
			continue
		}

		if item.Kind == "Service" {
			k8sServiceNames[strings.ToLower(name)] = name
			if _, ok := byName[name]; !ok {
				// Track Service name so env refs to it resolve even if Deployment has different name
				byName[name] = &k8sRec{
					node: domain.InfraNode{
						Name:      name,
						Kind:      domain.NodeService,
						Namespace: ns,
						Runtime:   "kubernetes",
						Tags:      []string{"live-infra", "kubernetes", "ns:" + ns},
					},
				}
			}
			continue
		}

		if item.Kind != "Deployment" && item.Kind != "StatefulSet" && item.Kind != "DaemonSet" {
			continue
		}

		nodeKind := domain.NodeService
		primaryImage := ""
		for _, c := range item.Spec.Template.Spec.Containers {
			if primaryImage == "" {
				primaryImage = c.Image
			}
			if k, skip := classifyImageKind(c.Image); !skip && k != domain.NodeService {
				nodeKind = k
				break
			}
		}

		var owners []string
		for _, lk := range []string{"owner", "team", "app.kubernetes.io/part-of", "app.kubernetes.io/owner"} {
			if v := strings.TrimSpace(item.Metadata.Labels[lk]); v != "" {
				owners = append(owners, v)
			}
		}
		owners = uniqueSorted(owners)

		sig := newCodeSignals()
		var envs []envEntry
		for _, c := range append(item.Spec.Template.Spec.Containers, item.Spec.Template.Spec.InitContainers...) {
			for _, ev := range c.Env {
				if ev.Name == "" || ignoredEnvVars[ev.Name] {
					continue
				}
				sig.envVars[ev.Name] = true
				checkEnvKeyAndValue(sig, ev.Name, ev.Value)
				if ev.Value != "" {
					envs = append(envs, envEntry{key: ev.Name, value: ev.Value, src: "kubernetes:env"})
				}
			}
		}

		var needs *domain.RuntimeNeeds
		if nodeKind == domain.NodeService {
			needs = &domain.RuntimeNeeds{
				EnvVars:        sortedKeys(sig.envVars),
				Databases:      sortedKeys(sig.databases),
				Queues:         sortedKeys(sig.queues),
				ExternalAPIs:   sortedKeys(sig.externalAPIs),
				InferredOwners: owners,
			}
		}

		tags := []string{"live-infra", "kubernetes", strings.ToLower(item.Kind)}
		if ns != "" {
			tags = append(tags, "ns:"+ns)
		}
		if nodeKind != domain.NodeService {
			tags = append(tags, string(nodeKind))
		}

		byName[name] = &k8sRec{
			node: domain.InfraNode{
				Name:           name,
				Kind:           nodeKind,
				Image:          primaryImage,
				Namespace:      ns,
				Runtime:        "kubernetes",
				InferredOwners: owners,
				RuntimeNeeds:   needs,
				Tags:           tags,
			},
			envList: envs,
		}
		k8sServiceNames[strings.ToLower(name)] = name
	}

	svcLookup := map[string]*serviceRecord{}
	for k, v := range k8sServiceNames {
		svcLookup[k] = &serviceRecord{name: v, kind: byName[v].node.Kind}
	}

	edgeDedup := map[string]bool{}
	edges := []domain.InferredDepInfo{}
	addEdge := func(consumer, producer, source, evidence string) {
		if consumer == "" || producer == "" || consumer == producer {
			return
		}
		key := consumer + "->" + producer
		if edgeDedup[key] {
			return
		}
		edgeDedup[key] = true
		edges = append(edges, domain.InferredDepInfo{
			Consumer:     consumer,
			Producer:     producer,
			OperationKey: "*",
			Source:       source,
			Evidence:     evidence,
		})
	}

	names := make([]string, 0, len(byName))
	for n := range byName {
		names = append(names, n)
	}
	sort.Strings(names)

	extraExternal := map[string]domain.InfraNode{}
	for _, name := range names {
		rec := byName[name]
		if rec.node.Kind != domain.NodeService {
			continue
		}
		for _, ev := range rec.envList {
			targets := extractReferencedServices(ev.value, svcLookup)
			for _, t := range targets {
				if canonical, ok := k8sServiceNames[t]; ok {
					addEdge(name, canonical, "kubernetes:env", fmt.Sprintf("%s=%s", ev.key, redactSecretVal(ev.key, ev.value)))
				}
			}
			upperK := strings.ToUpper(ev.key)
			if strings.HasSuffix(upperK, "_HOST") || strings.HasSuffix(upperK, "_ADDR") {
				cleanV := strings.ToLower(strings.TrimSpace(ev.value))
				if idx := strings.IndexByte(cleanV, '.'); idx > 0 {
					cleanV = cleanV[:idx]
				}
				if idx := strings.IndexByte(cleanV, ':'); idx > 0 {
					cleanV = cleanV[:idx]
				}
				if canonical, ok := k8sServiceNames[cleanV]; ok {
					addEdge(name, canonical, "kubernetes:env", fmt.Sprintf("%s=%s", ev.key, ev.value))
				}
			}
		}
		if rec.node.RuntimeNeeds != nil {
			for _, ext := range rec.node.RuntimeNeeds.ExternalAPIs {
				if _, exists := byName[ext]; !exists {
					extraExternal[ext] = domain.InfraNode{
						Name:    ext,
						Kind:    domain.NodeExternal,
						Runtime: "kubernetes",
						Tags:    []string{"live-infra", "kubernetes", "external"},
					}
				}
				addEdge(name, ext, "kubernetes:env", "external API env var")
			}
		}
	}

	nodes := make([]domain.InfraNode, 0, len(byName)+len(extraExternal))
	for _, n := range names {
		nodes = append(nodes, byName[n].node)
	}
	extNames := make([]string, 0, len(extraExternal))
	for n := range extraExternal {
		extNames = append(extNames, n)
	}
	sort.Strings(extNames)
	for _, n := range extNames {
		nodes = append(nodes, extraExternal[n])
	}

	sort.Slice(edges, func(i, j int) bool {
		if edges[i].Consumer != edges[j].Consumer {
			return edges[i].Consumer < edges[j].Consumer
		}
		return edges[i].Producer < edges[j].Producer
	})

	return &domain.InfraDiscoveryResponse{
		Source:   "kubernetes",
		Imported: false,
		Nodes:    nodes,
		Edges:    edges,
	}, nil
}

type k8sJSONContainer struct {
	Name  string `json:"name"`
	Image string `json:"image"`
	Env   []struct {
		Name  string `json:"name"`
		Value string `json:"value"`
	} `json:"env"`
}

func importInfraDiscovery(ctx context.Context, st store.Store, res *domain.InfraDiscoveryResponse) (*domain.SyncReport, error) {
	report := &domain.SyncReport{
		ServicesDiscovered: []string{},
		SyncedAt:           time.Now().UTC(),
	}

	svcByName := map[string]*domain.Service{}
	for _, n := range res.Nodes {
		kind := n.Kind
		if kind == "" {
			kind = domain.NodeService
		}
		existing, err := st.GetServiceByName(ctx, n.Name, "production")
		if err == nil {
			updated := false
			if existing.Kind == domain.NodeService && kind != domain.NodeService {
				existing.Kind = kind
				updated = true
			}
			if n.RuntimeNeeds != nil {
				existing.RuntimeNeeds = n.RuntimeNeeds
				updated = true
			}
			if updated {
				_ = st.UpdateService(ctx, existing)
			}
			svcByName[n.Name] = existing
			report.ServicesDiscovered = append(report.ServicesDiscovered, existing.Name)
			continue
		}

		svc := &domain.Service{
			Name:            n.Name,
			DisplayName:     n.Name,
			Description:     infraNodeDescription(n),
			Environment:     "production",
			OwnerTeamID:     "",
			Kind:            kind,
			RuntimeNeeds:    n.RuntimeNeeds,
			OTelServiceName: n.Name,
			Tier:            domain.TierStandard,
			Tags:            n.Tags,
		}
		if err := st.CreateService(ctx, svc); err != nil {
			if again, getErr := st.GetServiceByName(ctx, n.Name, "production"); getErr == nil {
				svcByName[n.Name] = again
				report.ServicesDiscovered = append(report.ServicesDiscovered, again.Name)
			} else {
				report.Errors = append(report.Errors, fmt.Sprintf("create %s: %v", n.Name, err))
			}
			continue
		}
		svcByName[n.Name] = svc
		report.ServicesDiscovered = append(report.ServicesDiscovered, svc.Name)
	}
	sort.Strings(report.ServicesDiscovered)

	for _, e := range res.Edges {
		c := svcByName[e.Consumer]
		p := svcByName[e.Producer]
		if c == nil || p == nil || c.ID == p.ID {
			continue
		}
		op := e.OperationKey
		if op == "" {
			op = "*"
		}
		if err := st.UpsertDependency(ctx, &domain.ServiceDependency{
			ConsumerServiceID: c.ID,
			ProducerServiceID: p.ID,
			OperationKey:      op,
			Source:            domain.SourceStatic,
			Status:            domain.DepActive,
			Confidence:        0.90,
		}); err != nil {
			report.Errors = append(report.Errors, fmt.Sprintf("edge %s->%s: %v", e.Consumer, e.Producer, err))
			continue
		}
		report.DependenciesInferred++
	}

	return report, nil
}

func infraNodeDescription(n domain.InfraNode) string {
	var parts []string
	if n.Runtime != "" {
		parts = append(parts, "Discovered from "+n.Runtime)
	}
	if n.Image != "" {
		parts = append(parts, "image "+n.Image)
	}
	if n.Namespace != "" {
		parts = append(parts, "namespace "+n.Namespace)
	}
	return strings.Join(parts, " · ")
}

func redactSecretVal(key, val string) string {
	uk := strings.ToUpper(key)
	if strings.Contains(uk, "SECRET") || strings.Contains(uk, "PASSWORD") || strings.Contains(uk, "TOKEN") || strings.Contains(uk, "KEY") {
		return "[redacted]"
	}
	// Strip password from user:pass@host URIs
	if at := strings.IndexByte(val, '@'); at > 0 {
		if scheme := strings.Index(val, "://"); scheme > 0 && scheme+3 < at {
			return val[:scheme+3] + "***@" + val[at+1:]
		}
	}
	return val
}

func runInfraCmd(ctx context.Context, name string, args ...string) (string, error) {
	cmd := exec.CommandContext(ctx, name, args...)
	var buf bytes.Buffer
	cmd.Stdout = &buf
	cmd.Stderr = &buf
	err := cmd.Run()
	return buf.String(), err
}
