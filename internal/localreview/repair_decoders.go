package localreview

import (
	"bytes"
	"cmp"
	"context"
	"strings"

	"github.com/ashita-ai/tessera/internal/discovery"
	"github.com/ashita-ai/tessera/internal/engine/openapi"
)

type DecoderSearch struct {
	Scope       string `json:"scope"`
	Screened    int    `json:"screened_files"`
	Skipped     int    `json:"skipped_files,omitempty"`
	Unavailable bool   `json:"unavailable,omitempty"`
}

// Search the immutable base even if the producer and a bundled SDK were
// updated together. Finding a class does not register a consumer.
func (p *Project) findEnumDecoders(ctx context.Context, report *RepairReport, files []File) error {
	wanted := map[string][]int{}
	for i, t := range report.Tasks {
		if t.enumStatus != "" && t.enumField != "" && len(t.enumField) <= 256 && logTemplate.MatchString(t.OperationKey()) {
			wanted[t.Path] = append(wanted[t.Path], i)
		}
	}
	if len(wanted) == 0 {
		return nil
	}
	var targets []openapi.ResponseEnum
	var indexes []int
	for _, f := range files {
		tasks := wanted[f.Path]
		if len(tasks) == 0 {
			continue
		}
		base := cmp.Or(f.beforeName, f.Path)
		raw, _, err := ContractAt(ctx, p.dir, report.Base, base, "openapi")
		if err != nil {
			return err
		}
		var root map[string]any
		if err := openapi.UnmarshalDocument(raw, &root); err != nil {
			return err
		}
		for _, i := range tasks {
			t := report.Tasks[i]
			target, ok := openapi.ResponseEnumAt(root, t.OperationKey(), t.enumStatus, t.enumField)
			if ok && !target.Values[t.testLiteral] {
				targets = append(targets, target)
				indexes = append(indexes, i)
			}
		}
	}
	if len(targets) == 0 {
		return nil
	}
	search := &DecoderSearch{Scope: "Base commit only. Same-file Pydantic model, field path and string enum match. Verify actual requests, validators and deployed versions."}
	report.Decoders = search
	blobs, err := snapshotBlobs(ctx, p.dir, report.Base, func(name string) bool {
		return strings.HasSuffix(name, ".py") && !discovery.RouteTestFile(name) && !strings.Contains("/"+name, "/vendor/") &&
			!strings.Contains("/"+name, "/node_modules/") && safeHistoryPath(name) && safeContextHit(ContextHit{Producer: "local", Call: name})
	})
	if err != nil {
		return err
	}
	left := int64(64 << 20)
	var ids, names []string
	for _, b := range blobs {
		if b.size > 1<<20 || b.size > left || len(ids) >= 8192 {
			search.Skipped++
			continue
		}
		ids = append(ids, b.oid)
		names = append(names, b.name)
		left -= b.size
	}
	if len(ids) == 0 {
		return nil
	}
	matches := make([][]discovery.EnumDecoder, len(targets))
	counts := make([]int, len(targets))
	limit := 1
	if len(report.Tasks) == 1 {
		limit = 3
	}
	parseBudget := 4 << 20
	next := 0
	err = readHistoryBlobs(ctx, p.dir, ids, func(_ string, body []byte) {
		file := names[next]
		next++
		if !bytes.Contains(body, []byte("Enum")) || !bytes.Contains(body, []byte("BaseModel")) {
			search.Screened++
			return
		}
		for _, target := range targets {
			if !bytes.Contains(body, []byte("class "+target.Model)) {
				continue
			}
			if len(body) > parseBudget {
				search.Skipped++
				return
			}
			parseBudget -= len(body)
			for i, d := range discovery.PythonEnumDecoders(file, string(body), targets) {
				counts[i]++
				if len(matches[i]) < limit {
					matches[i] = append(matches[i], d)
				}
			}
			break
		}
		search.Screened++
	})
	if err != nil {
		return err
	}
	for i, idx := range indexes {
		report.Tasks[idx].Decoders = matches[i]
		report.Tasks[idx].MoreDecoders = counts[i] - len(matches[i])
	}
	return nil
}
