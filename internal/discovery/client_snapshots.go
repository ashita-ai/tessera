package discovery

import (
	"net/url"
	"slices"
	"strings"

	"gopkg.in/yaml.v3"

	"github.com/ashita-ai/tessera/internal/domain"
	"github.com/ashita-ai/tessera/internal/engine/openapi"
	"github.com/ashita-ai/tessera/internal/topology"
)

type specInventory struct {
	service, title, path string
	hosts, operations    map[string]bool
	implemented          map[string]bool
	unresolvedPaths      map[string]bool
}

// Read only path keys and server identity for discovery. This inventory is
// intentionally independent of validation: the untouched producer document
// goes to the contract engine, including any duplicate keys it must reject.
func inventory(spec AutoDetectSpec, sig *codeSignals) specInventory {
	info := specInventory{
		service: spec.ServiceName, path: spec.RelPath,
		hosts: map[string]bool{}, operations: map[string]bool{}, implemented: map[string]bool{},
	}
	var doc struct {
		Info    struct{ Title string }
		Servers []struct{ URL string }
		Paths   yaml.Node
	}
	if openapi.UnmarshalDocument(spec.Content, &doc) != nil || (doc.Paths.Kind != yaml.MappingNode && doc.Paths.Kind != yaml.AliasNode) {
		return info
	}
	info.title = strings.TrimSpace(doc.Info.Title)
	for _, server := range doc.Servers {
		if u, err := url.Parse(server.URL); err == nil && u.Hostname() != "" && u.Hostname() != "localhost" && u.Hostname() != "127.0.0.1" && u.User == nil {
			info.hosts[strings.ToLower(u.Hostname())] = true
		}
	}
	shapes := map[string]bool{}
	if sig != nil {
		for key := range sig.routes {
			shapes[routeShape(key)] = true
		}
	}
	add := func(key string) {
		info.operations[key] = true
		if shapes[routeShape(key)] {
			info.implemented[key] = true
		}
	}
	// A shallow scan sees only explicit method keys. Let the contract
	// engine resolve Path Item references and YAML aliases on valid input.
	items := doc.Paths.Content
	inheritedPaths := doc.Paths.Kind == yaml.AliasNode
	for i := 0; i+1 < len(items); i += 2 {
		path, methods := items[i].Value, items[i+1]
		if path == "<<" {
			inheritedPaths = true
			continue
		}
		if !strings.HasPrefix(path, "/") {
			continue
		}
		unresolved := methods.Kind != yaml.MappingNode
		for j := 0; methods.Kind == yaml.MappingNode && j+1 < len(methods.Content); j += 2 {
			key := methods.Content[j].Value
			if key == "$ref" || key == "<<" {
				unresolved = true
			} else if method := strings.ToUpper(key); isHTTPMethod(method) {
				add(method + " " + path)
			}
		}
		if unresolved {
			if info.unresolvedPaths == nil {
				info.unresolvedPaths = map[string]bool{}
			}
			info.unresolvedPaths[path] = true
		}
	}
	if inheritedPaths || len(info.unresolvedPaths) != 0 {
		if parsed, err := openapi.New().Parse(spec.Content); err == nil {
			clear(info.operations)
			clear(info.implemented)
			for _, op := range parsed.Operations {
				add(op.Key)
			}
			info.unresolvedPaths = nil
		} else if inheritedPaths {
			// A merge at the paths root can supply arbitrary operations.
			clear(info.operations)
			clear(info.implemented)
		}
	}
	return info
}

func operationDifference(left, right specInventory) []string {
	missing := map[string]bool{}
	for key := range left.operations {
		_, path, _ := strings.Cut(key, " ")
		if !right.operations[key] && !right.unresolvedPaths[path] {
			missing[key] = true
		}
	}
	return sortedKeys(missing)
}

func (s specInventory) copyOf(producer specInventory, sig *codeSignals, svcs map[string]*serviceRecord, bindings repoBindings) bool {
	if sig == nil || len(producer.implemented) == 0 || s.service == producer.service || s.title == "" || s.title != producer.title {
		return false
	}
	if len(s.hosts) > 0 && len(producer.hosts) > 0 {
		shared := false
		for host := range s.hosts {
			shared = shared || producer.hosts[host]
		}
		if !shared {
			return false
		}
	}
	common := map[string]domain.Operation{}
	overlap := 0
	for key := range s.operations {
		if producer.operations[key] {
			overlap++
		}
		// A client must call at least one common operation actually
		// served by this producer. A shared health probe is insufficient.
		if producer.implemented[key] && !isProbe(key) {
			common[key] = domain.Operation{Key: key}
		}
	}
	if len(common) == 0 || 2*overlap < len(s.operations) {
		return false
	}
	for _, call := range sig.calls {
		if bound, resolved := bindings.forCaller(call.host, svcs[s.service]); resolved {
			if bound != producer.service {
				continue
			}
		} else if call.host != "" && !svcs[producer.service].matchesCodeHost(call.host, svcs[s.service], producer.hosts) {
			continue
		}
		if call.env != "" && !slices.Contains(svcs[s.service].envServices(call.env, svcs), producer.service) {
			continue
		}
		if op := topology.MatchContractOp(call.key, common); op != "" {
			return true
		}
	}
	return false
}

// A document bundled with a client is not an interface served by that client.
// Require matching identity, substantial overlap, an actual call, and a single
// producer with server-side registrations. An explicit manifest always wins.
func classifyOpenAPI(res *AutoDetectResult, signals map[string]*codeSignals, svcs map[string]*serviceRecord) []specInventory {
	index := make([]specInventory, len(res.Specs))
	for i, spec := range res.Specs {
		if spec.Protocol == domain.ProtocolOpenAPI {
			index[i] = inventory(spec, signals[spec.ServiceName])
		}
	}
	var owned []specInventory
	keep := res.Specs[:0]
	for i, spec := range res.Specs {
		info := index[i]
		producer := -1
		if !spec.declared && len(info.operations) > 0 && len(info.implemented) == 0 {
			for j, candidate := range index {
				if info.copyOf(candidate, signals[info.service], svcs, res.serviceBindings) {
					if producer != -1 {
						producer = -1
						break
					}
					producer = j
				}
			}
		}
		if producer >= 0 {
			// Invalid client documents must remain visible to strict validation.
			if _, err := openapi.New().Parse(spec.Content); err == nil {
				canonical := index[producer]
				res.ClientSnapshots = append(res.ClientSnapshots, domain.ClientSnapshot{
					Consumer: info.service, Producer: canonical.service, RelPath: spec.RelPath, ProducerPath: canonical.path,
					MissingOperations: operationDifference(canonical, info),
					ExtraOperations:   operationDifference(info, canonical),
				})
				delete(svcs[info.service].ifaces, spec.InterfaceName)
				continue
			}
		}
		if spec.Protocol == domain.ProtocolOpenAPI {
			owned = append(owned, info)
		}
		keep = append(keep, spec)
	}
	res.Specs = keep
	return owned
}

// Highlight the subset of producer-only operations that client source uses.
// Both endpoint identity and caller identity must match the snapshot.
func markUsedGaps(res *AutoDetectResult) {
	if len(res.ClientSnapshots) == 0 {
		return
	}
	callers := sourceCallers(res.Dependencies)
	for i := range res.ClientSnapshots {
		snapshot := &res.ClientSnapshots[i]
		snapshot.UsedMissingOperations = nil
		for _, op := range snapshot.MissingOperations {
			if callers[calledOperation{snapshot.Producer, routeShape(op)}][snapshot.Consumer] {
				snapshot.UsedMissingOperations = append(snapshot.UsedMissingOperations, op)
			}
		}
	}
}
