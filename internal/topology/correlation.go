package topology

import (
	"container/list"
	"strings"
	"sync"
	"time"
)

// Services normally export independently. Keep only the facts needed to
// join two halves of a call, never the original span, body or attributes.
// Eviction is by arrival time so clock skew on a service cannot retain entries.
const (
	pendingCallLimit  = 8192
	pendingCallWindow = 2 * time.Minute
)

type pendingCall struct {
	key              spanKey
	server           bool
	service          nodeRef
	operation        string
	durationMs       float64
	isError          bool
	endTime, expires time.Time
}

type callCache struct {
	mu    sync.Mutex
	order list.List
	index map[spanKey]*list.Element
}

func (c *callCache) remove(e *list.Element) {
	delete(c.index, e.Value.(*pendingCall).key)
	c.order.Remove(e)
}

// match consumes a pending opposite span once. A client with a peer already
// supplies an immediate edge, so only wait for the server when that fallback
// is absent. An earlier server is always preferred over the client's hint.
func (c *callCache) match(sp spanInfo, server bool, now time.Time) (pendingCall, bool) {
	key := sp.key
	if server {
		key = sp.parent
	}
	if len(key.traceID) != 16 || len(key.spanID) != 8 ||
		strings.Trim(key.traceID, "\x00") == "" || strings.Trim(key.spanID, "\x00") == "" {
		return pendingCall{}, false
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	for front := c.order.Front(); front != nil && !front.Value.(*pendingCall).expires.After(now); front = c.order.Front() {
		c.remove(front)
	}
	if e := c.index[key]; e != nil {
		other := e.Value.(*pendingCall)
		if other.server == server {
			return pendingCall{}, false
		}
		c.remove(e)
		return *other, true
	}
	if (!server && sp.peerService != (nodeRef{})) || len(sp.service.name)+len(sp.service.namespace) > 256 || len(sp.operationKey) > 2048 {
		return pendingCall{}, false
	}
	if c.index == nil {
		c.index = make(map[spanKey]*list.Element)
	}
	if len(c.index) >= pendingCallLimit {
		c.remove(c.order.Front())
	}
	c.index[key] = c.order.PushBack(&pendingCall{
		key: key, server: server, service: sp.service.clone(), operation: strings.Clone(sp.operationKey),
		durationMs: sp.durationMs, isError: sp.isError, endTime: sp.endTime, expires: now.Add(pendingCallWindow),
	})
	return pendingCall{}, false
}
