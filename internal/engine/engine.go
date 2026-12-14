package engine

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"path/filepath"
	"slices"
	"strings"

	"github.com/ashita-ai/tessera/internal/domain"
)

// ParsedSpec holds protocol-normalized metadata extracted from a raw contract specification.
type ParsedSpec struct {
	Protocol   domain.Protocol
	Title      string
	Version    string
	SpecHash   string
	Operations []domain.Operation
}

// ContractEngine is the protocol-native parser and compatibility diff engine interface.
// Every protocol (OpenAPI, gRPC/Protobuf, GraphQL, AsyncAPI, etc.) implements its own
// true compatibility semantics instead of flattening to a lossy intermediate format.
type ContractEngine interface {
	Protocol() domain.Protocol
	Parse(rawSpec string) (*ParsedSpec, error)
	Diff(oldSpec, newSpec string, mode domain.CompatibilityMode) (*domain.DiffResult, error)
}

// Registry dispatches parsing and diffing by protocol.
type Registry struct {
	engines map[domain.Protocol]ContractEngine
}

// NewRegistry builds a Registry from the provided engines.
func NewRegistry(engines ...ContractEngine) *Registry {
	m := make(map[domain.Protocol]ContractEngine, len(engines))
	for _, e := range engines {
		m[e.Protocol()] = e
	}
	return &Registry{engines: m}
}

// Get retrieves the ContractEngine for a protocol.
func (r *Registry) Get(proto domain.Protocol) (ContractEngine, error) {
	e, ok := r.engines[proto]
	if !ok {
		return nil, fmt.Errorf("%w: %s", domain.ErrUnsupportedProtocol, proto)
	}
	return e, nil
}

// HashSpec returns a deterministic SHA-256 hex digest of a raw contract specification.
func HashSpec(rawSpec string) string {
	sum := sha256.Sum256([]byte(strings.TrimSpace(rawSpec)))
	return hex.EncodeToString(sum[:])
}

// DirectionalSeverity classifies a change incompatible with exactly one
// deployment order. Backward compatibility protects existing callers.
// Forward compatibility protects new callers reaching older servers.
func DirectionalSeverity(mode domain.CompatibilityMode, breaksBackward bool) domain.ChangeSeverity {
	switch mode {
	case domain.CompatNone:
		return domain.SeverityInfo
	case domain.CompatFull:
		return domain.SeverityBreaking
	case domain.CompatForward:
		if !breaksBackward {
			return domain.SeverityBreaking
		}
	default:
		if breaksBackward {
			return domain.SeverityBreaking
		}
	}
	return domain.SeverityInfo
}

// FinalizeDiff computes counts, IsBreaking, ChangeType, and a concise summary.
func FinalizeDiff(proto domain.Protocol, mode domain.CompatibilityMode, changes []domain.DiffChange) *domain.DiffResult {
	if mode == "" {
		mode = domain.CompatBackward
	}
	res := &domain.DiffResult{
		Protocol: proto,
		Changes:  slices.Clone(changes),
	}
	if proto == domain.ProtocolOpenAPI {
		res.Changes = groupResponseWarnings(res.Changes)
	}
	if res.Changes == nil {
		res.Changes = []domain.DiffChange{}
	}
	for i := range res.Changes {
		if mode == domain.CompatNone {
			res.Changes[i].Severity = domain.SeverityInfo
			res.Changes[i].Suggestion = ""
		}
		switch res.Changes[i].Severity {
		case domain.SeverityBreaking:
			if res.Changes[i].Suggestion == "" {
				res.Changes[i].Suggestion = migrationSuggestion(res.Changes[i])
			}
			res.BreakingCount++
		case domain.SeverityWarning:
			res.WarningCount++
		default:
			res.InfoCount++
		}
	}
	res.IsBreaking = res.BreakingCount > 0
	switch {
	case res.BreakingCount > 0:
		res.ChangeType = domain.ChangeMajor
	case res.InfoCount > 0 || res.WarningCount > 0:
		res.ChangeType = domain.ChangeMinor
	default:
		res.ChangeType = domain.ChangePatch
	}
	switch {
	case len(res.Changes) == 0:
		res.Summary = "No contract changes detected"
	case mode == domain.CompatNone:
		res.Summary = fmt.Sprintf("Compatibility checks disabled. %d informational change(s)", res.InfoCount)
	case res.IsBreaking:
		res.Summary = fmt.Sprintf("%d breaking change(s), %d warning(s), %d compatible change(s)", res.BreakingCount, res.WarningCount, res.InfoCount)
	default:
		res.Summary = fmt.Sprintf("No breaking changes in %s mode. %d change(s), %d warning(s)", mode, res.InfoCount, res.WarningCount)
	}
	return res
}

// DetectProtocol infers a protocol from a file path and/or content snippet.
func DetectProtocol(filename, content string) (domain.Protocol, bool) {
	ext := strings.ToLower(filepath.Ext(filename))
	switch ext {
	case ".proto":
		return domain.ProtocolGRPC, true
	case ".graphql", ".graphqls", ".gql":
		return domain.ProtocolGraphQL, true
	case ".yaml", ".yml", ".json":
		trimmed := strings.TrimSpace(content)
		if strings.Contains(trimmed, "openapi:") || strings.Contains(trimmed, `"openapi"`) ||
			strings.Contains(trimmed, "swagger:") || strings.Contains(trimmed, `"swagger"`) {
			return domain.ProtocolOpenAPI, true
		}
		if strings.Contains(trimmed, "asyncapi:") || strings.Contains(trimmed, `"asyncapi"`) {
			return domain.ProtocolAsyncAPI, true
		}
	}
	// Content-based fallback when filename is empty.
	trimmed := strings.TrimSpace(content)
	switch {
	case strings.Contains(trimmed, "syntax = \"proto") || strings.Contains(trimmed, "service ") && strings.Contains(trimmed, "rpc "):
		return domain.ProtocolGRPC, true
	case strings.Contains(trimmed, "openapi:") || strings.Contains(trimmed, `"openapi"`):
		return domain.ProtocolOpenAPI, true
	case strings.Contains(trimmed, "type Query") || strings.Contains(trimmed, "type Mutation"):
		return domain.ProtocolGraphQL, true
	}
	return "", false
}
