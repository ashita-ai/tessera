package cli

import (
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/ashita-ai/tessera/internal/api"
	"github.com/ashita-ai/tessera/internal/config"
	"github.com/ashita-ai/tessera/internal/coordinator"
	"github.com/ashita-ai/tessera/internal/domain"
	"github.com/ashita-ai/tessera/internal/localreview"
	"github.com/ashita-ai/tessera/internal/store/sqlstore"
)

func TestPinnedSubmission(t *testing.T) {
	p := newRangeFixture(t)
	t.Chdir(p.dir)
	ctx := t.Context()
	st, err := sqlstore.Open(ctx, "sqlite://:memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	svc := &domain.Service{Name: "orders"}
	if err := st.CreateService(ctx, svc); err != nil {
		t.Fatal(err)
	}
	reg := newEngineRegistry()
	s := httptest.NewServer(api.NewServer(config.Config{AuthDisabled: true}, st, reg, coordinator.New(st, reg, nil, false), nil, nil, nil, nil))
	defer s.Close()
	t.Setenv("TESSERA_URL", s.URL)
	const path = "api/schema.graphql"
	const original = "type Query { id: ID }"
	const expanded = "type Query { id: ID name: String }"
	p.write(path, original+"\n")
	unrelated := p.save()
	p.write(path, original)
	base := p.save()
	p.write(path, expanded)
	head := p.save()
	p.write(path, "not valid GraphQL")
	run := func(verb string, args ...string) (string, error) {
		t.Helper()
		return runCLI(t, append([]string{verb, "--service", svc.ID, "--spec", path, "--interface", "public", "-f", "brief"}, args...)...)
	}
	var first coordinator.PublicationBrief
	raw, err := run("publish", "--head", base)
	if err != nil || json.Unmarshal([]byte(raw), &first) != nil || len(first.Contracts) != 1 || first.Contracts[0].Commit != base {
		t.Fatal(err, raw)
	}
	for _, args := range [][]string{{"--head", ""}, {"--head", "invalid"}, {"--base", "--all", "--head", head}, {"--base", base, "--expect-initial", "--head", head}, {"--base", unrelated, "--head", head}, {"--base", base}} {
		if out, err := run("check", args...); err == nil || out != "" {
			t.Fatal("unchecked input", args, err, out)
		}
	}
	raw, err = run("check", "--base", "HEAD^1", "--head", "HEAD", "--expected-contract-id", first.Contracts[0].ID)
	var result struct {
		coordinator.CheckBrief
		inputRevisions
	}
	if err != nil || json.Unmarshal([]byte(raw), &result) != nil || result.Base != base || result.Head != head || len(result.Interfaces) != 1 || !result.Safe {
		t.Fatal(err, raw)
	}
	digest := func(raw string) string { return fmt.Sprintf("%x", sha256.Sum256([]byte(raw))) }
	if i := result.Interfaces[0]; i.BaselineSourceSHA256 != digest(original) || i.SourceSHA256 != digest(expanded) {
		t.Fatal(result)
	}
	// With only --base, the candidate still comes from the working tree.
	p.write(path, expanded+"\n")
	raw, err = run("check", "--base", base)
	var working struct {
		coordinator.CheckBrief
		inputRevisions
	}
	if err != nil || json.Unmarshal([]byte(raw), &working) != nil || working.Base != base || working.Head != "" ||
		len(working.Interfaces) != 1 || working.Interfaces[0].SourceSHA256 != digest(expanded+"\n") || working.Token == result.Token {
		t.Fatal(err, raw)
	}
	// Move HEAD after the check. The selected SHA still refers to the reviewed source.
	p.save()
	for _, args := range [][]string{{"--head", "HEAD"}, {"--head", head, "--commit-sha", base}, {"--head", unrelated}} {
		if out, err := run("publish", append(args, "--check-token", result.Token)...); err == nil || out != "" {
			t.Fatal(args, err, out)
		}
	}
	raw, err = run("publish", "--head", head, "--check-token", result.Token)
	var next coordinator.PublicationBrief
	if err != nil || json.Unmarshal([]byte(raw), &next) != nil || len(next.Contracts) != 1 || next.Receipt == nil || next.Contracts[0].Commit != head {
		t.Fatal(err, raw)
	}
	id := next.Contracts[0].ID
	exported, err := runCLI(t, "release", "show", "--contract", id, "-f", "json")
	if err != nil {
		t.Fatal(err)
	}
	p.write("receipt.json", exported)
	verify := func(args ...string) error {
		_, err := runCLI(t, append([]string{"release", "verify", "--contract", id, "--file", "receipt.json", "--sha256", next.Receipt.SHA256, "--from-contract", first.Contracts[0].ID}, args...)...)
		return err
	}
	if err := verify("--head", head, "--spec", path); err != nil {
		t.Fatal(err)
	}
	for _, args := range [][]string{{"--head", base, "--spec", path}, {"--head", head}, {"--head", head, "--spec", path, "--commit", base}, {"--head", head, "--spec", "receipt.json"}} {
		if verify(args...) == nil {
			t.Fatal(args)
		}
	}
}

func TestContractAtUsesOnlyPinnedImports(t *testing.T) {
	p := newRangeFixture(t)
	t.Chdir(p.dir)
	ctx := t.Context()
	const entry = "app/api/orders.proto"
	const schema = "app/api/shared.proto"
	p.write(entry, `syntax = "proto3"; import "shared.proto"; service Orders { rpc Get(Item) returns (Item); }`)
	without := p.save()
	p.write(schema, `syntax = "proto3"; message Item { string value = 1; }`)
	with := p.save()
	raw, err := os.ReadFile(entry)
	if err != nil {
		t.Fatal(err)
	}
	expected, err := submissionSource(domain.ProtocolGRPC, entry, raw)
	if err != nil {
		t.Fatal(err)
	}
	p.write(schema, `syntax = "proto3"; message Item { string changed = 2; }`)
	p.write(entry, "broken")
	got, proto, err := localreview.ContractAt(ctx, ".", with, entry, "")
	if err != nil || proto != domain.ProtocolGRPC || got != expected || !strings.Contains(got, "value") {
		t.Fatal(err, proto, got)
	}
	for _, path := range []string{entry, "../outside.proto", filepath.Join(p.dir, entry), "missing.proto"} {
		if _, _, err := localreview.ContractAt(ctx, ".", without, path, ""); err == nil {
			t.Fatal(path)
		}
	}
	if _, _, err := localreview.ContractAt(ctx, ".", with, "app/api/orders.proto", ""); err != nil {
		t.Fatal(err)
	}
	t.Chdir(filepath.Join(p.dir, "app"))
	if _, _, err := localreview.ContractAt(ctx, ".", with, "api/orders.proto", ""); err != nil {
		t.Fatal(err)
	}
}
