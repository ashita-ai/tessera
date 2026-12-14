package openapi_test

import (
	"strings"
	"testing"

	"github.com/ashita-ai/tessera/internal/domain"
	"github.com/ashita-ai/tessera/internal/engine"
	"github.com/ashita-ai/tessera/internal/engine/openapi"
)

func TestEscapedUnicodeInJSON(t *testing.T) {
	raw := `{"openapi":"3.1.0","info":{"title":"\uD83D\uDE80 \\ud83d\\ude80 \\\ud83d\ude80"},"paths":{"/\ud83d\ude80":{"get":{"responses":{}}}}}`
	parsed, err := openapi.New().Parse(raw)
	if err != nil {
		t.Fatal(err)
	}
	if parsed.Title != `🚀 \ud83d\ude80 \🚀` || parsed.SpecHash != engine.HashSpec(raw) ||
		len(parsed.Operations) != 1 || parsed.Operations[0].Key != "GET /🚀" {
		t.Fatalf("unexpected document: %+v", parsed)
	}
	literal := strings.Replace(raw, `/\ud83d\ude80`, "/🚀", 1)
	if diff := compareSchemas(t, raw, literal, domain.CompatFull); len(diff.Changes) != 0 {
		t.Fatalf("wire-equivalent paths changed: %+v", diff.Changes)
	}
}

func TestUnicodeEscapesPreserveValidation(t *testing.T) {
	for _, raw := range []string{
		`{"openapi":"3.1.0","paths":{"/🚀":{},"/\ud83d\ude80":{}}}`,
		`{"openapi":"3.1.0","info":{"title":"\ud83d"}}`,
		`{"openapi":"3.1.0","info":{"title":"\ude80\ud83d"}}`,
	} {
		if _, err := openapi.New().Parse(raw); err == nil {
			t.Errorf("accepted invalid document %s", raw)
		}
	}
	raw := "openapi: 3.1.0\ninfo:\n  title: '\\ud83d\\ude80'\n"
	parsed, err := openapi.New().Parse(raw)
	if err != nil || parsed.Title != `\ud83d\ude80` {
		t.Fatalf("changed single-quoted YAML scalar: %+v, %v", parsed, err)
	}
}

func TestDocumentRequiresOneCompleteContract(t *testing.T) {
	const valid = "openapi: 3.1.0\npaths: {}\n"
	for _, raw := range []string{
		valid + "---\n" + valid,
		valid + "---\n[",
		`{"openapi":"3.1.0","paths":{}},"info":{`,
		`{"openapi":"3.1.0","paths":{}} {"paths":{}}`,
	} {
		if _, err := openapi.New().Parse(raw); err == nil {
			t.Errorf("accepted trailing content: %s", raw)
		}
		if _, err := openapi.New().Diff(valid, raw, domain.CompatBackward); err == nil {
			t.Errorf("compared only the first document: %s", raw)
		}
	}
	if _, err := openapi.New().Parse("---\n" + valid + "...\n# end of API\n"); err != nil {
		t.Fatalf("single YAML document with explicit terminator: %v", err)
	}
}
