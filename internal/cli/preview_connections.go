package cli

import (
	"net"
	"net/http"
	"sync"
)

// Browsers can open speculative connections without sending a request.
// Server.Shutdown waits for them as long as the entire local shutdown
// budget. Track only connections that have yet to start their first
// request, leaving active handlers and keep-alives to Server.Shutdown.
type previewConnections struct {
	mu       sync.Mutex
	pending  map[net.Conn]struct{}
	stopping bool
}

func (p *previewConnections) track(c net.Conn, state http.ConnState) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if state != http.StateNew {
		delete(p.pending, c)
		return
	}
	if p.stopping {
		// Another accept can race with closing the listener.
		_ = c.Close()
		return
	}
	if p.pending == nil {
		p.pending = make(map[net.Conn]struct{})
	}
	p.pending[c] = struct{}{}
}

func (p *previewConnections) stop() {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.stopping = true
	for c := range p.pending {
		_ = c.Close()
	}
	p.pending = nil
}
