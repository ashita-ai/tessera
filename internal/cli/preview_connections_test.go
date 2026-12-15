package cli

import (
	"bufio"
	"context"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"
)

func TestPreviewStopDrainsActiveRequestButNotPreconnects(t *testing.T) {
	var waiting previewConnections
	started := make(chan struct{})
	release := make(chan struct{})
	srv := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		close(started)
		select {
		case <-release:
			fmt.Fprint(w, "finished")
		case <-r.Context().Done():
		}
	}))
	defer srv.Close()
	defer func() {
		select {
		case <-release:
		default:
			close(release)
		}
	}()
	accepted := make(chan struct{}, 3)
	srv.Config.ConnState = func(c net.Conn, s http.ConnState) {
		waiting.track(c, s)
		if s == http.StateNew {
			accepted <- struct{}{}
		}
	}
	srv.Start()
	ctx, cancel := context.WithTimeout(t.Context(), 4*time.Second)
	defer cancel()
	dial := func() net.Conn {
		t.Helper()
		c, err := (&net.Dialer{}).DialContext(ctx, "tcp", srv.Listener.Addr().String())
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { c.Close() })
		deadline, _ := ctx.Deadline()
		if err = c.SetDeadline(deadline); err != nil {
			t.Fatal(err)
		}
		select {
		case <-accepted:
		case <-ctx.Done():
			t.Fatal(ctx.Err())
		}
		return c
	}
	idle, active := dial(), dial()
	if _, err := io.WriteString(active, "GET / HTTP/1.1\r\nHost: localhost\r\nConnection: close\r\n\r\n"); err != nil {
		t.Fatal(err)
	}
	select {
	case <-started:
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
	waiting.stop()
	late := dial()
	for _, c := range []net.Conn{idle, late} {
		if _, err := c.Read(make([]byte, 1)); err == nil || ctx.Err() != nil {
			t.Fatalf("unused connection left open: %v", err)
		}
	}
	done := make(chan error, 1)
	go func() { done <- srv.Config.Shutdown(ctx) }()
	close(release)
	resp, err := http.ReadResponse(bufio.NewReader(active), nil)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if b, err := io.ReadAll(resp.Body); err != nil || string(b) != "finished" {
		t.Fatalf("active response %q: %v", b, err)
	}
	if err := <-done; err != nil {
		t.Fatal(err)
	}
}
