package discovery

import (
	"fmt"
	"io/fs"
	"path"
	"strings"
)

// Coordinates relative to a single subscription file. A missing read means
// no matching syntax was found in the bounded path through the decoder.
type QueueDecoder struct {
	Receive int         `json:"receive_line"`
	Forward int         `json:"forward_line,omitempty"`
	Decode  int         `json:"decode_line"`
	Reads   []QueueRead `json:"possible_reads,omitempty"`
	Omitted int         `json:"omitted_reads,omitempty"`
}

type QueueRead struct {
	Field string `json:"field"`
	Line  int    `json:"line"`
	File  string `json:"file,omitempty"`
	Via   int    `json:"via_line,omitempty"`
}

func (d *QueueDecoder) Read(field string) *QueueRead {
	if d != nil {
		for i := range d.Reads {
			if d.Reads[i].Field == field {
				return &d.Reads[i]
			}
		}
	}
	return nil
}

func (d *QueueDecoder) add(r QueueRead) {
	if r.Field == "" || d.Read(r.Field) != nil {
		return
	}
	if len(d.Reads) >= 16 {
		d.Omitted++
		return
	}
	d.Reads = append(d.Reads, r)
}

func (res *AutoDetectResult) queueDecoders(tree fs.FS, idx *queueContractIndex) {
	if len(res.queuePayloads) == 0 {
		return
	}
	type subscription struct {
		producer, operation, consumer string
		sites                         map[string]bool
	}
	files := map[string]*subscription{}
	for _, dep := range res.SourceCalls() {
		if dep.Source != "code:queue" {
			continue
		}
		file, _, haveLine := strings.Cut(dep.Evidence, ":")
		if !haveLine || (!strings.HasSuffix(file, ".cs") && !strings.HasSuffix(file, ".kt")) {
			continue
		}
		prior := files[file]
		if prior == nil {
			prior = &subscription{dep.Producer, dep.OperationKey, dep.Consumer, map[string]bool{}}
			files[file] = prior
		}
		if prior.producer != dep.Producer || prior.operation != dep.OperationKey || prior.consumer != dep.Consumer {
			prior.producer = ""
			continue
		}
		prior.sites[dep.Evidence] = true
	}
	remaining := 8 << 20
	for _, file := range sortedKeys(files) {
		sub := files[file]
		p := res.QueuePayload(sub.producer, sub.operation)
		if p == nil || p.Schema == nil || !pythonSourceFile(tree, file) {
			continue
		}
		data, ok := readCandidate(tree, file, int64(min(1<<20, remaining)))
		if !ok {
			continue
		}
		remaining -= len(data)
		src := string(data)
		ts := javaTokens(src)
		if len(ts) == 0 {
			continue
		}
		var d *QueueDecoder
		switch path.Ext(file) {
		case ".cs":
			if !strings.Contains(src, "@\"") && !strings.Contains(src, "#if") {
				d = p.csharpDecoder(file, ts, sub.sites)
			}
		case ".kt":
			d = p.kotlinDecoder(file, ts, sub.sites, func(d *QueueDecoder, body []jsToken, name string) {
				helper := idx.javaForward(sub.consumer, ts, body, name)
				p.javaReads(tree, &remaining, d, helper)
			})
		}
		if d != nil {
			if res.QueueDecoders == nil {
				res.QueueDecoders = map[string]*QueueDecoder{}
			}
			for site := range sub.sites {
				res.QueueDecoders[site] = d
			}
		}
	}
}

func queueIdent(t jsToken) bool {
	return !t.literal && !t.skipped && queueIdentifier.MatchString(t.value)
}

// Only single-topic files with a matching statement at every known site.
// Ignore strings, comments and unlinked or dynamic subscriptions.
func queueSubscription(file string, ts []jsToken, sites map[string]bool, method string) int {
	first := -1
	seen := map[string]bool{}
	for i, t := range ts {
		if !startsTokens(ts[i:], method, "(") {
			continue
		}
		loc := fmt.Sprintf("%s:%d", file, t.line)
		if !sites[loc] || seen[loc] {
			return -1
		}
		if first < 0 {
			first = i
		}
		seen[loc] = true
	}
	if len(seen) != len(sites) {
		return -1
	}
	return first
}

func queueMemberName(name string) string {
	var b strings.Builder
	for part := range strings.SplitSeq(name, "_") {
		if part != "" {
			b.WriteString(strings.ToUpper(part[:1]))
			b.WriteString(part[1:])
		}
	}
	return b.String()
}

// Return only the rest of this local block. Avoid treating a similarly
// named value in an adjacent method as another use of the decoded bytes.
func queueRest(ts []jsToken) []jsToken {
	depth := 0
	for i, t := range ts {
		if t.literal || t.skipped {
			continue
		}
		switch t.value {
		case "{":
			depth++
		case "}":
			if depth == 0 {
				return ts[:i]
			}
			depth--
		}
	}
	return nil
}
