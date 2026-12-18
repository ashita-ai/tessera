package cli

import (
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/ashita-ai/tessera/internal/api"
	"github.com/ashita-ai/tessera/internal/config"
	"github.com/ashita-ai/tessera/internal/coordinator"
	"github.com/ashita-ai/tessera/internal/domain"
	"github.com/ashita-ai/tessera/internal/store/sqlstore"
)

func TestBuildReviewCLI(t *testing.T) {
	p := newRangeFixture(t)
	t.Chdir(p.dir)
	ctx := t.Context()
	st, err := sqlstore.Open(ctx, "sqlite://:memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	reg := newEngineRegistry()
	srv := httptest.NewServer(api.NewServer(config.Config{AuthDisabled: true}, st, reg, coordinator.New(st, reg, nil, false), nil, nil, nil, nil))
	defer srv.Close()
	t.Setenv("TESSERA_URL", srv.URL)
	for _, name := range []string{"shop", "buyer"} {
		if err := st.CreateService(ctx, &domain.Service{ID: name, Name: name}); err != nil {
			t.Fatal(err)
		}
	}
	cli := func(v any, args ...string) {
		t.Helper()
		raw, err := runCLI(t, append(args, "-f", "json")...)
		if err != nil || v != nil && json.Unmarshal([]byte(raw), v) != nil {
			t.Fatal(args, err, raw)
		}
	}
	p.write("schema.graphql", "type Query { order: String }")
	base := p.save()
	p.write("implementation.txt", "candidate")
	head := p.save()
	p.write("schema.graphql", "not valid GraphQL")
	opts := []string{"--spec", "schema.graphql", "--service", "shop", "--interface", "api"}
	var initial coordinator.PublishResult
	cli(&initial, append([]string{"publish", "--head", base}, opts...)...)
	var dep domain.ServiceDependency
	cli(&dep, "dependency", "declare", "--producer", "shop", "--consumer", "buyer", "--interface", initial.Contracts[0].InterfaceID, "--operation", "Query.order")
	cli(nil, "dependency", "condition", dep.ID, "--trigger", "operation_change", "--if-updated-at", dep.UpdatedAt.Format(time.RFC3339Nano))
	opts = append(opts, "--review-build", "--head", "HEAD", "-f", "brief")
	raw, err := runCLI(t, append([]string{"check", "--base", base}, opts...)...)
	var brief coordinator.CheckBrief
	if !errors.Is(err, ErrReviewRequired) || json.Unmarshal([]byte(raw), &brief) != nil || !brief.Proposal || brief.ReviewedCommit != head || len(brief.Interfaces) != 1 || !brief.Interfaces[0].ReviewBuild {
		t.Fatal(err, raw)
	}
	raw, err = runCLI(t, append([]string{"publish", "--check-token", brief.Token}, opts...)...)
	if err != nil || !strings.Contains(raw, "proposal_created") {
		t.Fatal(err, raw)
	}
	p.write("schema.graphql", "type Query { order: String }")
	p.write("implementation.txt", "different")
	p.save()
	if out, err := runCLI(t, append([]string{"publish", "--check-token", brief.Token}, opts...)...); !agreementErrorCode(err, "CHECK_STALE") {
		t.Fatal(err, out)
	}
}

func TestBuildReviewRejectsLegacyServer(t *testing.T) {
	p := newRangeFixture(t)
	t.Chdir(p.dir)
	p.write("schema.graphql", "type Query { order: String }")
	p.save()
	var writes atomic.Int32
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasSuffix(r.URL.Path, "/publish") {
			writes.Add(1)
		}
		_ = json.NewEncoder(w).Encode(coordinator.CheckResult{CheckToken: strings.Repeat("a", 64), SafeToShip: true})
	}))
	defer s.Close()
	t.Setenv("TESSERA_URL", s.URL)
	for _, verb := range []string{"check", "publish"} {
		args := []string{verb, "--spec", "schema.graphql", "--service", "shop", "--interface", "api", "--review-build"}
		if _, err := runCLI(t, args...); err == nil || !strings.Contains(err.Error(), "requires --head") {
			t.Fatal(err)
		}
		if _, err := runCLI(t, append(args, "--head", "HEAD")...); err == nil || !strings.Contains(err.Error(), "did not confirm") {
			t.Fatal(err)
		}
	}
	if writes.Load() != 0 {
		t.Fatal("mutation sent without server confirmation")
	}
}
