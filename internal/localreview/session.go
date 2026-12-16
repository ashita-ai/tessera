package localreview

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
func (project *Project) SessionHandler(session string) http.Handler {
	var running sync.Mutex
	// Only pinned commits retain the impact index. Like review and watch
	// evidence, it belongs to this project and is guarded by running.
	dir, base, head := project.dir, project.base, project.head
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-store")
		w.Header().Set("Content-Type", "application/json")
		fail := func(status int, code, message string) {
			w.WriteHeader(status)
			_ = json.NewEncoder(w).Encode(map[string]string{"code": code, "error": message})
		}
		tryReview := func() bool {
			if running.TryLock() {
				return true
			}
			fail(http.StatusConflict, "REVIEW_RUNNING", "Another local review is running. Try again after it finishes.")
			return false
		}
		// The next project can reuse this loopback port. Bind every local
		// comparison to the same browser session as the initial map.
		values := r.Header.Values("X-Tessera-Session")
		current := session != "" && len(values) == 1 && values[0] == session
		if r.URL.Path == "/api/v1/explore/impact" {
			if !current || r.URL.RawQuery != "" || r.URL.ForceQuery {
				fail(http.StatusConflict, "IMPACT_SESSION", "Reload the map to inspect this project.")
				return
			}
			query, ok := decodeExploreImpact(r.Body)
			if !ok {
				fail(http.StatusBadRequest, "IMPACT_ARGUMENTS", "Use a project-relative file, an optional positive line number and a nonnegative offset.")
				return
			}
			if !tryReview() {
				return
			}
			defer running.Unlock()
			result, err := project.Impact(r.Context(), query.file, query.line, 5, query.offset)
			if err != nil {
				fail(http.StatusUnprocessableEntity, "IMPACT_UNAVAILABLE", "Cannot inspect the selected files. Check that the inputs and any pinned revisions are still available.")
				return
			}
			_ = json.NewEncoder(w).Encode(result)
			return
		}
		if project.SourceOnly() {
			fail(http.StatusNotFound, "GIT_UNAVAILABLE", "Comparisons require a single project with a Git baseline.")
			return
		}
		if r.URL.Path == "/api/v1/explore/watches" {
			if !current || r.URL.RawQuery != "" || r.URL.ForceQuery {
				fail(http.StatusConflict, "WATCH_SESSION", "Reload the map to preview watches for this project.")
				return
			}
			rules, err := decodeWatches(r.Body)
			if err != nil {
				fail(http.StatusBadRequest, "WATCH_ARGUMENTS", err.Error())
				return
			}
			if !tryReview() {
				return
			}
			defer running.Unlock()
			preview, err := project.callers.previewWatches(r.Context(), dir, base, head, rules)
			if err != nil {
				fail(http.StatusUnprocessableEntity, "WATCH_UNAVAILABLE", "Cannot compare tracked files. Check the selected revisions.")
				return
			}
			_ = json.NewEncoder(w).Encode(preview)
			return
		}
		if !current {
			fail(http.StatusConflict, "REVIEW_SESSION", "This map belongs to a previous session. Reload the map before reviewing changes.")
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
		if !tryReview() {
			return
		}
		defer running.Unlock()
		if history {
			ctx, cancel := context.WithTimeout(r.Context(), 30*time.Second)
			defer cancel()
			result, err := RecentHistory(ctx, dir, head)
			if err != nil {
				fail(http.StatusUnprocessableEntity, "HISTORY_UNAVAILABLE", "Cannot read recent local Git history.")
				return
			}
			if r.Context().Err() != nil {
				return
			}
			project.listed = make(map[string]string, len(result.Entries))
			for _, entry := range result.Entries {
				project.listed[entry.Head] = entry.Base
			}
			_ = json.NewEncoder(w).Encode(result)
			return
		}
		from, to := base, head
		if selected {
			parent, ok := project.listed[key]
			if !ok {
				fail(http.StatusConflict, "HISTORY_EXPIRED", "This comparison is no longer listed. Load recent changes again.")
				return
			}
			from, to = parent, key
		}
		var report *Report
		var err error
		if freeze {
			report, err = reviewFrozenRange(r.Context(), dir, from, to, &project.frozenBase)
		} else {
			report, err = reviewRange(r.Context(), dir, from, to)
		}
		if err != nil {
			// Git errors may contain absolute paths or local configuration.
			fail(http.StatusUnprocessableEntity, "REVIEW_UNAVAILABLE", "Cannot compare tracked files. Check the local Git revision and run tessera review in the project directory for details.")
			return
		}
		project.callers.annotate(r.Context(), dir, report, routes)
		if project.server != nil {
			report.enrichFromServer(r.Context(), dir, &project.callers, project.server)
		}
		brief, _ := report.Brief(BriefPage{Limit: 5}, false)
		// The local viewer pages and searches in memory. Keep the copied
		// agent brief at five hints and bound the browser response separately.
		for i, file := range report.Files {
			if file.Partial != nil {
				report.Files[i].Partial = file.Partial.page(100, 0)
			}
		}
		_ = json.NewEncoder(w).Encode(struct {
			*Report
			Brief Brief `json:"brief"`
		}{report, brief})
	})
}
