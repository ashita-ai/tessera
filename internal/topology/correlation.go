package topology

import (
	"container/list"
	"strings"
	"sync"
	"time"

	tracepb "go.opentelemetry.io/proto/otlp/trace/v1"

	"github.com/ashita-ai/tessera/internal/domain"
)

// Services normally export independently. Keep only the facts needed to
// join two halves of a call, never the original span, body or attributes.
// Eviction is by arrival time so clock skew on a service cannot retain entries.
const (
	pendingCallLimit  = 8192
	pendingCallWindow = 2 * time.Minute
	// Reserve room for clients with no hint at all. Those spans have no
	// fallback and would otherwise be starved by a busy HTTP exporter.
	peerHintLimit  = pendingCallLimit / 2
	peerHintWindow = 15 * time.Second
)

type pendingCall struct {
	key              spanKey
	server           bool
	linkable         bool
	reportedEnd      bool
	service, peer    nodeRef
	peerKind         domain.NodeKind
	operation        string
	durationMs       float64
	isError          bool
	endTime, expires time.Time
}

type callCache struct {
	mu    sync.Mutex
	order list.List
	index map[spanKey]*list.Element
	hints map[spanKey]pendingCall
}

func (c *callCache) remove(e *list.Element) {
	delete(c.index, e.Value.(*pendingCall).key)
	c.order.Remove(e)
}

type correlation uint8

const (
	unmatched correlation = iota
	matched
	deferredPeer
)

// A method alone cannot identify an operation. Give an independently
// exporting server a chance to provide the route and its latency/error.
func incompleteHTTPPeer(sp spanInfo) bool {
	// An unrecognized DNS name or address may still lead to a traced
	// server, even if host classification suggests an external API.
	if sp.peerService == (nodeRef{}) || (sp.peerKind != domain.NodeService && sp.peerKind != domain.NodeExternal) ||
		sp.protocol != domain.ProtocolOpenAPI || sp.peerOperation != "" {
		return false
	}
	// The Go HTTP client instrumentation names its default span "HTTP GET".
	// This carries no more route information than the method alone.
	method := strings.TrimPrefix(strings.ToUpper(sp.operationKey), "HTTP ")
	switch method {
	case "", "*", "GET", "POST", "PUT", "DELETE", "PATCH", "HEAD", "OPTIONS", "TRACE", "CONNECT":
		return true
	}
	return false
}

func (key spanKey) valid() bool {
	return len(key.traceID) == 16 && len(key.spanID) == 8 &&
		strings.Trim(key.traceID, "\x00") != "" && strings.Trim(key.spanID, "\x00") != ""
}

// A fallback operation taken from a client does not identify a server
// observation. Require two distinct IDs in the same trace for this count.
func (sp spanInfo) linkableServer() bool {
	return sp.operationKey != "" && sp.operationKey != "*" && sp.key.valid() && sp.parent.valid() && sp.key != sp.parent
}

// match consumes an opposite span once. A precise client operation with a
// known target can be recorded immediately. A method-only hint is deferred.
// Hints share the cache limit but must never be discarded to make space.
func (c *callCache) match(sp spanInfo, server bool, now time.Time) (pendingCall, correlation) {
	key := sp.key
	if server {
		key = sp.parent
	}
	if !key.valid() {
		return pendingCall{}, unmatched
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	for front := c.order.Front(); front != nil && !front.Value.(*pendingCall).expires.After(now); front = c.order.Front() {
		c.remove(front)
	}
	if hint, ok := c.hints[key]; ok {
		if !server {
			return pendingCall{}, deferredPeer
		}
		delete(c.hints, key)
		return hint, matched
	}
	if e := c.index[key]; e != nil {
		other := e.Value.(*pendingCall)
		if other.server == server {
			return pendingCall{}, unmatched
		}
		c.remove(e)
		return *other, matched
	}
	if len(sp.service.name)+len(sp.service.namespace) > 256 || len(sp.operationKey) > 2048 {
		return pendingCall{}, unmatched
	}
	hold := !server && incompleteHTTPPeer(sp)
	if !server && sp.peerService != (nodeRef{}) && (!hold || len(sp.peerService.name)+len(sp.peerService.namespace) > 256) {
		return pendingCall{}, unmatched
	}
	if hold && len(c.hints) >= peerHintLimit {
		return pendingCall{}, unmatched
	}
	if len(c.index)+len(c.hints) >= pendingCallLimit {
		c.remove(c.order.Front())
	}
	call := pendingCall{
		key: key, server: server, linkable: server && sp.linkableServer(), service: sp.service.clone(), operation: strings.Clone(sp.operationKey),
		durationMs: sp.durationMs, isError: sp.isError, endTime: sp.endTime, reportedEnd: sp.reportedEnd, expires: now.Add(pendingCallWindow),
	}
	if hold {
		if c.hints == nil {
			c.hints = make(map[spanKey]pendingCall)
		}
		call.peer = sp.peerService.clone()
		call.peerKind = sp.peerKind
		call.expires = now.Add(peerHintWindow)
		c.hints[key] = call
		return pendingCall{}, deferredPeer
	}
	if c.index == nil {
		c.index = make(map[spanKey]*list.Element)
	}
	c.index[key] = c.order.PushBack(&call)
	return pendingCall{}, unmatched
}

// The caller persists these ordinary service-wide observations after the
// lock is released. The periodic sweep and a late server compete for one key.
func (c *callCache) takeHints(now time.Time, all bool) []spanInfo {
	c.mu.Lock()
	defer c.mu.Unlock()
	var spans []spanInfo
	for key, call := range c.hints {
		if !all && call.expires.After(now) {
			continue
		}
		delete(c.hints, key)
		spans = append(spans, spanInfo{
			service: call.service, peerService: call.peer, peerKind: call.peerKind,
			kind: tracepb.Span_SPAN_KIND_CLIENT, peerOperation: "*",
			durationMs: call.durationMs, isError: call.isError, endTime: call.endTime,
		})
	}
	return spans
}
