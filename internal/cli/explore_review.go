package cli

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"sync"
	"time"
)

// Only the local explore command supplies the project and revision. The
// browser can select a listed pair, never supply a new ref or project path.
func localRangeHandler(dir, base, head string) http.Handler {
	return localSessionHandler(dir, base, head, "")
}

func localSessionHandler(dir, base, head, session string) http.Handler {
	var running sync.Mutex
	var callers reviewCallerIndex
	var listed map[string]string
	var frozenBase string
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-store")
		w.Header().Set("Content-Type", "application/json")
		fail := func(status int, code, message string) {
			w.WriteHeader(status)
			_ = json.NewEncoder(w).Encode(map[string]string{"code": code, "error": message})
		}
		if r.URL.Path == "/api/v1/explore/watches" {
			if session == "" || r.Header.Get("X-Tessera-Session") != session || r.URL.RawQuery != "" {
				fail(http.StatusConflict, "WATCH_SESSION", "Reload the map to preview watches for this project.")
				return
			}
			rules, err := decodeWatches(r.Body)
			if err != nil {
				fail(http.StatusBadRequest, "WATCH_ARGUMENTS", err.Error())
				return
			}
			if !running.TryLock() {
				fail(http.StatusConflict, "REVIEW_RUNNING", "Another local review is running. Try again after it finishes.")
				return
			}
			defer running.Unlock()
			preview, err := callers.previewWatches(r.Context(), dir, base, head, rules)
			if err != nil {
				fail(http.StatusUnprocessableEntity, "WATCH_UNAVAILABLE", "Cannot compare tracked files. Check the selected revisions.")
				return
			}
			_ = json.NewEncoder(w).Encode(preview)
			return
		}
		history := r.URL.Path == "/api/v1/explore/history"
		query := r.URL.RawQuery
		freeze := query == "freeze=true"
		routes := freeze || query == "routes=true" || strings.HasSuffix(query, "&routes=true")
		key, selected := strings.CutPrefix(strings.TrimSuffix(query, "&routes=true"), "history=")
		if r.ContentLength != 0 || (history && query != "") ||
			(query != "" && query != "routes=true" && !freeze && !(selected && reviewObjectID.MatchString(key))) {
			fail(http.StatusBadRequest, "REVIEW_ARGUMENTS", "Review uses the project and Git revision selected when explore started.")
			return
		}
		if !running.TryLock() {
			fail(http.StatusConflict, "REVIEW_RUNNING", "Another local review is running. Try again after it finishes.")
			return
		}
		defer running.Unlock()
		if history {
			ctx, cancel := context.WithTimeout(r.Context(), 30*time.Second)
			defer cancel()
			result, err := recentHistory(ctx, dir, head)
			if err != nil {
				fail(http.StatusUnprocessableEntity, "HISTORY_UNAVAILABLE", "Cannot read recent local Git history.")
				return
			}
			if r.Context().Err() != nil {
				return
			}
			listed = make(map[string]string, len(result.Entries))
			for _, entry := range result.Entries {
				listed[entry.Head] = entry.Base
			}
			_ = json.NewEncoder(w).Encode(result)
			return
		}
		from, to := base, head
		if selected {
			parent, ok := listed[key]
			if !ok {
				fail(http.StatusConflict, "HISTORY_EXPIRED", "This comparison is no longer listed. Load recent changes again.")
				return
			}
			from, to = parent, key
		}
		var report *reviewReport
		var err error
		if freeze {
			report, err = reviewFrozenRange(r.Context(), dir, from, to, &frozenBase)
		} else {
			report, err = reviewRange(r.Context(), dir, from, to)
		}
		if err != nil {
			// Git errors may contain absolute paths or local configuration.
			fail(http.StatusUnprocessableEntity, "REVIEW_UNAVAILABLE", "Cannot compare tracked files. Check the local Git revision and run tessera review in the project directory for details.")
			return
		}
		callers.annotate(r.Context(), dir, report, routes)
		brief, _ := report.brief(briefPage{limit: 5}, false)
		_ = json.NewEncoder(w).Encode(struct {
			*reviewReport
			Brief reviewBrief `json:"brief"`
		}{report, brief})
	})
}
