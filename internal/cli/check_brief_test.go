package cli

import (
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"

	"github.com/ashita-ai/tessera/internal/api"
	"github.com/ashita-ai/tessera/internal/config"
	"github.com/ashita-ai/tessera/internal/coordinator"
	"github.com/ashita-ai/tessera/internal/domain"
	"github.com/ashita-ai/tessera/internal/store"
	"github.com/ashita-ai/tessera/internal/store/sqlstore"
)

func TestCheckBriefBindsInputThroughPublication(t *testing.T) {
	t.Chdir(t.TempDir())
	ctx := t.Context()
	st, err := sqlstore.Open(ctx, "sqlite://:memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	reg := newEngineRegistry()
	c := coordinator.New(st, reg, nil, false)
	srv := httptest.NewServer(api.NewServer(config.Config{AuthDisabled: true}, st, reg, c, nil, nil, nil, nil))
	defer srv.Close()
	t.Setenv("TESSERA_URL", srv.URL)
	svc := &domain.Service{Name: "catalog"}
	if err := st.CreateService(ctx, svc); err != nil {
		t.Fatal(err)
	}
	const original = "type Query { isbn: ID! }"
	const updated = "type Query { isbn: ID! title: String }"
	write := func(spec string) {
		t.Helper()
		if err := os.WriteFile("api.graphql", []byte(spec), 0600); err != nil {
			t.Fatal(err)
		}
	}
	run := func(verb string, more ...string) (string, error) {
		t.Helper()
		return runCLI(t, append([]string{verb, "--service", svc.ID, "--spec", "api.graphql", "--interface", "public"}, more...)...)
	}
	brief := func(more ...string) coordinator.CheckBrief {
		t.Helper()
		out, err := run("check", append([]string{"--format", "brief"}, more...)...)
		var b coordinator.CheckBrief
		if err != nil || json.Unmarshal([]byte(out), &b) != nil || len(b.Interfaces) != 1 || strings.Contains(out, "type Query") || strings.Contains(out, "raw_spec") {
			t.Fatal(err, out)
		}
		return b
	}
	publish := func(b coordinator.CheckBrief) coordinator.PublishResult {
		t.Helper()
		raw, err := run("publish", "--check-token", b.Token, "-f", "json")
		var r coordinator.PublishResult
		if err != nil || json.Unmarshal([]byte(raw), &r) != nil || len(r.Contracts) != 1 || r.Receipt == nil {
			t.Fatal(err, raw)
		}
		receipt, err := c.GetReceipt(ctx, store.ReleaseLookup{ID: r.Receipt.ID})
		if err != nil {
			t.Fatal(err)
		}
		doc := receipt.Document.Interfaces[0]
		if doc.SourceSHA256 != b.Interfaces[0].SourceSHA256 || doc.BaselineContractID != b.Interfaces[0].BaselineContractID || doc.ContractID != r.Contracts[0].ID {
			t.Fatalf("%+v %+v", doc, b)
		}
		return r
	}
	write(original)
	initial := brief("--expect-initial")
	if len(initial.Missing) != 1 || initial.Interfaces[0].BaselineContractID != "" {
		t.Fatal(initial)
	}
	first := publish(initial)
	id := first.Contracts[0].ID
	write(updated)
	for _, args := range [][]string{{"--expect-initial"}, {"--expected-contract-id", "wrong"}, {"--expected-contract-id", ""}, {"--expected-contract-id", " "}, {"--expect-initial", "--require-baseline"}} {
		if out, err := run("check", args...); err == nil || out != "" {
			t.Fatal(args, out, err)
		}
	}
	edit := brief("--expected-contract-id", id, "--evidence")
	if edit.Interfaces[0].BaselineContractID != id || edit.Interfaces[0].SourceSHA256 != fmt.Sprintf("%x", sha256.Sum256([]byte(updated))) || edit.Evidence == nil || !edit.Safe {
		t.Fatal(edit)
	}
	full, err := run("check", "-f", "json")
	var res coordinator.CheckResult
	if err != nil || json.Unmarshal([]byte(full), &res) != nil || res.CheckToken != edit.Token {
		t.Fatal(full, err)
	}
	write(updated + "\n")
	if out, err := run("publish", "--check-token", edit.Token); err == nil || out != "" {
		t.Fatal("published different bytes")
	}
	write(updated)
	publish(edit)
	if out, err := run("check", "--expected-contract-id", id); err == nil || out != "" {
		t.Fatal("accepted superseded baseline")
	}
}

func TestBriefRequiresCompleteInputs(t *testing.T) {
	t.Chdir(t.TempDir())
	const raw = "type Query { id: ID }"
	if err := os.WriteFile("api.graphql", []byte(raw), 0600); err != nil {
		t.Fatal(err)
	}
	for _, mode := range []string{"legacy", "wrong_digest", "ignored_pin", "wrong_protocol", "missing_change"} {
		t.Run(mode, func(t *testing.T) {
			res := coordinator.CheckResult{SafeToShip: true, CheckToken: strings.Repeat("a", 64),
				CheckedInterfaces: []coordinator.CheckedInterface{{ReleaseInterface: coordinator.ReleaseInterface{Name: "api", ID: "interface", Protocol: domain.ProtocolGraphQL, BaselineContractID: "one", BaselineVersion: "1", Version: "2", SourceSHA256: fmt.Sprintf("%x", sha256.Sum256([]byte(raw)))}}},
				Changes:           []domain.InterfaceChange{{InterfaceName: "api", InterfaceID: "interface", Protocol: domain.ProtocolGraphQL, CurrentVersion: "1", ProposedVersion: "2", RawSpec: raw}}}
			switch mode {
			case "legacy":
				res.CheckedInterfaces = nil
			case "wrong_digest":
				res.CheckedInterfaces[0].SourceSHA256 = strings.Repeat("0", 64)
			case "ignored_pin":
				res.CheckedInterfaces[0].BaselineContractID = "two"
			case "wrong_protocol":
				res.CheckedInterfaces[0].Protocol = domain.ProtocolGRPC
			case "missing_change":
				res.Changes = nil
			}
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if !strings.HasSuffix(r.URL.Path, "/check") {
					t.Errorf("unexpected request %s", r.URL.Path)
				}
				_ = json.NewEncoder(w).Encode(res)
			}))
			defer srv.Close()
			t.Setenv("TESSERA_URL", srv.URL)
			out, err := runCLI(t, "check", "--service", "catalog", "--spec", "api.graphql", "--interface", "api", "--expected-contract-id", "one", "-f", "brief")
			if err == nil || out != "" {
				t.Fatalf("accepted %s", mode)
			}
			var problem *commandError
			if mode == "ignored_pin" && (!errors.As(err, &problem) || problem.Code != "CHECK_STALE") {
				t.Fatal(err)
			}
		})
	}
}
