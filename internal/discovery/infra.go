package discovery

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os/exec"
	"reflect"
	"slices"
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
		rep, err := ImportInfrastructure(ctx, st, res)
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
			targets := extractReferencedServices(ev, svcLookup, nil)
			for _, t := range targets {
				addEdge(name, t, "docker:env", "env:"+ev.key)
			}
			// Direct host match for *_HOST / *_ADDR env vars (e.g. REDIS_HOST=redis)
			upperK := strings.ToUpper(ev.key)
			if strings.HasSuffix(upperK, "_HOST") || strings.HasSuffix(upperK, "_ADDR") || strings.HasSuffix(upperK, "_SERVER") {
				cleanV := strings.ToLower(strings.TrimSpace(ev.value))
				if idx := strings.IndexByte(cleanV, ':'); idx > 0 {
					cleanV = cleanV[:idx]
				}
				if canonical, ok := aliasMap[cleanV]; ok {
					addEdge(name, canonical, "docker:env", "env:"+ev.key)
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

// DiscoverKubernetes inspects a live Kubernetes cluster using `kubectl get deployments,statefulsets,daemonsets,services -o json`,
// classifies workloads and datastores, extracts label owners and DNS env references, and optionally imports them.
func DiscoverKubernetes(ctx context.Context, st store.Store, kubeContext, namespace string, autoImport bool) (*domain.InfraDiscoveryResponse, error) {
	if _, err := exec.LookPath("kubectl"); err != nil {
		return nil, domain.InvalidInput("kubectl CLI not found in PATH; install kubectl and configure a kubeconfig context")
	}

	args := []string{"get", "deployments,statefulsets,daemonsets,services", "-o", "json"}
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
	partial := false
	if err != nil && strings.Contains(strings.ToLower(out), "forbidden") && strings.Contains(strings.ToLower(out), "daemonsets") {
		// Existing read-only roles may only have access to the original resources.
		args[1] = "deployments,statefulsets,services"
		out, err = runInfraCmd(kCtx, "kubectl", args...)
		partial = true
	}
	if err != nil {
		if kCtx.Err() != nil {
			return nil, fmt.Errorf("kubectl cluster query: %w", kCtx.Err())
		}
		// Even stderr may contain configuration from credential plugins.
		return nil, domain.InvalidInput("kubectl cluster query failed. Check the context, namespace and list permissions on workloads and Services")
	}

	res, err := ParseKubernetesListJSON([]byte(out), ns)
	if err != nil {
		return nil, err
	}

	res.AllNamespaces = ns == ""
	if partial {
		if autoImport {
			return nil, domain.InvalidInput("cannot refresh Kubernetes identities from a partial map. Grant list access to DaemonSets or use preview without import")
		}
		res.Warnings = append(res.Warnings, "DaemonSets were excluded because the current context lacks list permission.")
	}

	if autoImport && st != nil {
		rep, err := ImportInfrastructure(ctx, st, res)
		if err != nil {
			return res, err
		}
		res.Imported = true
		res.Report = rep
	}
	return res, nil
}

// ImportInfrastructure persists an already parsed Docker or Kubernetes map.
func ImportInfrastructure(ctx context.Context, st store.Store, res *domain.InfraDiscoveryResponse) (*domain.SyncReport, error) {
	report := &domain.SyncReport{
		ServicesDiscovered: []string{},
		SyncedAt:           time.Now().UTC(),
	}

	if err := resolveKubeNames(ctx, st, res); err != nil {
		return nil, fmt.Errorf("resolve Kubernetes services: %w", err)
	}
	svcByName := map[string]*domain.Service{}
	for _, n := range res.Nodes {
		kind := n.Kind
		if kind == "" {
			kind = domain.NodeService
		}
		existing, err := st.GetServiceByName(ctx, n.Name, "production")
		if err == nil {
			if !compatibleInfra(existing, n) {
				report.Errors = append(report.Errors, fmt.Sprintf("service %s belongs to a different Kubernetes resource. Refresh discovery", n.Name))
				continue
			}
			updated := false
			if existing.Kind == domain.NodeService && kind != domain.NodeService {
				existing.Kind = kind
				updated = true
			}
			needs := mergeRuntimeNeeds(existing.RuntimeNeeds, n.RuntimeNeeds)
			if !reflect.DeepEqual(needs, existing.RuntimeNeeds) {
				existing.RuntimeNeeds = needs
				updated = true
			}
			if key := kubeIdentity(n); key != "" && existing.Metadata[domain.KubernetesResourceKey] != key {
				if existing.Metadata == nil {
					existing.Metadata = map[string]any{}
				}
				existing.Metadata[domain.KubernetesResourceKey] = key
				existing.Tags = uniqueSorted(slices.Concat(existing.Tags, n.Tags))
				updated = true
			}
			if updated {
				if err := st.UpdateService(ctx, existing); err != nil {
					report.Errors = append(report.Errors, fmt.Sprintf("update %s: %v", n.Name, err))
					continue
				}
			}
			svcByName[n.Name] = existing
			report.ServicesDiscovered = append(report.ServicesDiscovered, existing.Name)
			continue
		}

		if !errors.Is(err, domain.ErrNotFound) {
			report.Errors = append(report.Errors, fmt.Sprintf("lookup %s: %v", n.Name, err))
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
		if key := kubeIdentity(n); key != "" {
			svc.Metadata = map[string]any{domain.KubernetesResourceKey: key}
		}
		if err := st.CreateService(ctx, svc); err != nil {
			if again, getErr := st.GetServiceByName(ctx, n.Name, "production"); getErr == nil && compatibleInfra(again, n) {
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

	if len(report.Errors) != 0 {
		// Leave the last complete snapshot intact.
		return report, nil
	}
	snapshot := store.DiscoverySnapshot{Origin: res.Source}
	if res.Source == store.KubernetesOrigin {
		if !res.AllNamespaces {
			snapshot.Namespaces = map[string]bool{}
			if res.Namespace != "" {
				snapshot.Namespaces[res.Namespace] = true
			}
		}
		bindings := make(map[domain.KubernetesResource]string)
		for _, n := range res.Nodes {
			if kubeIdentity(n) == "" {
				continue
			}
			if !res.AllNamespaces && res.Namespace == "" {
				snapshot.Namespaces[n.Namespace] = true
			}
			id := svcByName[n.Name].ID
			bindings[domain.KubernetesResource{Namespace: n.Namespace, Kind: n.WorkloadKind, Name: n.ResourceName}] = id
			for _, name := range n.ServiceNames {
				bindings[domain.KubernetesResource{Namespace: n.Namespace, Kind: "Service", Name: name}] = id
				if snapshot.Namespaces == nil {
					snapshot.Endpoints = append(snapshot.Endpoints, domain.ServiceEndpoint{
						Origin:    snapshot.Origin,
						ServiceID: id,
						Host:      strings.ToLower(name),
						Source:    "kubernetes",
					})
				}
			}
			if snapshot.Namespaces == nil {
				for _, alias := range n.ServiceAliases {
					snapshot.Endpoints = append(snapshot.Endpoints, domain.ServiceEndpoint{
						Origin:    snapshot.Origin,
						ServiceID: id,
						Host:      strings.ToLower(alias),
						Source:    "alias",
					})
				}
			}
		}
		snapshot.Bindings = bindings
	}

	for _, e := range res.Edges {
		c := svcByName[e.Consumer]
		p := svcByName[e.Producer]
		if c == nil || p == nil {
			return nil, fmt.Errorf("missing infrastructure service for %s -> %s", e.Consumer, e.Producer)
		}
		if c.ID == p.ID {
			continue
		}
		op := e.OperationKey
		if op == "" {
			op = "*"
		}
		snapshot.Dependencies = append(snapshot.Dependencies, domain.ServiceDependency{
			ConsumerServiceID: c.ID,
			ProducerServiceID: p.ID,
			OperationKey:      op,
			Source:            domain.SourceStatic,
			Status:            domain.DepActive,
			Confidence:        0.90,
		})
	}
	if err := st.ReplaceDiscovery(ctx, snapshot); err != nil {
		return nil, fmt.Errorf("refresh infrastructure evidence: %w", err)
	}
	report.DependenciesInferred = len(snapshot.Dependencies)
	_, _ = RelinkStore(ctx, st)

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

func runInfraCmd(ctx context.Context, name string, args ...string) (string, error) {
	cmd := exec.CommandContext(ctx, name, args...)
	var buf bytes.Buffer
	// Diagnostics from clients such as kubectl do not belong to stdout
	// JSON. On failure never return partial workload configuration.
	var diagnostics bytes.Buffer
	cmd.Stdout = &buf
	cmd.Stderr = &diagnostics
	if err := cmd.Run(); err != nil {
		if ctx.Err() != nil {
			return ctx.Err().Error(), ctx.Err()
		}
		if diagnostics.Len() == 0 {
			return err.Error(), err
		}
		return diagnostics.String(), err
	}
	return buf.String(), nil
}
