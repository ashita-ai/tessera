package mcp

import (
	"bytes"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/ashita-ai/tessera/internal/coordinator"
	"github.com/ashita-ai/tessera/internal/domain"
	"github.com/ashita-ai/tessera/internal/engine"
	graphqlengine "github.com/ashita-ai/tessera/internal/engine/graphql"
	"github.com/ashita-ai/tessera/internal/store/sqlstore"
)

func TestSpecOnlyCheckPreservesGuarantees(t *testing.T) {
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
	c := coordinator.New(st, engine.NewRegistry(graphqlengine.New()), nil, false)
	_, err = c.Publish(ctx, coordinator.PublishInput{ServiceID: svc.ID, Interfaces: []coordinator.InterfaceSubmission{{
		InterfaceName: "api", Protocol: domain.ProtocolGraphQL, RawSpec: "type Query { id: ID }", Guarantees: &domain.ServiceGuarantees{AuthScheme: "bearer"},
	}}})
	if err != nil {
		t.Fatal(err)
	}
	s := NewServer(st, c, time.Hour)
	const input = `{"jsonrpc":"2.0","method":"tools/call","id":1,"params":{"name":"tessera_check_contract","arguments":{"service":"orders","interface_name":"api","protocol":"graphql","raw_spec":"type Query { id: ID }"}}}`
	var out bytes.Buffer
	if err := s.ServeStdio(ctx, strings.NewReader(input), &out, nil); err != nil {
		t.Fatal(err)
	}
	var response struct {
		Result struct{ Content []struct{ Text string } }
	}
	if err := json.Unmarshal(out.Bytes(), &response); err != nil || len(response.Result.Content) != 1 {
		t.Fatalf("unexpected response %s", out.String())
	}
	var check coordinator.CheckResult
	if err := json.Unmarshal([]byte(response.Result.Content[0].Text), &check); err != nil || !check.SafeToShip || len(check.Changes) != 1 || len(check.Changes[0].Diff.Changes) != 0 || check.Changes[0].Guarantees == nil {
		t.Fatalf("spec-only check changed guarantees: %s", out.String())
	}
}
