package localreview

import (
	"context"
	"errors"
)

// RouteReplay can be passed directly to preflight. A cheap candidate check
// says nothing about whether the route disappeared from the full project.
type RouteReplay struct {
	Commit       string `json:"commit"`
	ExpectedBase string `json:"expected_base"`
}

type RouteContinuation struct {
	Cursor string `json:"route_cursor"`
	Offset int    `json:"offset"`
}

type UncheckedRoutes struct {
	Total  int                `json:"total_pairs"`
	Checks []RouteReplay      `json:"preflight_arguments"`
	Next   *RouteContinuation `json:"next_arguments,omitempty"`
}

// A timeout can change coverage even on the same HEAD. Keep the two
// populations separate and pin each cursor to its exact ordered list.
func (h *History) routeCursor(kind string, pairs []RouteReplay) string {
	parts := make([]string, 0, 2*len(pairs))
	for _, pair := range pairs {
		parts = append(parts, pair.Commit, pair.ExpectedBase)
	}
	return findingID("history", kind, h.Head, "", parts...)
}

func (h *History) auditCursor() string {
	kind := "screened_out"
	if h.Routes.Unscreened > 0 {
		kind = "unscreened"
	}
	return h.routeCursor(kind, h.audit)
}

func (p *Project) routePage(pairs []RouteReplay, cursor string, limit, offset int) *UncheckedRoutes {
	checks, next := reviewPage(pairs, limit, offset)
	page := &UncheckedRoutes{Total: len(pairs), Checks: checks}
	if next > 0 {
		page.Next = &RouteContinuation{Cursor: cursor, Offset: next}
	}
	for _, pair := range checks {
		p.listed[pair.Commit] = pair.ExpectedBase
	}
	return page
}

func (p *Project) UncheckedRoutes(ctx context.Context, cursor string, limit, offset int) (any, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if limit < 1 || limit > 20 || offset < 0 {
		return nil, errors.New("use a limit from 1 to 20 and a non-negative offset")
	}
	h := p.historyWindow
	if h != nil {
		switch {
		case len(h.pending) > 0 && cursor == h.routeCursor("unchecked_routes", h.pending):
			return map[string]any{
				"head_commit":      h.Head,
				"unchecked_routes": p.routePage(h.pending, cursor, limit, offset),
				"scope":            "Unverified route candidates in this history snapshot. Pass each preflight_arguments item to tessera_preflight to compare that pair.",
			}, nil
		case len(h.audit) > 0 && cursor == h.auditCursor():
			scope := "Pairs the HTTP route filter did not select, newest first. Use tessera_preflight to check for missed findings."
			if h.Routes.Unscreened > 0 {
				scope = "The HTTP route filter could not run. These pairs have unknown coverage. Use tessera_preflight to check each pair."
			}
			return map[string]any{
				"head_commit": h.Head,
				"route_audit": p.routePage(h.audit, cursor, limit, offset),
				"scope":       scope,
			}, nil
		}
	}
	return nil, errors.New("unknown or stale route_cursor. Start with tessera_history without a cursor and use unchecked_routes.next_arguments or route_search.audit_arguments")
}
