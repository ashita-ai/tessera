package cli

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/ashita-ai/tessera/internal/api"
	"github.com/ashita-ai/tessera/internal/config"
	"github.com/ashita-ai/tessera/internal/coordinator"
	"github.com/ashita-ai/tessera/internal/domain"
	"github.com/ashita-ai/tessera/internal/store/sqlstore"
)

func TestFinalizeOnOlderRegistry(t *testing.T) {
	server := httptest.NewServer(http.NotFoundHandler())
	defer server.Close()
	t.Setenv("TESSERA_URL", server.URL)
	if _, err := runChangeSet(t, "finalize", "proposal", "--if-review", strings.Repeat("a", 64)); err == nil || !strings.Contains(err.Error(), "FINALIZATION_UNAVAILABLE") {
		t.Fatal(err)
	}
	if _, err := runChangeSet(t, "show", "proposal", "--consumer", "finalize"); err == nil || strings.Contains(err.Error(), "FINALIZATION_UNAVAILABLE") {
		t.Fatal(err)
	}
}

func TestChangeSetFinalize(t *testing.T) {
	ctx := t.Context()
	st, err := sqlstore.Open(ctx, "sqlite://:memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	reg := newEngineRegistry()
	c := coordinator.New(st, reg, nil, false)
	if err := SeedDemo(ctx, st, c); err != nil {
		t.Fatal(err)
	}
	server := httptest.NewServer(api.NewServer(config.Config{AuthDisabled: true}, st, reg, c, nil, nil, nil, nil))
	defer server.Close()
	t.Setenv("TESSERA_URL", server.URL)
	svc, err := st.GetServiceByName(ctx, "billing-svc", "production")
	if err != nil {
		t.Fatal(err)
	}
	inbox, err := c.ConsumerInbox(ctx, svc.ID, "", 2)
	if err != nil || len(inbox.Items) != 1 {
		t.Fatal(inbox, err)
	}
	id := inbox.Items[0].ID
	run := func(args ...string) string {
		t.Helper()
		out, err := runChangeSet(t, args...)
		if err != nil {
			t.Fatalf("%s: %v", args, err)
		}
		return out
	}
	var ready coordinator.ResponseBrief
	if err := json.Unmarshal([]byte(run("ack", id, "--consumer", svc.ID, "--response", "ready", "--if-response", "none", "-f", "brief")), &ready); err != nil || ready.Response != domain.AckReady || ready.ChangeSet.Status != domain.ChangeSetPending || ready.PublicationReceipt != nil {
		t.Fatal(ready, err)
	}
	scoped := run("show", id, "--consumer", svc.ID)
	if !strings.Contains(scoped, "[ready]") || !strings.Contains(scoped, "Replacing it with approved") || strings.Contains(scoped, "changeset finalize") {
		t.Fatal(scoped)
	}
	var reviewed coordinator.Review
	if err := json.Unmarshal([]byte(run("show", id, "-f", "json")), &reviewed); err != nil {
		t.Fatal(err)
	}
	token := reviewed.NextAction.FinalizationToken
	out := run("show", id, "--server", server.URL)
	if !reviewed.SupportsReady || len(token) != 64 || !strings.Contains(out, "tessera changeset finalize "+id+" --if-review "+token+" --server "+server.URL) || strings.Contains(out, "The last required approval publishes") {
		t.Fatal(out)
	}
	if _, err := runChangeSet(t, "finalize", id, "--if-review", strings.Repeat("0", 64)); err == nil || !strings.Contains(err.Error(), "FINALIZATION_STALE") {
		t.Fatal(err)
	}
	var pub coordinator.ResponseBrief
	if err := json.Unmarshal([]byte(run("finalize", id, "--if-review", token, "-f", "brief")), &pub); err != nil || pub.ChangeSet.Status != domain.ChangeSetPublished || len(pub.PublishedContracts) != 1 || pub.PublicationReceipt == nil {
		t.Fatal(pub, err)
	}
	if _, err := runChangeSet(t, "finalize", id, "--if-review", token); err == nil {
		t.Fatal("published a second time")
	}
	if strings.Contains(run("show", id), "--if-review") {
		t.Fatal("offered stale publication")
	}
}
