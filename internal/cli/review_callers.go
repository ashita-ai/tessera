package cli

import (
	"cmp"
	"context"
	"fmt"
	"io"
	"path/filepath"
	"slices"

	"github.com/ashita-ai/tessera/internal/discovery"
	"github.com/ashita-ai/tessera/internal/domain"
)

// Caller evidence is advisory. It can never downgrade a breaking verdict.
type reviewCallerScan struct {
	Commit  string `json:"commit"`
	Summary string `json:"summary"`
	Error   string `json:"error,omitempty"`
}

func (r *reviewReport) findCallers(ctx context.Context, dir string) {
	r.CallerScan = &reviewCallerScan{
		Commit:  r.BaseCommit,
		Summary: "Possible callers from tracked source in the base revision. Missing matches do not establish that an operation is unused.",
	}
	err := withReviewSnapshot(ctx, dir, r.BaseCommit, func(root string) error {
		found, err := discovery.AutoDetectWithOptions(root, discovery.AutoDetectOptions{})
		if err != nil {
			return err
		}
		r.matchCallers(found)
		return nil
	})
	if err != nil {
		r.CallerScan.Error = err.Error()
	}
}

type reviewOperation struct {
	service, key string
}

func (r *reviewReport) matchCallers(found *discovery.AutoDetectResult) {
	reg := newEngineRegistry()
	// A dependency names a service and operation. If two documents on the
	// same service expose that key, it cannot identify either interface.
	owners := map[reviewOperation]int{}
	operations := map[string][]reviewOperation{}
	unreadable := map[string]error{}
	for _, spec := range found.Specs {
		eng, err := reg.Get(spec.Protocol)
		if err != nil {
			unreadable[spec.RelPath] = err
			continue
		}
		parsed, err := eng.Parse(spec.Content)
		if err != nil {
			unreadable[spec.RelPath] = err
			continue
		}
		for _, op := range parsed.Operations {
			key := reviewOperation{spec.ServiceName, op.Key}
			owners[key]++
			operations[spec.RelPath] = append(operations[spec.RelPath], key)
		}
	}
	byOperation := map[reviewOperation][]domain.InferredDepInfo{}
	for _, d := range found.Dependencies {
		if (d.Source != "code:http" && d.Source != "code:grpc") || d.OperationKey == "" || d.OperationKey == "*" {
			continue
		}
		key := reviewOperation{d.Producer, d.OperationKey}
		byOperation[key] = append(byOperation[key], d)
	}
	for i := range r.Files {
		f := &r.Files[i]
		if f.Diff == nil || !f.Diff.IsBreaking {
			continue
		}
		path := filepath.ToSlash(f.beforeName)
		if err := unreadable[path]; err != nil {
			f.CallerNote = fmt.Sprintf("Cannot match callers to the base contract %q. %s", path, err)
			continue
		}
		if len(operations[path]) == 0 {
			f.CallerNote = "Discovery could not identify operations for this contract in the base revision."
			continue
		}
		affected := map[string]bool{}
		removed := false
		for _, ch := range f.Diff.Changes {
			if ch.Severity != domain.SeverityBreaking {
				continue
			}
			removed = removed || ch.Code == "CONTRACT_REMOVED"
			affected[ch.Operation] = true
			for _, op := range ch.AffectedOperations {
				affected[op] = true
			}
		}
		for _, op := range operations[path] {
			if !removed && !affected[op.key] {
				continue
			}
			if owners[op] != 1 {
				f.CallerNote = "Skipped operations with more than one matching interface."
				continue
			}
			f.Callers = append(f.Callers, byOperation[op]...)
		}
		if len(f.Callers) == 0 && f.CallerNote == "" {
			f.CallerNote = "No matching call sites found. Check other repositories and live traffic."
		}
		slices.SortFunc(f.Callers, func(a, b domain.InferredDepInfo) int {
			return cmp.Or(cmp.Compare(a.OperationKey, b.OperationKey), cmp.Compare(a.Consumer, b.Consumer), cmp.Compare(a.Evidence, b.Evidence))
		})
	}
}

func (f reviewFile) printCallers(w io.Writer) {
	const limit = 20
	if len(f.Callers) > 0 {
		fmt.Fprintf(w, "  Possible callers in the base revision (%d)\n", len(f.Callers))
		for _, d := range f.Callers[:min(len(f.Callers), limit)] {
			fmt.Fprintf(w, "    %s -> %s  %s  %s\n", d.Consumer, d.Producer, d.OperationKey, d.Evidence)
		}
		if n := len(f.Callers) - limit; n > 0 {
			fmt.Fprintf(w, "    %d more. Use --format json for every match.\n", n)
		}
	}
	if f.CallerNote != "" {
		fmt.Fprintf(w, "  %s\n", f.CallerNote)
	}
}
