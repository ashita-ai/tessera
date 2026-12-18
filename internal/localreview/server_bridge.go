package localreview

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode"

	"github.com/ashita-ai/tessera/internal/domain"
)

// Provenance identifies where consumer dependency evidence came from.
const (
	ProvenanceLocalStatic    = "local_static"
	ProvenanceServerDeclared = "server_declared"
	ProvenanceServerObserved = "server_observed"
	ProvenanceServerStatic   = "server_static"
)

const (
	serverRequestTimeout         = 5 * time.Second
	serverTotalTimeout           = 10 * time.Second
	maxServerResponseBytes       = 2 << 20
	maxPreflightServerBytes      = 16 << 20
	maxServerServicePages        = 5
	serverServicePageSize        = 200
	maxServerConsumersPerService = 200
	maxServerUsedFields          = 64
	maxServerUsedFieldLen        = 128
	maxServerContextProducers    = 20

	serverWildcardUnknownNote = "Tessera server reports service-wide wildcard consumer(s) without an exact operation match; verify whether they call the affected operation."
)

// ServerConfig configures opt-in, read-only cross-repo consumer lookups
// against a running Tessera server.
type ServerConfig struct {
	reads       *serverReads
	URL         string       `json:"url"`
	APIKey      string       `json:"-"`
	Environment string       `json:"environment,omitempty"`
	HTTPClient  *http.Client `json:"-"`
}

// ServerConsumer is one sanitized consumer dependency retrieved read-only from
// a Tessera server.
type ServerConsumer struct {
	Trigger              domain.ReleaseTrigger `json:"review_trigger,omitempty"`
	Consumer             string                `json:"consumer"`
	Producer             string                `json:"producer"`
	OperationKey         string                `json:"operation_key"`
	ContractOperationKey string                `json:"contract_operation_key,omitempty"`
	Provenance           string                `json:"provenance"`
	Status               string                `json:"status,omitempty"`
	UsedFields           []string              `json:"used_fields,omitempty"`
	CallCount            int64                 `json:"call_count,omitempty"`
	CallSite             string                `json:"call_site,omitempty"`
	InterfaceID          string                `json:"interface_id,omitempty"`
	InterfaceName        string                `json:"interface_name,omitempty"`
}

// ServerLookupStatus summarizes read-only cross-repo server enrichment and any
// fail-open gaps encountered during lookup.
type ServerLookupStatus struct {
	Status           string   `json:"status"`
	Environment      string   `json:"environment,omitempty"`
	ProducersQueried int      `json:"producers_queried"`
	ProducersMatched int      `json:"producers_matched"`
	ConsumersFound   int      `json:"consumers_found"`
	Gaps             []string `json:"gaps,omitempty"`
}

// ValidateServerURL validates and normalizes a Tessera server base URL for
// read-only lookups. Loopback and private IPs are permitted. Userinfo, queries,
// fragments and control characters are rejected without echoing raw input.
func ValidateServerURL(raw string) (string, error) {
	if raw == "" || strings.TrimSpace(raw) != raw {
		return "", errors.New("server URL must be a valid http:// or https:// URL without surrounding whitespace")
	}
	if strings.IndexFunc(raw, unicode.IsControl) >= 0 {
		return "", errors.New("server URL must not contain control characters")
	}
	if strings.Contains(raw, "#") {
		return "", errors.New("server URL must not contain a fragment")
	}
	u, err := url.Parse(raw)
	if err != nil {
		return "", errors.New("server URL must be a valid http:// or https:// URL")
	}
	scheme := strings.ToLower(u.Scheme)
	if scheme != "http" && scheme != "https" {
		return "", errors.New("server URL must use http:// or https://")
	}
	if u.User != nil {
		return "", errors.New("server URL must not include embedded credentials")
	}
	if u.Hostname() == "" || strings.ContainsAny(u.Host, " \t\\") {
		return "", errors.New("server URL must include a valid host")
	}
	if u.RawQuery != "" || u.ForceQuery {
		return "", errors.New("server URL must not include query parameters")
	}
	if u.Fragment != "" {
		return "", errors.New("server URL must not contain a fragment")
	}
	if strings.Contains(u.Path, "\\") {
		return "", errors.New("server URL path must not contain backslashes")
	}
	u.Scheme = scheme
	u.Path = strings.TrimRight(u.Path, "/")
	u.RawPath = ""
	return strings.TrimRight(u.String(), "/"), nil
}

// ValidateServerAPIKey ensures an API key contains no header-injection bytes.
func ValidateServerAPIKey(key string) error {
	if strings.ContainsAny(key, "\r\n\x00") {
		return errors.New("Tessera server API key contains invalid characters")
	}
	return nil
}

// ValidateServerEnvironment checks that an optional server environment filter
// is bounded and free of control characters.
func ValidateServerEnvironment(env string) (string, error) {
	if env == "" {
		return "", nil
	}
	trimmed := strings.TrimSpace(env)
	if trimmed == "" || len(trimmed) > 128 || strings.IndexFunc(trimmed, unicode.IsControl) >= 0 {
		return "", errors.New("server environment must be a non-empty label up to 128 characters without control characters")
	}
	return trimmed, nil
}

type serverLookupError struct {
	gap     string
	fatal   bool // stops further producer lookups (e.g., auth failure, timeout, unreachable)
	timeout bool
}

func (e *serverLookupError) Error() string { return e.gap }

type serverBridgeClient struct {
	readFailed  bool
	reads       *serverReads
	baseURL     string
	apiKey      string
	environment string
	httpClient  *http.Client
}

func newServerBridgeClient(cfg *ServerConfig) (*serverBridgeClient, error) {
	if cfg == nil {
		return nil, &serverLookupError{gap: "Tessera server configuration is missing.", fatal: true}
	}
	baseURL, err := ValidateServerURL(cfg.URL)
	if err != nil {
		return nil, &serverLookupError{gap: "Tessera server URL is invalid.", fatal: true}
	}
	if err := ValidateServerAPIKey(cfg.APIKey); err != nil {
		return nil, &serverLookupError{gap: "Tessera server API key is invalid.", fatal: true}
	}
	env, err := ValidateServerEnvironment(cfg.Environment)
	if err != nil {
		return nil, &serverLookupError{gap: "Tessera server environment filter is invalid.", fatal: true}
	}
	var transport http.RoundTripper
	if cfg.HTTPClient != nil && cfg.HTTPClient.Transport != nil {
		transport = cfg.HTTPClient.Transport
	} else {
		transport = http.DefaultTransport
	}
	client := &http.Client{
		Transport: transport,
		// Never follow redirects on read-only lookups; do not forward X-API-Key.
		CheckRedirect: func(*http.Request, []*http.Request) error {
			return http.ErrUseLastResponse
		},
		// Never attach a CookieJar.
		Jar: nil,
	}
	return &serverBridgeClient{
		reads:       cfg.reads,
		baseURL:     baseURL,
		apiKey:      cfg.APIKey,
		environment: env,
		httpClient:  client,
	}, nil
}

// A location preflight may ask about the same service twice, once for
// the Git comparison and once for the requested location. Share each GET
// (including errors) only within that single sequential request.
type serverRead struct {
	raw []byte
	err *serverLookupError
}
type serverReads struct {
	byPath map[string]serverRead
	bytes  int
}

func (cfg *ServerConfig) forPreflight() *ServerConfig {
	if cfg == nil {
		return nil
	}
	scoped := *cfg
	scoped.reads = &serverReads{byPath: make(map[string]serverRead)}
	return &scoped
}

func (c *serverBridgeClient) getJSON(ctx context.Context, pathWithQuery string, out any) *serverLookupError {
	var read serverRead
	if c.reads == nil {
		read.raw, read.err = c.fetch(ctx, pathWithQuery)
	} else {
		var ok bool
		read, ok = c.reads.byPath[pathWithQuery]
		if !ok {
			read.raw, read.err = c.fetch(ctx, pathWithQuery)
			// Bound the aggregate cost of retaining pages across both lookups.
			if c.reads.bytes+len(read.raw) > maxPreflightServerBytes {
				read = serverRead{err: &serverLookupError{gap: "Cross-repo lookups exceeded 16 MiB for this preflight. Check one operation at a time.", fatal: true}}
			}
			c.reads.bytes += len(read.raw)
			c.reads.byPath[pathWithQuery] = read
		}
	}
	if read.err != nil {
		return read.err
	}
	if err := json.Unmarshal(read.raw, out); err != nil {
		return &serverLookupError{
			gap:   "Tessera server returned an unreadable JSON response.",
			fatal: false,
		}
	}
	return nil
}

func (c *serverBridgeClient) fetch(ctx context.Context, pathWithQuery string) ([]byte, *serverLookupError) {
	if err := ctx.Err(); err != nil {
		return nil, &serverLookupError{
			gap:     "Tessera server lookup timed out before all producers were checked.",
			fatal:   true,
			timeout: true,
		}
	}
	reqCtx, cancel := context.WithTimeout(ctx, serverRequestTimeout)
	defer cancel()

	req, err := http.NewRequestWithContext(reqCtx, http.MethodGet, c.baseURL+pathWithQuery, nil)
	if err != nil {
		return nil, &serverLookupError{gap: "Could not build read-only Tessera server request.", fatal: true}
	}
	req.Header.Set("Accept", "application/json")
	req.Header.Set("User-Agent", "tessera-cli")
	if c.apiKey != "" {
		req.Header.Set("X-API-Key", c.apiKey)
	}

	resp, err := c.httpClient.Do(req)
	if err != nil {
		if errors.Is(err, context.DeadlineExceeded) || errors.Is(reqCtx.Err(), context.DeadlineExceeded) || errors.Is(ctx.Err(), context.DeadlineExceeded) {
			return nil, &serverLookupError{
				gap:     "Tessera server lookup timed out before all producers were checked.",
				fatal:   true,
				timeout: true,
			}
		}
		if errors.Is(err, context.Canceled) || errors.Is(ctx.Err(), context.Canceled) {
			return nil, &serverLookupError{
				gap:   "Tessera server lookup was canceled.",
				fatal: true,
			}
		}
		return nil, &serverLookupError{
			gap:   "Could not reach the Tessera server to check cross-repo consumers.",
			fatal: true,
		}
	}
	defer resp.Body.Close()

	switch {
	case resp.StatusCode >= 300 && resp.StatusCode < 400:
		return nil, &serverLookupError{
			gap:   "Tessera server returned a redirect, which is not followed for read-only lookups.",
			fatal: true,
		}
	case resp.StatusCode == http.StatusUnauthorized:
		return nil, &serverLookupError{
			gap:   "Tessera server authentication failed (HTTP 401). Set TESSERA_API_KEY or pass --api-key.",
			fatal: true,
		}
	case resp.StatusCode == http.StatusForbidden:
		return nil, &serverLookupError{
			gap:   "Tessera server rejected access (HTTP 403). Check API key permissions.",
			fatal: true,
		}
	case resp.StatusCode != http.StatusOK:
		return nil, &serverLookupError{
			gap:   fmt.Sprintf("Tessera server returned HTTP %d while looking up cross-repo consumers.", resp.StatusCode),
			fatal: resp.StatusCode >= 500,
		}
	}

	raw, err := io.ReadAll(io.LimitReader(resp.Body, maxServerResponseBytes+1))
	if err != nil {
		if errors.Is(err, context.DeadlineExceeded) || errors.Is(reqCtx.Err(), context.DeadlineExceeded) {
			return nil, &serverLookupError{
				gap:     "Tessera server lookup timed out while reading response.",
				fatal:   true,
				timeout: true,
			}
		}
		return nil, &serverLookupError{
			gap:   "Could not read Tessera server response.",
			fatal: true,
		}
	}
	if len(raw) > maxServerResponseBytes {
		return nil, &serverLookupError{
			gap:   "Tessera server response exceeded the 2 MiB size limit.",
			fatal: false,
		}
	}
	return raw, nil
}

// Filter locally before the per-producer cap. A query or proposed operation
// must never be sent to the shared server as part of this lookup.
type serverSelection struct {
	plan       *serverDependencies
	operations map[reviewOperation]bool
	query      string
}

func (sel serverSelection) keep(sc *ServerConsumer) bool {
	known := func(key string) bool { return key != "" && sel.operations[reviewOperation{sc.Producer, key}] }
	if sc.Provenance == ProvenanceServerObserved {
		// The raw label may contain request-specific identifiers. Only
		// expose a contract key, or an exact key already known locally.
		if sc.ContractOperationKey != "" {
			sc.OperationKey = sc.ContractOperationKey
		} else if !known(sc.OperationKey) {
			sc.OperationKey = "*"
		}
	}
	if sel.operations != nil {
		return sc.OperationKey == "*" || known(sc.OperationKey) || known(sc.ContractOperationKey)
	}
	return sel.query == "" || sc.contextHit().matches(sel.query)
}

func (c *serverBridgeClient) lookupProducer(ctx context.Context, producer string, sel serverSelection) ([]ServerConsumer, bool, []string, bool) {
	if !contextName.MatchString(producer) || len(producer) > 128 {
		return nil, false, []string{"Skipped Tessera server lookup for an invalid producer service name."}, false
	}

	var matched []domain.Service
	seenIDs := map[string]bool{}
	var gaps []string
	truncatedPages := false

	for page := 0; page < maxServerServicePages; page++ {
		offset := page * serverServicePageSize
		q := "/api/v1/services?q=" + url.QueryEscape(producer) +
			"&limit=" + strconv.Itoa(serverServicePageSize) +
			"&offset=" + strconv.Itoa(offset)
		if c.environment != "" {
			q += "&environment=" + url.QueryEscape(c.environment)
		}
		var resp struct {
			Services []domain.Service `json:"services"`
		}
		if lookupErr := c.getJSON(ctx, q, &resp); lookupErr != nil {
			c.readFailed = true
			return nil, false, []string{lookupErr.gap}, lookupErr.fatal
		}
		if resp.Services == nil {
			c.readFailed = true
			return nil, false, []string{"Tessera server response is missing the service list."}, false
		}
		for _, svc := range resp.Services {
			if svc.ID == "" || seenIDs[svc.ID] || c.environment != "" && svc.Environment != "" && svc.Environment != c.environment {
				continue
			}
			if svc.Name == producer || (svc.OTelServiceName != "" && svc.OTelServiceName == producer) {
				seenIDs[svc.ID] = true
				matched = append(matched, svc)
			}
		}
		if len(matched) > 1 {
			break
		}
		if len(resp.Services) < serverServicePageSize {
			break
		}
		if page == maxServerServicePages-1 {
			truncatedPages = true
		}
	}

	if truncatedPages {
		c.readFailed = true
		return nil, false, []string{"Tessera server service listing exceeded the pagination limit. Could not verify a unique producer."}, false
	}
	if len(matched) == 0 {
		gaps = append(gaps, fmt.Sprintf("Service %q is not registered on the Tessera server.", producer))
		return nil, false, gaps, false
	}
	if len(matched) > 1 {
		if c.environment == "" {
			return nil, false, []string{fmt.Sprintf("Multiple environments match %q on the Tessera server. Pass --environment to select one.", producer)}, false
		}
		return nil, false, []string{fmt.Sprintf("Multiple services match %q on the Tessera server.", producer)}, false
	}
	svc := matched[0]
	depQuery := "/api/v1/dependencies?producer_service_id=" + url.QueryEscape(svc.ID)
	if sel.plan != nil {
		depQuery += "&view=plan"
	} else {
		depQuery += "&view=impact"
	}
	var depResp serverDependencies
	if lookupErr := c.getJSON(ctx, depQuery, &depResp); lookupErr != nil {
		c.readFailed = true
		return nil, false, []string{lookupErr.gap}, lookupErr.fatal
	}
	if depResp.Producer != "" && depResp.Producer != svc.ID {
		c.readFailed = true
		return nil, false, []string{"Tessera server returned evidence for another producer."}, false
	}
	if depResp.Dependencies == nil {
		c.readFailed = true
		return nil, false, []string{"Tessera server response is missing the dependency list."}, false
	}

	if sel.plan != nil {
		if depResp.Producer == "" {
			depResp.Active = nil // Older servers returned only the dependency list.
		}
		depResp.Producer = svc.ID
		*sel.plan = depResp
	}
	consumers := make([]ServerConsumer, 0, min(len(depResp.Dependencies), maxServerConsumersPerService))
	for _, dep := range depResp.Dependencies {
		if dep.ProducerServiceID != "" && dep.ProducerServiceID != svc.ID {
			gaps = appendUnique(gaps, "Ignored dependencies for a different producer returned by the Tessera server.")
			continue
		}
		sc, ok := sanitizeServerDependency(producer, dep)
		if !ok || !sel.keep(&sc) {
			continue
		}
		consumers = append(consumers, sc)
	}
	slices.SortFunc(consumers, compareServerConsumers)
	consumers = compactServerConsumers(consumers)
	if len(consumers) > maxServerConsumersPerService {
		// Batched locations and contract removals can concern several
		// operations. Give each a first row before a second on any one.
		if len(sel.operations) > 0 {
			buckets := map[string]int{}
			var rounds [][]ServerConsumer
			for _, sc := range consumers {
				op := cmp.Or(sc.ContractOperationKey, sc.OperationKey)
				n := buckets[op]
				if n == len(rounds) {
					rounds = append(rounds, nil)
				}
				rounds[n] = append(rounds[n], sc)
				buckets[op]++
			}
			consumers = slices.Concat(rounds...)
		}
		consumers = consumers[:maxServerConsumersPerService]
		gaps = append(gaps, fmt.Sprintf("More than %d matching consumer dependencies for %q. Use a narrower query or inspect the service on the server.", maxServerConsumersPerService, producer))
	}
	return consumers, true, gaps, false
}

func sanitizeServerDependency(producer string, dep domain.ServiceDependency) (ServerConsumer, bool) {
	if dep.Status == domain.DepRejected {
		return ServerConsumer{}, false
	}
	var provenance string
	switch dep.Source {
	case domain.SourceDeclared:
		provenance = ProvenanceServerDeclared
	case domain.SourceOTLP:
		provenance = ProvenanceServerObserved
	case domain.SourceStatic:
		provenance = ProvenanceServerStatic
	default:
		return ServerConsumer{}, false
	}
	consumer := strings.TrimSpace(dep.ConsumerServiceName)
	if consumer == "" || len(consumer) > 128 || !contextName.MatchString(consumer) {
		return ServerConsumer{}, false
	}
	opKey := sanitizeServerOp(dep.OperationKey)
	if opKey == "" {
		return ServerConsumer{}, false
	}
	contractOp := sanitizeServerOp(dep.ContractOperationKey)
	status := ""
	switch dep.Status {
	case domain.DepActive, domain.DepUnverified, domain.DepStale:
		status = string(dep.Status)
	}
	var usedFields []string
	if dep.Source == domain.SourceDeclared && len(dep.UsedFields) > 0 {
		seen := make(map[string]bool, min(len(dep.UsedFields), maxServerUsedFields))
		for _, rawField := range dep.UsedFields {
			if len(usedFields) >= maxServerUsedFields {
				break
			}
			f := sanitizeServerField(rawField)
			if f == "" || seen[f] {
				continue
			}
			seen[f] = true
			usedFields = append(usedFields, f)
		}
		slices.Sort(usedFields)
	}
	var callCount int64
	if dep.Source == domain.SourceOTLP && dep.CallCount > 0 {
		callCount = dep.CallCount
	}
	callSite := ""
	if dep.Source != domain.SourceOTLP && dep.CallSite != "" && safeContextHit(ContextHit{Producer: producer, Consumer: consumer, Call: dep.CallSite}) {
		callSite = dep.CallSite
	}
	ifaceName := sanitizeServerLabel(dep.InterfaceName, 128)
	if dep.InterfaceID != "" && (!contextName.MatchString(dep.InterfaceID) || len(dep.InterfaceID) > 128) {
		return ServerConsumer{}, false
	}
	var trigger domain.ReleaseTrigger
	if rule := dep.ReleaseCondition; dep.Source == domain.SourceDeclared && dep.Status == domain.DepActive && dep.InterfaceID != "" && rule != nil && rule.Trigger.Valid() && serverID(rule.ID) {
		trigger = rule.Trigger
	}
	return ServerConsumer{
		Trigger:              trigger,
		Consumer:             consumer,
		Producer:             producer,
		OperationKey:         opKey,
		ContractOperationKey: contractOp,
		Provenance:           provenance,
		Status:               status,
		UsedFields:           usedFields,
		CallCount:            callCount,
		CallSite:             callSite,
		InterfaceID:          dep.InterfaceID,
		InterfaceName:        ifaceName,
	}, true
}

func sanitizeServerOp(raw string) string {
	s := strings.TrimSpace(raw)
	if s == "" || len(s) > 256 {
		return ""
	}
	if strings.IndexFunc(s, unicode.IsControl) >= 0 || strings.ContainsAny(s, "?#=") || strings.Contains(s, "://") ||
		strings.Contains(strings.ReplaceAll(s, "/@", "/"), "@") {
		return ""
	}
	return s
}

func sanitizeServerField(raw string) string {
	s := strings.TrimSpace(raw)
	if s == "" || len(s) > maxServerUsedFieldLen {
		return ""
	}
	if strings.IndexFunc(s, unicode.IsControl) >= 0 || strings.ContainsAny(s, "?#=@") || strings.Contains(s, "://") {
		return ""
	}
	return s
}

func sanitizeServerLabel(raw string, maxLen int) string {
	s := strings.TrimSpace(raw)
	if s == "" || len(s) > maxLen {
		return ""
	}
	if strings.IndexFunc(s, unicode.IsControl) >= 0 || strings.ContainsAny(s, "?#=@") || strings.Contains(s, "://") {
		return ""
	}
	return s
}

func compareServerConsumers(a, b ServerConsumer) int {
	return cmp.Or(
		strings.Compare(a.Producer, b.Producer),
		strings.Compare(a.Consumer, b.Consumer),
		cmp.Compare(serverProvenanceOrder(a.Provenance), serverProvenanceOrder(b.Provenance)),
		strings.Compare(a.OperationKey, b.OperationKey),
		strings.Compare(a.ContractOperationKey, b.ContractOperationKey),
		strings.Compare(a.InterfaceID, b.InterfaceID),
		strings.Compare(a.InterfaceName, b.InterfaceName),
		cmp.Compare(a.Trigger, b.Trigger),
		slices.Compare(a.UsedFields, b.UsedFields),
		cmp.Compare(b.CallCount, a.CallCount),
		strings.Compare(a.CallSite, b.CallSite),
	)
}

func serverProvenanceOrder(p string) int {
	switch p {
	case ProvenanceServerDeclared:
		return 0
	case ProvenanceServerObserved:
		return 1
	case ProvenanceServerStatic:
		return 2
	default:
		return 3
	}
}

func compactServerConsumers(items []ServerConsumer) []ServerConsumer {
	if len(items) < 2 {
		return items
	}
	out := items[:0]
	for _, item := range items {
		if len(out) > 0 {
			prev := &out[len(out)-1]
			if prev.Producer == item.Producer && prev.Consumer == item.Consumer &&
				prev.Provenance == item.Provenance && prev.OperationKey == item.OperationKey &&
				prev.ContractOperationKey == item.ContractOperationKey && prev.InterfaceID == item.InterfaceID && prev.InterfaceName == item.InterfaceName &&
				prev.Trigger == item.Trigger && slices.Equal(prev.UsedFields, item.UsedFields) {
				if item.CallCount > prev.CallCount {
					prev.CallCount = item.CallCount
				}
				continue
			}
		}
		out = append(out, item)
	}
	return out
}

// lookupServerConsumers queries the Tessera server read-only for each unique
// producer within a bounded overall timeout budget. Failures are fail-open and
// recorded as sanitized gaps on ServerLookupStatus.
func lookupServerConsumers(ctx context.Context, cfg *ServerConfig, producers []string, sel serverSelection) (map[string][]ServerConsumer, *ServerLookupStatus) {
	unique := make([]string, 0, len(producers))
	seen := make(map[string]bool, len(producers))
	for _, p := range producers {
		if p == "" || seen[p] {
			continue
		}
		seen[p] = true
		unique = append(unique, p)
	}
	slices.Sort(unique)

	status := &ServerLookupStatus{
		Environment:      strings.TrimSpace(cfg.Environment),
		ProducersQueried: len(unique),
	}
	if len(unique) == 0 {
		status.Status = "ok"
		return map[string][]ServerConsumer{}, status
	}

	client, err := newServerBridgeClient(cfg)
	if err != nil {
		status.Status = "failed"
		if le, ok := err.(*serverLookupError); ok {
			status.Gaps = appendUnique(status.Gaps, le.gap)
		} else {
			status.Gaps = appendUnique(status.Gaps, "Tessera server configuration is invalid.")
		}
		return map[string][]ServerConsumer{}, status
	}
	status.Environment = client.environment

	budgetCtx, cancel := context.WithTimeout(ctx, serverTotalTimeout)
	defer cancel()

	byProducer := make(map[string][]ServerConsumer, len(unique))
	for _, producer := range unique {
		consumers, matched, gaps, fatal := client.lookupProducer(budgetCtx, producer, sel)
		for _, g := range gaps {
			status.Gaps = appendUnique(status.Gaps, g)
		}
		if matched {
			status.ProducersMatched++
			status.ConsumersFound += len(consumers)
			byProducer[producer] = consumers
		}
		if fatal {
			break
		}
	}

	switch {
	case client.readFailed && status.ProducersMatched == 0:
		status.Status = "failed"
	case status.ProducersMatched > 0 && status.ProducersMatched < status.ProducersQueried:
		status.Status = "partial"
	case status.ProducersMatched == 0:
		status.Status = "not_found"
	case len(status.Gaps) > 0:
		status.Status = "partial"
	default:
		status.Status = "ok"
	}
	return byProducer, status
}

// serverConsumerMatchesOp checks whether a server consumer matches a specific
// operation key according to Tessera's provenance rules:
//   - Exact match: OperationKey == opKey || (ContractOperationKey != "" && ContractOperationKey == opKey)
//   - Wildcard server_declared ("*"): matches with wildcard=true (FieldUsage stays "unverified")
//   - Wildcard server_observed / server_static ("*"): never falsely matches an exact op; returns wildcardUnmatched=true
func serverConsumerMatchesOp(c ServerConsumer, opKey string) (matched bool, isDeclaredWildcard bool, isUnmatchedWildcard bool) {
	if opKey != "" {
		if c.OperationKey == opKey || (c.ContractOperationKey != "" && c.ContractOperationKey == opKey) {
			return true, false, false
		}
	}
	if c.OperationKey == "*" {
		if c.Provenance == ProvenanceServerDeclared {
			return true, true, false
		}
		return false, false, true
	}
	return false, false, false
}

// serverUsedFieldMatches returns true if a server_declared consumer positively
// declares usage of fieldPath or a nested property beneath fieldPath.
func serverUsedFieldMatches(usedFields []string, fieldPath string) bool {
	if fieldPath == "" {
		return false
	}
	prefix := fieldPath + "."
	for _, f := range usedFields {
		if f == fieldPath || strings.HasPrefix(f, prefix) {
			return true
		}
	}
	return false
}

// enrichFromServer attaches read-only cross-repo server consumer dependencies
// to breaking contract files and removed HTTP routes. Clean diffs make zero
// network calls.
func (r *Report) enrichFromServer(ctx context.Context, dir string, idx *reviewCallerIndex, cfg *ServerConfig) {
	if cfg == nil {
		return
	}
	hasBreaking := r.Breaking > 0
	hasRemovedRoutes := r.RouteScan != nil && len(r.RouteScan.Removed) > 0
	if !hasBreaking && !hasRemovedRoutes {
		return
	}

	var baseErr error
	if hasBreaking && idx.commit != r.BaseCommit {
		baseErr = idx.indexBase(ctx, dir, r.BaseCommit, false)
	}

	// Collect unique producers and affected operations per breaking file.
	fileProducers := make(map[int][]string)
	fileContractRemoved := make(map[int]bool)
	fileAllBaseOps := make(map[int][]reviewOperation)
	var producers []string

	if hasBreaking && baseErr == nil {
		for i := range r.Files {
			f := &r.Files[i]
			if f.Diff == nil || !f.Diff.IsBreaking {
				continue
			}
			specPath := filepath.ToSlash(f.beforeName)
			if idx.unreadable[specPath] != nil || len(idx.operations[specPath]) == 0 {
				continue
			}
			affected := map[string]bool{}
			removed := false
			for _, ch := range f.Diff.Changes {
				if ch.Severity != domain.SeverityBreaking {
					continue
				}
				removed = removed || ch.Code == "CONTRACT_REMOVED"
				if ch.Operation != "" {
					affected[ch.Operation] = true
				}
				for _, op := range ch.AffectedOperations {
					affected[op] = true
				}
			}
			fileContractRemoved[i] = removed
			seenProd := map[string]bool{}
			for _, op := range idx.operations[specPath] {
				if !removed && !affected[op.key] {
					continue
				}
				if idx.owners[op] != 1 {
					continue
				}
				fileAllBaseOps[i] = append(fileAllBaseOps[i], op)
				if !seenProd[op.service] {
					seenProd[op.service] = true
					fileProducers[i] = append(fileProducers[i], op.service)
					producers = append(producers, op.service)
				}
			}
		}
	}

	if hasRemovedRoutes {
		for _, route := range r.RouteScan.Removed {
			if route.ServiceName != "" {
				producers = append(producers, route.ServiceName)
			}
		}
	}

	if len(producers) == 0 {
		if baseErr != nil {
			r.ServerScan = &ServerLookupStatus{
				Status:      "failed",
				Environment: strings.TrimSpace(cfg.Environment),
				Gaps:        []string{"Could not map breaking contracts to base service names for Tessera server lookup."},
			}
		}
		return
	}

	ops := map[reviewOperation]bool{}
	for _, baseOps := range fileAllBaseOps {
		for _, op := range baseOps {
			ops[op] = true
		}
	}
	if hasRemovedRoutes {
		for _, route := range r.RouteScan.Removed {
			ops[reviewOperation{route.ServiceName, route.Route}] = true
			ops[reviewOperation{route.ServiceName, route.Operation}] = true
		}
	}
	byProducer, status := lookupServerConsumers(ctx, cfg, producers, serverSelection{operations: ops})
	if baseErr != nil {
		status.Gaps = appendUnique(status.Gaps, "Could not map breaking contracts to base service names for Tessera server lookup.")
		if status.Status == "ok" {
			status.Status = "partial"
		}
	}
	r.ServerScan = status

	// Attach matching consumers to each breaking file.
	for i := range r.Files {
		ops := fileAllBaseOps[i]
		if len(ops) == 0 {
			continue
		}
		removed := fileContractRemoved[i]
		var matched []ServerConsumer
		for _, prod := range fileProducers[i] {
			prodOps := make([]string, 0, len(ops))
			for _, op := range ops {
				if op.service == prod {
					prodOps = append(prodOps, op.key)
				}
			}
			for _, sc := range byProducer[prod] {
				if removed {
					if sc.OperationKey == "*" {
						matched = append(matched, sc)
						continue
					}
					for _, opKey := range prodOps {
						if ok, _, _ := serverConsumerMatchesOp(sc, opKey); ok {
							matched = append(matched, sc)
							break
						}
					}
					continue
				}
				include := false
				for _, opKey := range prodOps {
					ok, _, unmatchedWildcard := serverConsumerMatchesOp(sc, opKey)
					if ok || unmatchedWildcard {
						include = true
						break
					}
				}
				if include {
					matched = append(matched, sc)
				}
			}
		}
		if len(matched) > 0 {
			slices.SortFunc(matched, compareServerConsumers)
			r.Files[i].ServerConsumers = compactServerConsumers(matched)
		}
	}

	// Attach matching consumers to removed HTTP routes for REGISTRATION_MISSING.
	if hasRemovedRoutes {
		routeConsumers := make(map[reviewOperation][]ServerConsumer)
		for _, route := range r.RouteScan.Removed {
			list := byProducer[route.ServiceName]
			if len(list) == 0 {
				continue
			}
			key := reviewOperation{route.ServiceName, route.Route}
			var matched []ServerConsumer
			for _, sc := range list {
				ok, _, unmatchedWildcard := serverConsumerMatchesOp(sc, route.Route)
				if !ok && route.Operation != "" && route.Operation != route.Route {
					var ok2, uw2 bool
					ok2, _, uw2 = serverConsumerMatchesOp(sc, route.Operation)
					ok = ok || ok2
					unmatchedWildcard = unmatchedWildcard || uw2
				}
				if ok || unmatchedWildcard {
					matched = append(matched, sc)
				}
			}
			if len(matched) > 0 {
				slices.SortFunc(matched, compareServerConsumers)
				routeConsumers[key] = compactServerConsumers(matched)
			}
		}
		if len(routeConsumers) > 0 {
			r.RouteScan.serverConsumers = routeConsumers
		}
	}
}
