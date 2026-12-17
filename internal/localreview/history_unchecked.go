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

// Even on the same HEAD, a scan timeout can change which pairs were checked.
// Bind pagination to the exact ordered set, independent of ranked findings.
func (h *History) routeCursor() string {
	parts := make([]string, 0, 2*len(h.pending))
	for _, pair := range h.pending {
		parts = append(parts, pair.Commit, pair.ExpectedBase)
	}
	return findingID("history", "unchecked_routes", h.Head, "", parts...)
}

func (p *Project) pendingRoutes(limit, offset int) *UncheckedRoutes {
	h := p.historyWindow
	checks, next := reviewPage(h.pending, limit, offset)
	page := &UncheckedRoutes{Total: len(h.pending), Checks: checks}
	if next > 0 {
		page.Next = &RouteContinuation{Cursor: h.routeCursor(), Offset: next}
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
	h := p.historyWindow
	if h == nil || len(h.pending) == 0 || cursor != h.routeCursor() {
		return nil, errors.New("unknown or stale route_cursor. Start with tessera_history without a cursor and use unchecked_routes.next_arguments")
	}
	if limit < 1 || limit > 20 || offset < 0 {
		return nil, errors.New("use a limit from 1 to 20 and a non-negative offset")
	}
	return map[string]any{
		"head_commit":      h.Head,
		"unchecked_routes": p.pendingRoutes(limit, offset),
		"scope":            "Unverified route candidates in this history snapshot. Pass each preflight_arguments item to tessera_preflight to compare that pair.",
	}, nil
}
