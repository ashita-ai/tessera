package discovery

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net/url"
	"slices"
	"strings"

	"gopkg.in/yaml.v3"

	"github.com/ashita-ai/tessera/internal/domain"
)

// Decode only the fields needed for routing. In particular, do not load
// Secret data, referenced keys or ConfigMap contents into the model.
type kubeMetadata struct {
	Name      string
	Namespace string
	Labels    map[string]string
}

type kubeReference struct {
	Secret *struct{} `json:"secretKeyRef" yaml:"secretKeyRef"`
	Config *struct {
		Name string `json:"name" yaml:"name"`
		Key  string `json:"key" yaml:"key"`
	} `json:"configMapKeyRef" yaml:"configMapKeyRef"`
}

type kubeVolume struct {
	Name      string
	ConfigMap *struct {
		Name string
	} `json:"configMap" yaml:"configMap"`
}

type kubeContainer struct {
	Image   string
	Command []string
	Args    []string
	Env     []struct {
		Name  string
		Value string
		Ref   kubeReference `json:"valueFrom" yaml:"valueFrom"`
	}
	EnvFrom []struct {
		Prefix string    `json:"prefix" yaml:"prefix"`
		Secret *struct{} `json:"secretRef" yaml:"secretRef"`
		Config *struct {
			Name string `json:"name" yaml:"name"`
		} `json:"configMapRef" yaml:"configMapRef"`
	} `json:"envFrom" yaml:"envFrom"`
}

type kubeObject struct {
	APIVersion string `yaml:"apiVersion"`
	Kind       string
	Metadata   kubeMetadata
	Spec       struct {
		Selector map[string]any
		Template struct {
			Metadata kubeMetadata
			Spec     struct {
				Containers     []kubeContainer
				InitContainers []kubeContainer `json:"initContainers" yaml:"initContainers"`
				Volumes        []kubeVolume
			}
		}
	}
}

// ParseKubernetesListJSON accepts a combined resource list from kubectl.
func ParseKubernetesListJSON(raw []byte, targetNamespace string) (*domain.InfraDiscoveryResponse, error) {
	var list struct {
		Kind  string
		Items []kubeObject
	}
	if err := json.Unmarshal(raw, &list); err != nil {
		// A type error can include the offending value, even for env entries.
		return nil, fmt.Errorf("invalid kubectl JSON list")
	}
	if list.Items == nil {
		return nil, fmt.Errorf("expected a Kubernetes List with items")
	}
	if kind, ok := strings.CutSuffix(list.Kind, "List"); ok && kubeKind(kind) {
		for i := range list.Items {
			if list.Items[i].Kind == "" {
				list.Items[i].Kind = kind
			}
		}
	}
	return kubeGraph(list.Items, targetNamespace)
}

// ParseKubernetesManifests previews rendered YAML streams and JSON lists.
// Unsupported resources (including Secrets) and non-mapping patch documents are skipped cleanly.
func ParseKubernetesManifests(raw []byte, targetNamespace string) (*domain.InfraDiscoveryResponse, error) {
	dec := yaml.NewDecoder(bytes.NewReader(raw))
	var items []kubeObject
	extras := &kubeManifestExtras{
		configMaps:       map[kubeID][]kubeID{},
		configMapOTLP:    map[kubeID]map[string]kubeID{},
		configMapOTLPDup: map[kubeID]bool{},
	}
	defaultNS := strings.TrimSpace(targetNamespace)
	if defaultNS == "" {
		defaultNS = "default"
	}
	skippedNonMapping := 0
	for doc := 1; ; doc++ {
		var envelope struct {
			Kind  string
			Items []yaml.Node
		}
		var node yaml.Node
		if err := dec.Decode(&node); err == io.EOF {
			break
		} else if err != nil {
			return nil, fmt.Errorf("invalid Kubernetes YAML at document %d", doc)
		}
		content := yamlContentNode(&node)
		if content == nil {
			continue
		}
		if content.Kind != yaml.MappingNode {
			if content.Kind == yaml.SequenceNode {
				skippedNonMapping++
			}
			continue
		}
		if err := node.Decode(&envelope); err != nil {
			return nil, fmt.Errorf("expected a Kubernetes object at document %d", doc)
		}
		nodes := []yaml.Node{node}
		var defaultKind string
		if strings.HasSuffix(envelope.Kind, "List") || (envelope.Kind == "" && envelope.Items != nil) {
			nodes = envelope.Items
			defaultKind = strings.TrimSuffix(envelope.Kind, "List")
		}
		for i, n := range nodes {
			itemContent := yamlContentNode(&n)
			if itemContent == nil {
				continue
			}
			if itemContent.Kind != yaml.MappingNode {
				if itemContent.Kind == yaml.SequenceNode {
					skippedNonMapping++
				}
				continue
			}
			var hdr struct {
				APIVersion string `yaml:"apiVersion"`
				Kind       string
				Metadata   kubeMetadata
			}
			if err := n.Decode(&hdr); err != nil {
				return nil, fmt.Errorf("invalid Kubernetes object at document %d, item %d", doc, i+1)
			}
			if hdr.Kind == "" {
				hdr.Kind = defaultKind // Typed lists can omit kind on individual items.
			}
			switch hdr.Kind {
			case "ConfigMap":
				if hdr.Metadata.Name != "" {
					var cm struct{ Data map[string]string }
					if n.Decode(&cm) == nil {
						ns := hdr.Metadata.Namespace
						if ns == "" {
							ns = defaultNS
						}
						cmID := kubeID{namespace: ns, name: hdr.Metadata.Name}
						if targets := extractConfigMapTextTargets(cm.Data, ns); len(targets) > 0 {
							extras.configMaps[cmID] = targets
						}
						if _, dup := extras.configMapOTLP[cmID]; dup || extras.configMapOTLPDup[cmID] {
							delete(extras.configMapOTLP, cmID)
							extras.configMapOTLPDup[cmID] = true
						} else if otlpTargets := extractConfigMapOTLPTargets(cm.Data, ns); len(otlpTargets) > 0 {
							extras.configMapOTLP[cmID] = otlpTargets
						}
					}
				}
				continue
			case "HTTPRoute":
				if strings.HasPrefix(hdr.APIVersion, "gateway.networking.k8s.io/") {
					if route := parseKubeHTTPRoute(defaultNS, &n); route != nil {
						extras.httpRoutes = append(extras.httpRoutes, *route)
					}
				}
				continue
			case "SecurityPolicy":
				if strings.HasPrefix(hdr.APIVersion, "gateway.envoyproxy.io/") {
					if sp := parseKubeSecurityPolicy(defaultNS, &n); sp != nil {
						extras.securityPolicies = append(extras.securityPolicies, *sp)
					}
				}
				continue
			case "MutatingWebhookConfiguration", "ValidatingWebhookConfiguration":
				extras.webhooks = append(extras.webhooks, parseKubeAdmissionWebhook(&n)...)
				continue
			case "APIService":
				if strings.HasPrefix(hdr.APIVersion, "apiregistration.k8s.io/") {
					if apiSvc := parseKubeAPIService(&n); apiSvc != nil {
						extras.apiServices = append(extras.apiServices, *apiSvc)
					}
				}
				continue
			}
			if !kubeKind(hdr.Kind) {
				continue
			}
			var item kubeObject
			if err := n.Decode(&item); err != nil || item.Metadata.Name == "" {
				return nil, fmt.Errorf("invalid %s at document %d, item %d", hdr.Kind, doc, i+1)
			}
			item.Kind = hdr.Kind
			items = append(items, item)
		}
	}
	result, err := kubeGraphWithExtras(items, targetNamespace, extras)
	if err != nil {
		return nil, err
	}
	if skippedNonMapping > 0 {
		result.Warnings = append(result.Warnings, fmt.Sprintf("Skipped %d non-object YAML document(s).", skippedNonMapping))
		slices.Sort(result.Warnings)
	}
	if len(result.Nodes) == 0 {
		result.Warnings = append(result.Warnings, "No supported workloads or Services found. Check the namespace and render chart templates first.")
	}
	return result, nil
}

func kubeKind(kind string) bool {
	switch kind {
	case "Deployment", "StatefulSet", "DaemonSet", "Service":
		return true
	}
	return false
}

type kubeID struct{ namespace, name string }

// A literal destination takes precedence over hints from the variable
// name. For example, STRIPE_URL may point to an in-cluster test double.
type kubeTarget struct {
	id        kubeID
	envName   string
	providers []string
}

type kubeOTLPConfigRef struct {
	envName   string // OTLP env var name (empty for envFrom configMapRef)
	cmName    string
	cmKey     string
	hasSecret bool // secretRef later in envFrom shadows earlier entries
}

type kubeWorkload struct {
	node              domain.InfraNode
	labels            map[string]string
	targets           []kubeTarget
	argTargets        []kubeID
	mountedConfigMaps []string
	otlpConfigRefs    []kubeOTLPConfigRef
	explicitOTLPKeys  map[string]bool
}

func kubeWorkloadFor(item kubeObject) *kubeWorkload {
	meta := item.Metadata
	node := domain.InfraNode{Name: meta.Name, ResourceName: meta.Name, Namespace: meta.Namespace, Kind: domain.NodeService, Runtime: "kubernetes", WorkloadKind: item.Kind,
		Tags: []string{"live-infra", "kubernetes", strings.ToLower(item.Kind), "ns:" + meta.Namespace}}
	for _, labels := range []map[string]string{meta.Labels, item.Spec.Template.Metadata.Labels} {
		for _, key := range []string{"owner", "team", "app.kubernetes.io/owner"} {
			if v := strings.TrimSpace(labels[key]); v != "" {
				node.InferredOwners = append(node.InferredOwners, v)
			}
		}
	}
	node.InferredOwners = uniqueSorted(node.InferredOwners)
	pod := item.Spec.Template.Spec
	if len(pod.Containers) > 0 {
		node.Image = pod.Containers[0].Image
		if kind := classifyKubeImageKind(node.Image); kind != "" {
			node.Kind = kind
		}
	}
	sig := newCodeSignals()
	var targets []kubeTarget
	var argTargets []kubeID
	var otlpConfigRefs []kubeOTLPConfigRef
	explicitOTLPKeys := map[string]bool{}
	for _, containers := range [][]kubeContainer{pod.Containers, pod.InitContainers} {
		for _, container := range containers {
			argTargets = append(argTargets, extractKubeArgTargets(container.Command, meta.Namespace)...)
			argTargets = append(argTargets, extractKubeArgTargets(container.Args, meta.Namespace)...)
			for _, ref := range container.EnvFrom {
				if ref.Secret != nil {
					node.SecretRefs++
					otlpConfigRefs = append(otlpConfigRefs, kubeOTLPConfigRef{hasSecret: true})
				}
				if ref.Config != nil {
					node.ConfigMapRefs++
					if ref.Prefix == "" && strings.TrimSpace(ref.Config.Name) != "" {
						otlpConfigRefs = append(otlpConfigRefs, kubeOTLPConfigRef{cmName: strings.TrimSpace(ref.Config.Name)})
					}
				}
			}
			for _, v := range container.Env {
				if v.Name == "" {
					continue
				}
				upperName := strings.ToUpper(strings.TrimSpace(v.Name))
				if v.Ref.Secret != nil {
					node.SecretRefs++
					if isOTLPEndpointEnvKey(upperName) {
						explicitOTLPKeys[upperName] = true
					}
				}
				if v.Ref.Config != nil {
					node.ConfigMapRefs++
					if isOTLPEndpointEnvKey(upperName) {
						explicitOTLPKeys[upperName] = true
						if cmName := strings.TrimSpace(v.Ref.Config.Name); cmName != "" {
							cmKey := strings.ToUpper(strings.TrimSpace(v.Ref.Config.Key))
							if cmKey == "" {
								cmKey = upperName
							}
							otlpConfigRefs = append(otlpConfigRefs, kubeOTLPConfigRef{
								envName: upperName,
								cmName:  cmName,
								cmKey:   cmKey,
							})
						}
					}
				}
				if ignoredEnvVars[v.Name] {
					continue
				}
				sig.envVars[v.Name] = true
				if v.Ref.Secret != nil || v.Ref.Config != nil || v.Value == "" || isCORSEnvVar(v.Name) {
					continue
				}
				if isOTLPEndpointEnvKey(upperName) {
					explicitOTLPKeys[upperName] = true
				}
				checkEnvKeyAndValue(sig, v.Name, v.Value)
				id, ok := kubeDestination(v.Value, v.Name, meta.Namespace)
				if ok || len(sig.externalAPIs) > 0 {
					targets = append(targets, kubeTarget{id, v.Name, sortedKeys(sig.externalAPIs)})
					clear(sig.externalAPIs)
				}
			}
		}
	}
	var mountedConfigMaps []string
	for _, vol := range pod.Volumes {
		if vol.ConfigMap != nil && strings.TrimSpace(vol.ConfigMap.Name) != "" {
			mountedConfigMaps = append(mountedConfigMaps, strings.TrimSpace(vol.ConfigMap.Name))
		}
	}
	if node.Kind == domain.NodeService && item.Kind != "Service" {
		node.RuntimeNeeds = &domain.RuntimeNeeds{
			EnvVars: sortedKeys(sig.envVars), Databases: sortedKeys(sig.databases), Queues: sortedKeys(sig.queues),
			InferredOwners: node.InferredOwners,
		}
	} else if node.Kind != domain.NodeService {
		node.Tags = append(node.Tags, string(node.Kind))
	}
	return &kubeWorkload{
		node:              node,
		labels:            item.Spec.Template.Metadata.Labels,
		targets:           targets,
		argTargets:        dedupKubeIDs(argTargets),
		mountedConfigMaps: uniqueSorted(mountedConfigMaps),
		otlpConfigRefs:    otlpConfigRefs,
		explicitOTLPKeys:  explicitOTLPKeys,
	}
}

func matchesSelector(sel map[string]any, labels map[string]string) bool {
	if len(sel) == 0 {
		return false
	}
	for key, value := range sel {
		v, ok := value.(string)
		if !ok {
			return false
		}
		if l, exists := labels[key]; !exists || l != v {
			return false
		}
	}
	return true
}

type kubeLabel struct{ namespace, key, value string }
type kubeLabelIndex map[kubeLabel][]*kubeWorkload

func (index kubeLabelIndex) add(w *kubeWorkload) {
	for key, value := range w.labels {
		label := kubeLabel{w.node.Namespace, key, value}
		index[label] = append(index[label], w)
	}
}

// Start with the rarest matching pod label in the Service's namespace.
// Two matches are enough to know an alias would be ambiguous.
func (index kubeLabelIndex) resolve(id kubeID, selector map[string]any) (match *kubeWorkload, ambiguous bool) {
	var candidates []*kubeWorkload
	for key, value := range selector {
		text, ok := value.(string)
		if !ok {
			return nil, false
		}
		group := index[kubeLabel{id.namespace, key, text}]
		if len(group) == 0 {
			return nil, false
		}
		if candidates == nil || len(group) < len(candidates) {
			candidates = group
		}
	}
	for _, w := range candidates {
		if matchesSelector(selector, w.labels) {
			if match != nil {
				return nil, true
			}
			match = w
		}
	}
	return match, false
}

func kubeGraph(items []kubeObject, target string) (*domain.InfraDiscoveryResponse, error) {
	return kubeGraphWithExtras(items, target, nil)
}

func kubeGraphWithExtras(items []kubeObject, target string, extras *kubeManifestExtras) (*domain.InfraDiscoveryResponse, error) {
	target = strings.TrimSpace(target)
	res := &domain.InfraDiscoveryResponse{Source: "kubernetes", Namespace: target, Nodes: []domain.InfraNode{}, Edges: []domain.InferredDepInfo{}}
	var services []kubeObject
	var workloads []*kubeWorkload
	pods := kubeLabelIndex{}
	type resourceID struct {
		kubeID
		kind string
	}
	seen := map[resourceID]bool{}
	byID := map[kubeID][]*kubeWorkload{}
	add := func(item kubeObject) *kubeWorkload {
		w := kubeWorkloadFor(item)
		id := kubeID{w.node.Namespace, w.node.Name}
		byID[id] = append(byID[id], w)
		workloads = append(workloads, w)
		return w
	}
	for _, item := range items {
		ns, name := item.Metadata.Namespace, item.Metadata.Name
		if ns == "" {
			ns = target
			if ns == "" {
				ns = "default"
			}
			item.Metadata.Namespace = ns
		}
		if !kubeKind(item.Kind) || (item.Kind == "Service" && name == "kubernetes" && ns == "default") {
			continue
		}
		if target != "" && ns != target {
			continue
		}
		if target == "" && (ns == "kube-system" || ns == "kube-public" || ns == "kube-node-lease") {
			continue
		}
		if strings.TrimSpace(name) == "" {
			return nil, fmt.Errorf("missing metadata.name on Kubernetes %s", item.Kind)
		}
		id := resourceID{kubeID{ns, name}, item.Kind}
		if seen[id] {
			return nil, fmt.Errorf("duplicate Kubernetes %s %s/%s", item.Kind, ns, name)
		}
		seen[id] = true
		if item.Kind == "Service" {
			services = append(services, item)
		} else {
			w := add(item)
			pods.add(w)
		}
	}
	// A Service routes to matching pod labels in its own namespace. Resolve
	// aliases only for a unique workload. A rollout can select several.
	dns := map[kubeID]*kubeWorkload{}
	for _, item := range services {
		id := kubeID{item.Metadata.Namespace, item.Metadata.Name}
		w, ambiguous := pods.resolve(id, item.Spec.Selector)
		switch {
		case w != nil:
			dns[id] = w
			w.node.ServiceNames = append(w.node.ServiceNames, id.name)
			if w.node.Name != id.name {
				w.node.ServiceAliases = append(w.node.ServiceAliases, id.name)
			}
		case ambiguous:
			res.Warnings = append(res.Warnings, fmt.Sprintf("Service %s/%s selects several workloads. Calls stay on the Service until a trace identifies a workload.", id.namespace, id.name))
			dns[id] = add(item)
		default:
			// A selectorless Service may route to arbitrary endpoints.
			// Its name alone cannot identify a backing workload.
			dns[id] = add(item)
		}
	}
	counts := map[string]int{}
	for _, w := range workloads {
		counts[w.node.Name]++
	}
	// A real name may already include our namespace or kind suffix.
	// Allocate qualified names in a stable order and reserve all originals.
	slices.SortFunc(workloads, func(a, b *kubeWorkload) int {
		if a.node.Name != b.node.Name {
			return strings.Compare(a.node.Name, b.node.Name)
		}
		if a.node.Namespace != b.node.Namespace {
			return strings.Compare(a.node.Namespace, b.node.Namespace)
		}
		return strings.Compare(a.node.WorkloadKind, b.node.WorkloadKind)
	})
	uniqueName := func(base string) string {
		name := base
		for i := 2; counts[name] > 0; i++ {
			name = fmt.Sprintf("%s.%d", base, i)
		}
		counts[name] = 1
		return name
	}
	var secretRefs, configRefs int
	for _, w := range workloads {
		n := &w.node
		key := kubeID{n.Namespace, n.Name}
		if counts[n.Name] > 1 {
			n.Name += "." + n.Namespace
			if len(byID[key]) > 1 {
				n.Name += "." + strings.ToLower(n.WorkloadKind)
			}
			n.Name = uniqueName(n.Name)
		}
		if _, exists := dns[key]; !exists && len(byID[key]) == 1 {
			dns[key] = w
		}
		n.ServiceAliases = uniqueSorted(n.ServiceAliases)
		n.ServiceNames = uniqueSorted(n.ServiceNames)
		secretRefs += n.SecretRefs
		configRefs += n.ConfigMapRefs
	}
	if extras != nil {
		for _, wh := range extras.webhooks {
			if dest := dns[wh.service]; dest != nil {
				if dest.node.RuntimeNeeds == nil {
					dest.node.RuntimeNeeds = &domain.RuntimeNeeds{}
				}
				dest.node.RuntimeNeeds.ExposedRoutes = uniqueSorted(append(dest.node.RuntimeNeeds.ExposedRoutes, "POST "+wh.path))
			}
		}
		for _, apiSvc := range extras.apiServices {
			if dest := dns[apiSvc.service]; dest != nil {
				if apiSvc.name != "" && !slices.Contains(dest.node.Tags, "apiservice:"+apiSvc.name) {
					dest.node.Tags = append(dest.node.Tags, "apiservice:"+apiSvc.name)
				}
			}
		}
	}
	for _, w := range workloads {
		res.Nodes = append(res.Nodes, w.node)
	}
	if secretRefs+configRefs > 0 {
		res.Warnings = append(res.Warnings, fmt.Sprintf("Found %d Secret and %d ConfigMap environment references. Values were not read. Traces can reveal connections configured there.", secretRefs, configRefs))
	}
	addKubeEdges(res, workloads, dns, uniqueName, extras)
	slices.Sort(res.Warnings)
	sortInfraGraph(res)
	return res, nil
}

// Resolve literal short names, namespace-qualified addresses and Service DNS.
// An external hostname with the same first label is not a cluster service.
func kubeDestination(raw, envName, ns string) (kubeID, bool) {
	raw = strings.TrimSpace(raw)
	if raw == "" || strings.ContainsAny(raw, " \t\n\r") {
		return kubeID{}, false
	}
	envName = strings.ToUpper(envName)
	for _, suffix := range []string{"PASSWORD", "SECRET", "TOKEN", "_KEY"} {
		if strings.HasSuffix(envName, suffix) {
			return kubeID{}, false
		}
	}
	// gRPC's dns resolver places the target in the URL path.
	if addr, ok := strings.CutPrefix(raw, "dns:///"); ok {
		raw = "//" + addr
	}
	if !strings.HasPrefix(raw, "//") && !strings.Contains(raw, "://") {
		field := envName[strings.LastIndexByte(envName, '_')+1:]
		if !strings.Contains(raw, ":") && !slices.Contains([]string{"HOST", "HOSTNAME", "ADDR", "ADDRESS", "URL", "ENDPOINT"}, field) && envName != "PGHOST" {
			return kubeID{}, false
		}
		raw = "//" + raw
	}
	u, err := url.Parse(raw)
	if err != nil || u.Hostname() == "" {
		return kubeID{}, false
	}
	host := strings.ToLower(strings.TrimSuffix(u.Hostname(), "."))
	if strings.Contains(host, ":") {
		return kubeID{}, false
	}
	if strings.Contains(host, ".") {
		host, ns = kubeDNSParts(host)
	}
	if host == "" || ns == "" {
		return kubeID{}, false
	}
	return kubeID{ns, host}, true
}

func addKubeEdges(res *domain.InfraDiscoveryResponse, workloads []*kubeWorkload, dns map[kubeID]*kubeWorkload, uniqueName func(string) string, extras *kubeManifestExtras) {
	external := map[string]string{}
	type edgeKey struct{ consumer, producer, source string }
	seenEdge := map[edgeKey]bool{}
	emitEdge := func(consumer, producer, source, evidence string) {
		if consumer == "" || producer == "" || consumer == producer {
			return
		}
		k := edgeKey{consumer, producer, source}
		if seenEdge[k] {
			return
		}
		seenEdge[k] = true
		res.Edges = append(res.Edges, domain.InferredDepInfo{
			Consumer: consumer, Producer: producer, OperationKey: "*", Source: source, Evidence: evidence,
		})
	}
	for _, w := range workloads {
		n := w.node
		if n.Kind != domain.NodeService || n.RuntimeNeeds == nil {
			continue
		}
		// Several aliases can lead to one workload. Keep a single stable
		// piece of evidence even when env entries are reordered.
		evidence := map[string]string{}
		providers := map[string]bool{}
		record := func(name, key string) {
			if prev := evidence[name]; prev == "" || key < prev {
				evidence[name] = key
			}
		}
		for _, target := range w.targets {
			if destNode, exists := dns[target.id]; exists {
				if destNode != nil && destNode != w {
					record(destNode.node.Name, target.envName)
				}
				continue
			}
			for _, ext := range target.providers {
				if external[ext] == "" {
					external[ext] = uniqueName(ext)
					res.Nodes = append(res.Nodes, domain.InfraNode{Name: external[ext], Kind: domain.NodeExternal, Runtime: "kubernetes", Tags: []string{"live-infra", "kubernetes", "external"}})
				}
				providers[ext] = true
				record(external[ext], target.envName)
			}
		}
		n.RuntimeNeeds.ExternalAPIs = sortedKeys(providers)
		for to, key := range evidence {
			emitEdge(n.Name, to, "kubernetes:env", "env:"+key)
		}
		// Container args/command service URL references
		for _, id := range w.argTargets {
			if destNode, exists := dns[id]; exists && destNode != nil && destNode != w {
				emitEdge(n.Name, destNode.node.Name, "kubernetes:args", "container args")
			}
		}
		// Mounted ConfigMap volume references
		if extras != nil && len(w.mountedConfigMaps) > 0 {
			for _, cmName := range w.mountedConfigMaps {
				for _, id := range extras.configMaps[kubeID{namespace: n.Namespace, name: cmName}] {
					if destNode, exists := dns[id]; exists && destNode != nil && destNode != w {
						emitEdge(n.Name, destNode.node.Name, "kubernetes:configmap", "mounted configmap")
					}
				}
			}
		}
		// Standard OTLP endpoint references resolved via configMapKeyRef / envFrom configMapRef
		if extras != nil && len(w.otlpConfigRefs) > 0 {
			shadowedBySecret := false
			for i := len(w.otlpConfigRefs) - 1; i >= 0; i-- {
				ref := w.otlpConfigRefs[i]
				if ref.hasSecret {
					shadowedBySecret = true
					continue
				}
				cmTargets := extras.configMapOTLP[kubeID{namespace: n.Namespace, name: ref.cmName}]
				if len(cmTargets) == 0 {
					continue
				}
				if ref.envName != "" {
					if id, ok := cmTargets[ref.cmKey]; ok {
						if destNode, exists := dns[id]; exists && destNode != nil && destNode != w {
							emitEdge(n.Name, destNode.node.Name, "kubernetes:configmap", "env:"+ref.envName)
						}
					}
					continue
				}
				if shadowedBySecret {
					continue
				}
				for _, key := range otlpEndpointEnvKeys {
					if w.explicitOTLPKeys[key] {
						continue
					}
					if id, ok := cmTargets[key]; ok {
						if destNode, exists := dns[id]; exists && destNode != nil && destNode != w {
							emitEdge(n.Name, destNode.node.Name, "kubernetes:configmap", "env:"+key)
						}
					}
				}
			}
		}
	}
	if extras != nil {
		routeBackends := map[kubeID][]*kubeWorkload{}
		gatewayBackends := map[kubeID][]*kubeWorkload{}
		for _, route := range extras.httpRoutes {
			rid := kubeID{namespace: route.namespace, name: route.name}
			for _, b := range route.backends {
				dest := dns[b.service]
				if dest == nil {
					continue
				}
				routeBackends[rid] = append(routeBackends[rid], dest)
				for _, pref := range route.parentRefs {
					if pref.kind == "Gateway" {
						gid := kubeID{namespace: pref.namespace, name: pref.name}
						gatewayBackends[gid] = append(gatewayBackends[gid], dest)
						if gw := dns[gid]; gw != nil {
							emitEdge(gw.node.Name, dest.node.Name, "kubernetes:gateway", "HTTPRoute")
						}
					}
				}
			}
		}
		for _, sp := range extras.securityPolicies {
			var authNodes []*kubeWorkload
			for _, authID := range sp.authBackends {
				if dest := dns[authID]; dest != nil {
					authNodes = append(authNodes, dest)
				}
			}
			if len(authNodes) == 0 {
				continue
			}
			for _, tr := range sp.targetRefs {
				tid := kubeID{namespace: tr.namespace, name: tr.name}
				switch tr.kind {
				case "HTTPRoute":
					for _, backend := range routeBackends[tid] {
						for _, auth := range authNodes {
							emitEdge(backend.node.Name, auth.node.Name, "kubernetes:security-policy", "SecurityPolicy extAuth")
						}
					}
				case "Gateway":
					if gw := dns[tid]; gw != nil {
						for _, auth := range authNodes {
							emitEdge(gw.node.Name, auth.node.Name, "kubernetes:security-policy", "SecurityPolicy extAuth")
						}
					} else {
						for _, backend := range gatewayBackends[tid] {
							for _, auth := range authNodes {
								emitEdge(backend.node.Name, auth.node.Name, "kubernetes:security-policy", "SecurityPolicy extAuth")
							}
						}
					}
				}
			}
		}
	}
}

func sortInfraGraph(res *domain.InfraDiscoveryResponse) {
	slices.SortFunc(res.Nodes, func(a, b domain.InfraNode) int { return strings.Compare(a.Name, b.Name) })
	slices.SortFunc(res.Edges, func(a, b domain.InferredDepInfo) int {
		if a.Consumer == b.Consumer {
			return strings.Compare(a.Producer, b.Producer)
		}
		return strings.Compare(a.Consumer, b.Consumer)
	})
}
