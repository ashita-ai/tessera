package cli

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/ashita-ai/tessera/internal/coordinator"
)

func TestBriefWithLegacyWriteResponses(t *testing.T) {
	t.Chdir(t.TempDir())
	if err := os.WriteFile("schema.graphql", []byte("type Query { order: ID }"), 0600); err != nil {
		t.Fatal(err)
	}
	var writes atomic.Int32
	// Older servers ignore view and return complete results. Never repeat
	// a successful write just to negotiate a different representation.
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == "GET" && r.URL.Path == "/api/v1/services/orders/interfaces" && r.URL.RawQuery == "environment=staging" {
			fmt.Fprint(w, `{"interfaces":[]}`)
			return
		}
		writes.Add(1)
		if r.Method != "POST" || r.URL.Query().Get("view") != "brief" || r.URL.Query().Get("environment") != "staging" {
			t.Errorf("unexpected write %s", r.URL)
		}
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/api/v1/services/orders/publish":
			fmt.Fprint(w, `{"action":"published","contracts":[{"id":"c1","interface_id":"i","raw_spec":"secret","operations":[{"key":"secret"}]}]}`)
		case "/api/v1/changesets/pending/acknowledge":
			fmt.Fprint(w, `{"acknowledgment_id":"a1","changeset":{"id":"pending","status":"pending","title":"secret","changes":[{"raw_spec":"secret"}]}}`)
		case "/api/v1/changesets/mismatch/acknowledge":
			fmt.Fprint(w, `{"acknowledgment_id":"a2","changeset":{"id":"different","status":"pending"}}`)
		default:
			t.Errorf("unexpected path %s", r.URL)
		}
	}))
	defer srv.Close()
	t.Setenv("TESSERA_URL", srv.URL)
	raw, err := runCLI(t, "publish", "--service", "orders", "--environment", "staging", "--spec", "schema.graphql", "-f", "brief")
	var p coordinator.PublicationBrief
	if err != nil || json.Unmarshal([]byte(raw), &p) != nil || len(p.Contracts) != 1 || p.Contracts[0].ID != "c1" || strings.Contains(raw, "secret") {
		t.Fatal(err, raw)
	}
	ack := func(id string) (string, error) {
		return runCLI(t, "changeset", "ack", id, "--consumer", "reader", "--response", "blocked", "--environment", "staging", "-f", "brief")
	}
	raw, err = ack("pending")
	var a coordinator.ResponseBrief
	if err != nil || json.Unmarshal([]byte(raw), &a) != nil || a.AcknowledgmentID != "a1" || a.PublicationReceipt != nil || strings.Contains(raw, "secret") {
		t.Fatal(err, raw)
	}
	if raw, err = ack("mismatch"); err == nil || raw != "" || !strings.Contains(err.Error(), "before retrying") {
		t.Fatal(err, raw)
	}
	if _, err = runCLI(t, "changeset", "show", "pending", "-f", "brief"); err == nil {
		t.Fatal("unexpected brief command")
	}
	if writes.Load() != 3 {
		t.Fatal(writes.Load())
	}
}
