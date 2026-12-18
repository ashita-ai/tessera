package localreview

import (
	"cmp"
	"fmt"
	"strings"

	"github.com/ashita-ai/tessera/internal/discovery"
	"github.com/ashita-ai/tessera/internal/domain"
)

const queuePayloadNote = "A record value identifies a possible encoding. Check generated bindings against the schema, delivery and consumer decoding separately."

func (h *ImpactHit) attachPayload(p *discovery.QueuePayload) {
	if p == nil {
		return
	}
	row := ContextHit{Producer: h.Service, Registration: p.Parameter, Call: p.Encode, Declaration: p.Value}
	if p.Schema != nil {
		row.SpecPath = p.Schema.File
		row.Handler = p.Schema.Name
	}
	if safeContextHit(row) {
		h.Payload = p
	}
}

func (h *ImpactHit) matchPayload(q impactQuery) {
	p := h.Payload
	if p == nil {
		return
	}
	if q.matches(p.Parameter) {
		h.mark("payload_parameter")
	}
	if q.matches(p.Encode) {
		h.mark("payload_encode")
	}
	if q.matches(p.Value) {
		h.mark("payload_value")
	}
	s := p.Schema
	if s == nil || q.file != s.File || q.line != 0 && (q.line < s.Start || q.line > s.End) {
		return
	}
	h.mark("payload_schema")
	for i, f := range s.Fields {
		if f.Line == q.line {
			if h.PayloadField != nil {
				h.PayloadField = nil
				return
			}
			h.PayloadField = &s.Fields[i]
		}
	}
}

// Review and watches use only the tracked base, even if the candidate
// drops a subscriber or switches encoders in the same change.
func indexPayloads(found *discovery.AutoDetectResult) map[reviewOperation]*discovery.QueuePayload {
	out := map[reviewOperation]*discovery.QueuePayload{}
	for svc, ops := range found.RouteLocations {
		for op := range ops {
			if p := found.QueuePayload(svc, op); p != nil {
				h := ImpactHit{Service: svc, Operation: op}
				h.attachPayload(p)
				if h.Payload != nil {
					out[reviewOperation{svc, op}] = h.Payload
				}
			}
		}
	}
	return out
}

func (idx *reviewCallerIndex) queueSubscribers(file string) map[string][]BriefEvidence {
	if len(idx.payloads) == 0 {
		return nil
	}
	out := map[string][]BriefEvidence{}
	for op, p := range idx.payloads {
		if p.Schema == nil || p.Schema.File != file {
			continue
		}
		for _, call := range idx.byOperation[op] {
			reg := idx.registrations[op.service][op.key]
			if call.Source != "code:queue" || !safeContextHit(ContextHit{Producer: op.service, Operation: op.key, Consumer: call.Consumer, Registration: reg, Call: call.Evidence}) {
				continue
			}
			out[p.Message] = append(out[p.Message], BriefEvidence{
				Kind: "queue_subscriber", FieldUsage: "unverified", Provenance: ProvenanceLocalStatic,
				Call: call.Evidence, Encode: p.Encode, Registration: reg,
				Consumer: call.Consumer, Producer: op.service, Operation: op.key,
			})
		}
	}
	return out
}

// A protobuf change path is relative to the root package. Match only
// direct fields in the publisher's physical file, never a suffix of a
// nested or imported type and never a field name alone.
func changedQueueMessage(ch domain.DiffChange) string {
	if ch.Code == "GRPC_MESSAGE_REMOVED" {
		return ch.Path
	}
	if ch.Direction == "wire" && strings.HasPrefix(ch.Code, "GRPC_") && ch.FieldPath != "" {
		if message, ok := strings.CutSuffix(ch.Path, "."+ch.FieldPath); ok {
			return message
		}
	}
	return ""
}

func (w *watchEvaluation) queuePayload(r *Report) {
	key := reviewOperation{w.Watch.Service, w.Watch.Operation}
	before := r.basePayloads[key]
	if before == nil || w.Watch.SpecPath != "" {
		return
	}
	if r.candidate != nil {
		after := r.candidate.payloads[key]
		switch {
		case after == nil:
			w.gap("Cannot verify the previous queue encoding in the candidate")
		case before.Message != after.Message:
			w.hints = append(w.hints, "Queue value message type changed. Check producer and subscriber bindings.")
		case before.Schema != nil && (after.Schema == nil || after.Schema.Name != before.Schema.Name):
			w.gap("Cannot verify the previous queue schema binding in the candidate")
		}
	}
	if before.Schema == nil {
		return
	}
	for _, f := range r.Files {
		if f.beforeName != before.Schema.File {
			continue
		}
		if f.Error != "" || f.Diff == nil {
			w.gap("Could not compare the possible queue schema")
			continue
		}
		for _, ch := range f.Diff.Changes {
			if changedQueueMessage(ch) == before.Message || ch.Code == "CONTRACT_REMOVED" || ch.Code == "GRPC_PACKAGE_CHANGED" {
				w.hints = append(w.hints, "Possible queue payload change. "+watchReason(ch.Code, ch.FieldPath, f.Path))
			}
		}
	}
}

func (h *ImpactHit) queueField(key string) *discovery.QueueField {
	if h.Payload == nil || h.Payload.Schema == nil {
		return nil
	}
	for i, field := range h.Payload.Schema.Fields {
		if field.Name == key {
			return &h.Payload.Schema.Fields[i]
		}
	}
	return nil
}

func decoderAt(d *discovery.QueueDecoder) *discovery.QueueDecoder {
	if d == nil {
		return nil
	}
	for _, read := range d.Reads {
		if read.File != "" && !safeContextHit(ContextHit{Producer: "queue", Call: read.File}) {
			return nil
		}
	}
	return d
}

func focusedDecoder(d *discovery.QueueDecoder, field *discovery.QueueField) *discovery.QueueDecoder {
	if d == nil || field == nil {
		return d
	}
	out := *d
	out.Reads = nil
	if r := d.Read(field.Name); r != nil {
		out.Reads = []discovery.QueueRead{*r}
	}
	return &out
}

func (c AgentCall) queueMatch(q impactQuery) (kind, field string) {
	d := c.Decoder
	if d == nil {
		return "", ""
	}
	file, _ := routeLocation(c.Location)
	if file == q.file && (q.line == 0 || q.line == d.Receive || q.line == d.Decode || q.line == d.Forward) {
		return "payload_decode", ""
	}
	for _, read := range d.Reads {
		if read.Via != 0 && q.file == file && q.line == read.Via {
			return "payload_forward", ""
		}
		if q.file == cmp.Or(read.File, file) && (q.line == 0 || q.line == read.Line) {
			kind = "payload_read"
			if field != "" || q.line == 0 {
				return kind, ""
			}
			field = read.Field
		}
	}
	return kind, field
}

func (f File) queueRead(row *BriefEvidence, key string) {
	d := decoderAt(f.decoders[row.Call])
	if d == nil {
		return
	}
	file, _ := routeLocation(row.Call)
	row.Decode = fmt.Sprintf("%s:%d", file, d.Decode)
	if read := d.Read(key); read != nil {
		row.PossibleRead = discovery.ResponseRead{Field: key, Body: row.Decode, Location: fmt.Sprintf("%s:%d", cmp.Or(read.File, file), read.Line)}
		if read.Via != 0 {
			row.PossibleRead.ClientCall = fmt.Sprintf("%s:%d", file, read.Via)
		}
	}
}
