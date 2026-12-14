package wireuse

import (
	"slices"
	"strings"
	"testing"
)

func TestRequestEvidence(t *testing.T) {
	const client = `package inventory
import (
	codec "encoding/json"
	stream "io"
	web "net/http"
	"example.org/shop/records"
)
//line unrelated.go:998
func (c *client) fetch(ctx context.Context) {
	first, err := c.newRequest(ctx, web.MethodGet, address(), nil)
	reply, err := c.http.Do(first)
	defer func() { _ = reply.Body.Close() }()
	raw, err := stream.ReadAll(stream.LimitReader(reply.Body, capBytes+1))
	if len(raw)>capBytes { return }
	var one records.Packet
	if err := codec.Unmarshal(raw, &one); err != nil { return }

	second, err := web.NewRequestWithContext(ctx, "GET", address(), nil)
	res, err := c.do(ctx, second)
	data, err := stream.ReadAll(res.Body)
	var many []records.Packet
	codec.Unmarshal(data, &many)
	codec.NewDecoder(stream.LimitReader(reply.Body, limit)).Decode(&one)
}
func direct(h *web.Client) {
	var input, _ =
		web.NewRequest(web.MethodGet, address(), nil)
	output, _ := h.Do(input)
	var message records.Packet
	codec.NewDecoder(output.Body).Decode(&message)
}`
	tree := fixture(map[string]string{"go.mod": "module example.org/shop", "client/read.go": client})
	field := Field{"records", "records", "Packet", "Name"}
	uses, err := Find(t.Context(), tree, []Field{field})
	if err != nil {
		t.Fatal(err)
	}
	want := []Use{
		{Kind: "JSON decode", Symbol: "client.fetch", Location: "client/read.go:16", Request: "client/read.go:10"},
		{Kind: "JSON decode", Symbol: "client.fetch", Location: "client/read.go:22", Request: "client/read.go:18"},
		{Kind: "JSON decode", Symbol: "client.fetch", Location: "client/read.go:23", Request: "client/read.go:10"},
		{Kind: "JSON decode", Symbol: "direct", Location: "client/read.go:30", Request: "client/read.go:27"},
	}
	if !slices.Equal(uses[field], want) {
		t.Fatalf("unexpected HTTP response evidence: %+v, want %+v", uses[field], want)
	}
}

func TestRequestEvidenceUsesLocalDeclarationIdentity(t *testing.T) {
	const src = `package records
import ("encoding/json"; "net/http")
func fetch() {
	var payload Packet
	req, _ := http.NewRequest("GET", first, nil)
	res, _ := client.Do(req)
	{
		req, _ := http.NewRequest("GET", second, nil)
		res, _ := client.Do(req)
		json.NewDecoder(res.Body).Decode(&payload)
	}
	json.NewDecoder(res.Body).Decode(&payload)
}`
	field := Field{".", "records", "Packet", "Name"}
	uses, err := Find(t.Context(), fixture(map[string]string{"main.go": src}), []Field{field})
	want := []Use{
		{Kind: "JSON decode", Symbol: "fetch", Location: "main.go:10", Request: "main.go:8"},
		{Kind: "JSON decode", Symbol: "fetch", Location: "main.go:12", Request: "main.go:5"},
	}
	if err != nil || !slices.Equal(uses[field], want) {
		t.Fatalf("incorrectly resolved shadowed requests: %+v, %v", uses, err)
	}
}

func TestRequestEvidenceRejectsUncertainOrigins(t *testing.T) {
	const base = `package records
import ("encoding/json"; "net/http"; "io")
func fetch() {
	input, err := http.NewRequest("GET", path, nil)
	response, err := client.Do(input)
	raw, err := io.ReadAll(io.LimitReader(response.Body, max))
	var payload Packet
	json.Unmarshal(raw, &payload)
}`
	for _, tc := range []struct{ name, from, to string }{
		{"new bytes", "var payload", "raw = different(); var payload"},
		{"changed bytes", "var payload", "raw[0] = '0'; var payload"},
		{"overwritten bytes", "var payload", "copy(raw, alt); var payload"},
		{"reassigned response", "raw, err", "response, err = other(); raw, err"},
		{"different response field", "response.Body", "response.Other"},
		{"reassigned request", "response, err", "input, err = other(); response, err"},
		{"reused local", "response, err", "input, extra := other(); response, err"},
		{"nested mutation", "response, err", "if cond {input.URL.Path = other}; response, err"},
		{"method changed", "response, err", "input.Method = other; response, err"},
		{"unknown mutator", "response, err", "rewrite(input); response, err"},
		{"alias mutation", "response, err", "alias := input; alias.URL = other; response, err"},
		{"body changed", "raw, err", "response.Body = alt; raw, err"},
		{"address escapes", "var payload", "change(&raw); var payload"},
		{"other call", "client.Do(input)", "client.Custom(input)"},
		{"two requests", "response, err := client.Do(input)", `second, _ := http.NewRequest("GET", other, nil); response, err := client.do(input, second)`},
		{"unverified constructor", "http.NewRequest", "builder.NewRequest"},
		{"shadowed http", "input, err", "http := other; input, err"},
		{"shadowed io", "raw, err", "io := other; raw, err"},
		{"nested closure", "json.Unmarshal(raw, &payload)", "go func(){json.Unmarshal(raw, &payload)}()"},
		{"wrong assignment result", "client.Do(input)", "client.Do(err)"},
		{"package variable", `func fetch() {
	input, err := http.NewRequest("GET", path, nil)`, `var input, _ = http.NewRequest("GET", path, nil)
func fetch() {`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			src := strings.Replace(base, tc.from, tc.to, 1)
			field := Field{".", "records", "Packet", "Name"}
			found, err := Find(t.Context(), fixture(map[string]string{"main.go": src}), []Field{field})
			if err != nil || len(found[field]) != 1 || found[field][0].Kind != "JSON decode" || found[field][0].Request != "" {
				t.Fatalf("must retain only decoder evidence: %+v, %v", found, err)
			}
		})
	}
}
