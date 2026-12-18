package api

import (
	"net/http"

	"github.com/ashita-ai/tessera/internal/domain"
)

func (s *Server) handleConsumerInbox(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	q := r.URL.Query()
	for k, values := range q {
		if (k != "limit" && k != "after_id") || len(values) != 1 || values[0] == "" {
			writeErr(w, domain.InvalidInput("use limit and after_id once each to page the consumer inbox"))
			return
		}
	}
	limit := 10
	if q.Has("limit") {
		limit = queryInt(r, "limit", 0)
	}
	result, err := s.coordinator.ConsumerInbox(r.Context(), r.PathValue("id"), q.Get("after_id"), limit)
	if err != nil {
		writeErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, result)
}

func (s *Server) handleConsumerReview(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	q := r.URL.Query()
	if len(q) > 0 && (len(q) != 1 || len(q["view"]) != 1 || q.Get("view") != "editor") {
		writeErr(w, domain.InvalidInput("omit view for the summary or use view=editor for the current consumer response"))
		return
	}
	result, err := s.coordinator.GetConsumerReview(r.Context(), r.PathValue("id"), r.PathValue("consumerID"), q.Get("view") == "editor")
	if err != nil {
		writeErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, result)
}
