package usage

import (
	"context"
	"errors"
	"slices"
	"time"
)

type Entry struct {
	ID  string `json:"id"`
	Day string `json:"day"`
	Call
	Rating string `json:"rating,omitempty"`
}

type Summary struct {
	Calls      int            `json:"calls"`
	Errors     int            `json:"errors"`
	LaterPages int            `json:"later_pages"`
	TextBytes  int64          `json:"text_bytes"`
	P95Bytes   int64          `json:"p95_text_bytes"`
	P95MS      int64          `json:"p95_milliseconds"`
	Outcomes   map[string]int `json:"outcomes"`
	Gates      map[string]int `json:"gates,omitempty"`
	Rated      int            `json:"rated"`
	Ratings    map[string]int `json:"ratings"`

	sizes, times []int64
}

type Report struct {
	From     string              `json:"from_utc"`
	Through  string              `json:"through_utc"`
	Limit    int                 `json:"retention_limit"`
	Total    Summary             `json:"total"`
	ByTool   map[string]*Summary `json:"by_tool"`
	ByClient map[string]*Summary `json:"by_client"`
	ByScope  map[string]*Summary `json:"by_scope"`
	ByDay    map[string]*Summary `json:"by_day"`
	Recent   []Entry             `json:"recent,omitempty"`
}

func (s *Summary) add(e Entry) {
	if s.Calls == 0 {
		s.Outcomes = map[string]int{}
		s.Gates = map[string]int{}
		s.Ratings = map[string]int{}
	}
	s.Calls++
	s.Outcomes[e.Outcome]++
	if e.Outcome == "tool_error" || e.Outcome == "rpc_error" {
		s.Errors++
	}
	if e.Gate != "" {
		s.Gates[e.Gate]++
	}
	if e.Page {
		s.LaterPages++
	}
	if e.Rating != "" {
		s.Ratings[e.Rating]++
		s.Rated++
	}
	s.TextBytes += e.TextBytes
	s.sizes = append(s.sizes, e.TextBytes)
	s.times = append(s.times, e.Milliseconds)
}

func (s *Summary) finish() {
	if s.Calls == 0 {
		return
	}
	slices.Sort(s.sizes)
	slices.Sort(s.times)
	i := (95*s.Calls - 1) / 100
	s.P95Bytes, s.P95MS = s.sizes[i], s.times[i]
	s.sizes, s.times = nil, nil
}

func group(m map[string]*Summary, key string, e Entry) {
	if m[key] == nil {
		m[key] = new(Summary)
	}
	m[key].add(e)
}

// Report groups a single consistent snapshot. A nil store represents a fresh
// installation with recording off.
func (s *Store) Report(ctx context.Context, days, recent int) (Report, error) {
	if days < 1 || days > MaxDays || recent < 0 || recent > 100 {
		return Report{}, errors.New("expected --days 1–30 and --recent 0–100")
	}
	now := time.Now()
	if s != nil {
		now = s.now()
	}
	r := Report{Limit: MaxCalls, Total: Summary{Outcomes: map[string]int{}, Ratings: map[string]int{}},
		ByTool: map[string]*Summary{}, ByClient: map[string]*Summary{}, ByScope: map[string]*Summary{}, ByDay: map[string]*Summary{}}
	r.From, r.Through = window(now, days)
	if s == nil {
		return r, nil
	}
	rows, err := s.db.QueryContext(ctx, `SELECT id,day,client,scope,tool,outcome,gate,page,milliseconds,text_bytes,rating FROM calls
        WHERE day BETWEEN ? AND ? ORDER BY rowid DESC LIMIT ?`, r.From, r.Through, MaxCalls)
	if err != nil {
		return Report{}, err
	}
	defer rows.Close()
	for rows.Next() {
		var e Entry
		if err := rows.Scan(&e.ID, &e.Day, &e.Client, &e.Scope, &e.Tool, &e.Outcome, &e.Gate, &e.Page, &e.Milliseconds, &e.TextBytes, &e.Rating); err != nil {
			return Report{}, err
		}
		r.Total.add(e)
		group(r.ByTool, e.Tool, e)
		group(r.ByClient, e.Client, e)
		group(r.ByScope, e.Scope, e)
		group(r.ByDay, e.Day, e)
		if len(r.Recent) < recent {
			r.Recent = append(r.Recent, e)
		}
	}
	if err := rows.Err(); err != nil {
		return Report{}, err
	}
	r.Total.finish()
	for _, groups := range []map[string]*Summary{r.ByTool, r.ByClient, r.ByScope, r.ByDay} {
		for _, summary := range groups {
			summary.finish()
		}
	}
	return r, nil
}
