package api

import (
	"bytes"
	"compress/gzip"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"mime"
	"net/http"
	"strings"

	coltracepb "go.opentelemetry.io/proto/otlp/collector/trace/v1"
	"google.golang.org/protobuf/encoding/protojson"
	"google.golang.org/protobuf/proto"
)

const maxTraceBody = 16 << 20

func traceBody(w http.ResponseWriter, r *http.Request) ([]byte, error) {
	body := http.MaxBytesReader(w, r.Body, maxTraceBody)
	switch strings.ToLower(strings.TrimSpace(r.Header.Get("Content-Encoding"))) {
	case "", "identity":
	case "gzip":
		raw, err := gzip.NewReader(body)
		if err != nil {
			return nil, err
		}
		defer raw.Close()
		// Check both the wire limit and the inflated payload. A prefix ending
		// on a valid protobuf field boundary must never be ingested on its own.
		body = http.MaxBytesReader(w, raw, maxTraceBody)
	default:
		return nil, errTraceEncoding
	}
	return io.ReadAll(body)
}

var errTraceEncoding = errors.New("unsupported OTLP encoding")

// OTLP JSON IDs are hexadecimal, whereas protojson treats all bytes as
// base64. Both 32 and 16 hex digits are also valid base64. Recover those
// digits from the decoded 24 or 12 bytes and decode as hex. This avoids a
// second JSON parser and leaves correct-width legacy base64 IDs unchanged.
func normalizeTraceID(raw []byte, width int) ([]byte, error) {
	if len(raw) == 0 || len(raw) == width {
		return raw, nil
	}
	if len(raw) != width*3/2 {
		return nil, fmt.Errorf("invalid ID length")
	}
	var text [32]byte
	base64.StdEncoding.Encode(text[:], raw)
	if _, err := hex.Decode(raw[:width], text[:width*2]); err != nil {
		return nil, err
	}
	return raw[:width], nil
}

func decodeTraceJSON(body []byte, req *coltracepb.ExportTraceServiceRequest) error {
	if err := (protojson.UnmarshalOptions{DiscardUnknown: true}).Unmarshal(body, req); err != nil {
		return err
	}
	for _, resource := range req.ResourceSpans {
		for _, scope := range resource.ScopeSpans {
			for _, span := range scope.Spans {
				var err error
				if span.TraceId, err = normalizeTraceID(span.TraceId, 16); err != nil {
					return err
				}
				if span.SpanId, err = normalizeTraceID(span.SpanId, 8); err != nil {
					return err
				}
				if span.ParentSpanId, err = normalizeTraceID(span.ParentSpanId, 8); err != nil {
					return err
				}
				for _, link := range span.Links {
					if link.TraceId, err = normalizeTraceID(link.TraceId, 16); err != nil {
						return err
					}
					if link.SpanId, err = normalizeTraceID(link.SpanId, 8); err != nil {
						return err
					}
				}
			}
		}
	}
	return nil
}

func (s *Server) handleOTLPTraces(w http.ResponseWriter, r *http.Request) {
	body, err := traceBody(w, r)
	if err != nil {
		var tooLarge *http.MaxBytesError
		switch {
		case errors.As(err, &tooLarge):
			writeJSON(w, http.StatusRequestEntityTooLarge, map[string]string{"error": "OTLP trace batch exceeds 16 MiB"})
		case errors.Is(err, errTraceEncoding):
			writeJSON(w, http.StatusUnsupportedMediaType, map[string]string{"error": "OTLP supports identity or gzip content encoding"})
		default:
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": "failed to read OTLP trace batch"})
		}
		return
	}
	var req coltracepb.ExportTraceServiceRequest
	media, _, _ := mime.ParseMediaType(r.Header.Get("Content-Type"))
	asJSON := media == "application/json" || (media == "" && bytes.HasPrefix(bytes.TrimSpace(body), []byte("{")))
	if asJSON {
		err = decodeTraceJSON(body, &req)
	} else {
		err = proto.Unmarshal(body, &req)
	}
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid OTLP trace batch. Check the content type, encoding and trace IDs"})
		return
	}
	summary, err := s.otlp.IngestRequest(r.Context(), &req)
	if err != nil {
		writeErr(w, err)
		return
	}
	if asJSON {
		// Keep the summary extension for existing CLI and JSON consumers.
		writeJSON(w, http.StatusOK, summary)
		return
	}
	// ExportTraceServiceResponse with no partial failures has zero bytes.
	w.Header().Set("Content-Type", "application/x-protobuf")
	w.WriteHeader(http.StatusOK)
}
