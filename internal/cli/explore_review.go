package cli

import (
	"encoding/json"
	"net/http"
	"sync"
)

// Only the local explore command supplies the project and revision. The
// browser can request another comparison, never a path, ref or publication.
func localReviewHandler(dir, base string) http.Handler {
	return localRangeHandler(dir, base, "")
}

func localRangeHandler(dir, base, head string) http.Handler {
	var running sync.Mutex
	var callers reviewCallerIndex
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-store")
		w.Header().Set("Content-Type", "application/json")
		fail := func(status int, code, message string) {
			w.WriteHeader(status)
			_ = json.NewEncoder(w).Encode(map[string]string{"code": code, "error": message})
		}
		routes := r.URL.RawQuery == "routes=true"
		if (r.URL.RawQuery != "" && !routes) || r.ContentLength != 0 {
			fail(http.StatusBadRequest, "REVIEW_ARGUMENTS", "Review uses the project and Git revision selected when explore started.")
			return
		}
		if !running.TryLock() {
			fail(http.StatusConflict, "REVIEW_RUNNING", "Another local review is running. Try again after it finishes.")
			return
		}
		defer running.Unlock()
		report, err := reviewRange(r.Context(), dir, base, head)
		if err != nil {
			// Git errors may contain absolute paths or local configuration.
			fail(http.StatusUnprocessableEntity, "REVIEW_UNAVAILABLE", "Cannot compare tracked files. Check the local Git revision and run tessera review in the project directory for details.")
			return
		}
		callers.annotate(r.Context(), dir, report, routes)
		_ = json.NewEncoder(w).Encode(report)
	})
}
