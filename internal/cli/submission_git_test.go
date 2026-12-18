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
	if err := verify("--spec", "wrong-file", "--spec", path, "--head", head); err == nil {
		t.Fatal("silently ignored the first --spec")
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

func TestPublicationSourceSelection(t *testing.T) {
	p := newRangeFixture(t)
	t.Chdir(p.dir)
	ctx := t.Context()
	st, err := sqlstore.Open(ctx, "sqlite://:memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	reg := newEngineRegistry()
	c := coordinator.New(st, reg, nil, false)
	server := httptest.NewServer(api.NewServer(config.Config{AuthDisabled: true}, st, reg, c, nil, nil, nil, nil))
	defer server.Close()
	t.Setenv("TESSERA_URL", server.URL)
	if err := st.CreateService(ctx, &domain.Service{ID: "catalog", Name: "catalog"}); err != nil {
		t.Fatal(err)
	}
	const path = "shop=api.graphql"
	const query = "type Query { id: ID }"
	const other = "type Query { currency: String }"
	p.write(path, query)
	p.write("account.graphql", other)
	head := p.save()
	pub, err := c.Publish(ctx, coordinator.PublishInput{ServiceID: "catalog", CommitSHA: head, Interfaces: []coordinator.InterfaceSubmission{
		{InterfaceName: "shop", Protocol: domain.ProtocolGraphQL, RawSpec: query},
		{InterfaceName: "account", Protocol: domain.ProtocolGraphQL, RawSpec: other},
	}})
	if err != nil || len(pub.Contracts) != 2 || pub.Receipt == nil {
		t.Fatal(pub, err)
	}
	id := pub.Contracts[0].ID
	body, err := runCLI(t, "release", "show", "--contract", id, "-f", "json")
	if err != nil {
		t.Fatal(err)
	}
	p.write("receipt.json", body)
	for _, args := range [][]string{
		{"release", "gate", "--service", "catalog", "--environment", "production"},
		{"release", "verify", "--file", "receipt.json"},
	} {
		t.Run(args[1], func(t *testing.T) {
			base := append(args, "--contract", id, "--sha256", pub.Receipt.SHA256, "--initial-interface", "account", "--initial-interface", "shop", "-f", "json")
			run := func(ok bool, flags ...string) {
				t.Helper()
				out, err := runCLI(t, append(base, flags...)...)
				if !ok {
					if err == nil || out != "" {
						t.Fatal(flags, err, out)
					}
					return
				}
				var result struct {
					Checked []string `json:"checked_interfaces"`
				}
				if err != nil || json.Unmarshal([]byte(out), &result) != nil {
					t.Fatal(flags, err, out)
				}
				if len(flags) == 0 && len(result.Checked) != 0 || len(flags) > 0 && strings.Join(result.Checked, ",") != "account,shop" {
					t.Fatal(flags, result)
				}
			}
			p.write("account.graphql", other)
			run(true)
			valid := []string{"--spec", "account=account.graphql", "--spec", "shop=" + path}
			run(true, valid...)
			run(false, "--spec", path)
			run(false, "--spec", "account.graphql", "--spec", path)
			run(false, "--spec", "shop="+path)
			run(false, "--spec", "shop="+path, "--spec", "shop="+path)
			run(false, "--spec", "shop=account.graphql", "--spec", "account="+path)
			run(false, "--spec", "shop="+path, "--spec", "unknown=account.graphql")
			p.write("account.graphql", other+"\n")
			run(false, valid...)
			run(true, append(valid, "--head", head)...)
		})
	}
}

func TestPinnedManifest(t *testing.T) {
	p := newRangeFixture(t)
	t.Chdir(p.dir)
	st, err := sqlstore.Open(t.Context(), "sqlite://:memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	reg := newEngineRegistry()
	c := coordinator.New(st, reg, nil, false)
	server := httptest.NewServer(api.NewServer(config.Config{AuthDisabled: true}, st, reg, c, nil, nil, nil, nil))
	defer server.Close()
	t.Setenv("TESSERA_URL", server.URL)
	if err := st.CreateService(t.Context(), &domain.Service{ID: "shop", Name: "shop"}); err != nil {
		t.Fatal(err)
	}

	const path = "contracts/tessera.yml"
	const header = "service: shop\nenvironment: production\ninterfaces:\n"
	const account = "  - name: account\n    spec: account.graphql\n"
	const before = "  - name: shop\n    spec: old.graphql\n"
	const after = "  - name: shop\n    spec: new.graphql\n"
	p.write(path, header+before+account)
	p.write("contracts/old.graphql", "type Query { item: ID }")
	p.write("contracts/account.graphql", "type Query { receipt: String }")
	base := p.save()
	p.write(path, header+account+after)
	p.write("contracts/new.graphql", "type Query { item: ID added: ID }")
	head := p.save()

	run := func(verb string, flags ...string) string {
		t.Helper()
		out, err := runCLI(t, append([]string{verb, "--manifest", path, "-f", "brief"}, flags...)...)
		if err != nil {
			t.Fatal(out, err)
		}
		return out
	}
	var initial coordinator.PublicationBrief
	if err := json.Unmarshal([]byte(run("publish", "--head", base)), &initial); err != nil || len(initial.Contracts) != 2 {
		t.Fatal(initial, err)
	}
	working := run("check", "--base", base)
	// Neither the manifest nor a sibling spec in the working tree may
	// change what gets compared or submitted from the selected commit.
	p.write(path, "no interfaces")
	p.write("contracts/account.graphql", "unrelated")
	var pinned, local coordinator.CheckBrief
	check := run("check", "--base", base, "--head", head)
	if json.Unmarshal([]byte(check), &pinned) != nil || json.Unmarshal([]byte(working), &local) != nil || local.Token != pinned.Token || len(pinned.Interfaces) != 2 || !pinned.Safe {
		t.Fatal(check)
	}
	if a, b := pinned.Interfaces[0], pinned.Interfaces[1]; a.Name != "account" || a.SourceSHA256 != a.BaselineSourceSHA256 || b.Name != "shop" || b.SourceSHA256 == b.BaselineSourceSHA256 {
		t.Fatal(pinned.Interfaces)
	}
	if out, err := runCLI(t, "check", "--manifest", path, "--head", head, "--base", head); err == nil || !strings.Contains(err.Error(), "shop") || out != "" {
		t.Fatal("ignored second baseline", out, err)
	}
	for _, manifest := range []string{
		header + account, header + account + account,
		strings.Replace(header, "production", "staging", 1) + account + after,
		strings.Replace(header, "shop", "other", 1) + account + after,
		header + account + strings.Replace(after, "new.graphql", "../../outside.graphql", 1),
		header + account + strings.Replace(after, "new.graphql", "missing.graphql", 1),
	} {
		p.write(path, manifest)
		bad := p.save()
		if out, err := runCLI(t, "check", "--manifest", path, "--base", base, "--head", bad); err == nil || out != "" {
			t.Fatal("accepted", manifest, out)
		}
	}
	var result coordinator.PublicationBrief
	if err := json.Unmarshal([]byte(run("publish", "--head", head, "--check-token", pinned.Token)), &result); err != nil || len(result.Contracts) != 1 || result.Contracts[0].Interface != initial.Contracts[0].Interface || result.Contracts[0].Commit != head {
		t.Fatal(result, err)
	}
}

func TestTrackedTextAtLiteralPath(t *testing.T) {
	p := newRangeFixture(t)
	p.write("docs/[v1].yaml", "literal")
	p.write("docs/v.yaml", "other")
	p.write("docs/--option", "dash")
	p.write("docs/invalid.yaml", "\xff")
	sha := p.save()
	dir := filepath.Join(p.dir, "docs")
	for file, want := range map[string]string{"[v1].yaml": "literal", "--option": "dash"} {
		got, err := localreview.TrackedTextAt(t.Context(), dir, sha, file)
		if err != nil || got != want {
			t.Fatal(file, got, err)
		}
	}
	for _, file := range []string{"../docs/v.yaml", "invalid.yaml", "*.yaml", ":(glob)*", "missing.yaml"} {
		if _, err := localreview.TrackedTextAt(t.Context(), dir, sha, file); err == nil {
			t.Fatal("accepted", file)
		}
	}
}
