package cli

import (
	"encoding/json"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/ashita-ai/tessera/internal/api"
	"github.com/ashita-ai/tessera/internal/config"
	"github.com/ashita-ai/tessera/internal/coordinator"
	"github.com/ashita-ai/tessera/internal/domain"
	"github.com/ashita-ai/tessera/internal/store"
	"github.com/ashita-ai/tessera/internal/store/sqlstore"
)

func TestCLIRebaseStaleDemo(t *testing.T) {
	ctx := t.Context()
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	st, err := sqlstore.Open(ctx, "sqlite://:memory:")
	must(err)
	defer st.Close()
	reg := newEngineRegistry()
	c := coordinator.New(st, reg, nil, false)
	must(SeedDemo(ctx, st, c))
	srv := httptest.NewServer(api.NewServer(config.Config{AuthDisabled: true}, st, reg, c, nil, nil, nil, nil))
	defer srv.Close()
	t.Setenv("TESSERA_URL", srv.URL)
	list, err := st.ListChangeSets(ctx, store.ChangeSetFilter{Status: domain.ChangeSetPending})
	must(err)
	old := list[0]
	ch := old.Changes[0]
	active, err := st.GetActiveContract(ctx, ch.InterfaceID)
	must(err)
	updated := strings.Replace(active.RawSpec, "1.0.0", "1.0.1", 1) + "x-release: stable\n"
	res, err := c.Publish(ctx, coordinator.PublishInput{ServiceID: old.ServiceID, Interfaces: []coordinator.InterfaceSubmission{{
		InterfaceName: ch.InterfaceName, Protocol: ch.Protocol, RawSpec: updated, PreserveGuarantees: true,
	}}})
	must(err)
	run := func(args ...string) string {
		t.Helper()
		out, err := runChangeSet(t, append([]string{"rebase", old.ID}, args...)...)
		must(err)
		return out
	}
	if text := run(); !strings.Contains(text, "/info/version") || !strings.Contains(text, "--choices") || strings.Contains(text, "--apply") {
		t.Fatal(text)
	}
	name := filepath.Join(t.TempDir(), "choices.json")
	for _, bad := range []string{`{}`, `null`, `{"unknown":{}} {}`, `{"orders-http":{"active_contract_id":"a","mistake":"active"}}`} {
		must(os.WriteFile(name, []byte(bad), 0600))
		if _, err := runChangeSet(t, "rebase", old.ID, "--choices", name); err == nil {
			t.Errorf("accepted %s", bad)
		}
	}
	choices := coordinator.RebaseChoices{ch.InterfaceName: {ActiveContractID: res.Contracts[0].ID, Paths: map[string]string{"/info/version": "proposed"}}}
	data, err := json.Marshal(choices)
	must(err)
	must(os.WriteFile(name, data, 0600))
	var preview coordinator.RebasePreview
	must(json.Unmarshal([]byte(run("--choices", name, "-f", "json")), &preview))
	if preview.Status != "ready" || preview.Token == "" || preview.Check == nil || !strings.Contains(preview.Check.Changes[0].RawSpec, "x-release: stable") {
		t.Fatalf("invalid preview: %+v", preview)
	}
	if out, err := runChangeSet(t, "rebase", old.ID, "--apply", preview.Token); err == nil || !strings.Contains(err.Error(), "REBASE_STALE") || out != "" {
		t.Fatalf("applied without choices: %s %v", out, err)
	}
	if text := run("--choices", name, "--apply", preview.Token, "--actor", "operator"); !strings.Contains(text, "pending review") {
		t.Fatal(text)
	}
	next, err := st.ListChangeSets(ctx, store.ChangeSetFilter{Status: domain.ChangeSetPending})
	must(err)
	if len(next) != 1 || next[0].ID == old.ID || next[0].Changes[0].RawSpec != preview.Check.Changes[0].RawSpec {
		t.Fatalf("unexpected replacement: %+v", next)
	}
}
