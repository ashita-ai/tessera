package cli

import (
	"fmt"
	"io"
	"strings"
	"unicode"

	"github.com/ashita-ai/tessera/internal/localreview"
)

// Keep the gate, location status and provenance separate. The source trace
// is for the target, while a comparison can cite readers in the base.
func writePreflightText(w io.Writer, r localreview.PreflightReport) error {
	var out strings.Builder
	line := func(format string, args ...any) {
		// A finding or a commit summary can contain repository text.
		out.WriteString(strings.Map(func(c rune) rune {
			if !unicode.IsPrint(c) {
				return ' '
			}
			return c
		}, fmt.Sprintf(format, args...)))
		out.WriteByte('\n')
	}
	gate := "no Git comparison"
	if r.Gate != "" {
		gate = "repository gate " + r.Gate
		if r.Freeze {
			gate += " (freeze)"
		}
	}
	line("%s  ·  %s  ·  %s", r.Status, r.Scope, gate)
	if r.Base != "" {
		head := r.Head
		if head == "" {
			head = "tracked working files"
		}
		line("%s → %s", r.Base, head)
	}
	if r.GateReason != "" {
		line("Gate reason  %s", r.GateReason)
	}
	writeTrace := func(impact *localreview.ImpactReport) {
		line("Trace  %s  ·  %d of %d operations", impact.Status, len(impact.Results), impact.Total)
		if sql := impact.SQL; sql != nil {
			line("  SQL  %d of %d definitions", len(sql.Results), sql.Total)
			for _, d := range sql.Results {
				name := d.Lookup.Relation
				if d.Lookup.Column != "" {
					name += "." + d.Lookup.Column
				}
				line("    %s  ·  %s at line %d", name, d.Kind, d.Line)
			}
		}
		if d := impact.DynamicPath; d != nil {
			line("  Unresolved path segment %d at %s", d.Segment, d.Call)
			for _, c := range d.Candidates {
				line("    Candidate %s  ·  %s at %s", d.Service, c.Route, c.Registration)
			}
		}
		for _, h := range impact.Results {
			line("  %s  ·  %s  ·  %s", h.Operation, h.Service, h.Contract)
			for _, c := range h.Calls {
				line("    %s calls at %s", c.Consumer, c.Location)
				for _, site := range c.ClientCalls {
					line("      Imported client called at %s", site)
				}
				if c.OmittedClientCalls > 0 {
					line("      %d more client calls omitted", c.OmittedClientCalls)
				}
				if read := c.Read; read.Location != "" {
					if read.ClientCall != "" {
						line("      Client call %s  ·  result %s", read.ClientCall, read.Body)
					}
					line("      Possible read %q at %s", read.Field, read.Location)
					if n := len(c.AdditionalReads) + c.OmittedReads; n > 0 {
						line("      %d other possible reads", n)
					}
				}
			}
			for _, reg := range h.Registrations {
				if handler := reg.Handler; handler != nil {
					line("    %s at %s:%d–%d", handler.Name, handler.File, handler.Start, handler.End)
					for _, check := range reg.PathChecks {
						line("      Checks %s in %s at %s:%d", check.Path, check.Function, handler.File, check.Line)
						for _, hint := range check.PossibleRequests {
							at := hint.Request
							if hint.Invocation != "" {
								at = hint.Invocation + " → " + at
							}
							line("        Possible request at %s (destination unknown)", at)
						}
						if check.OmittedRequests > 0 {
							line("        %d more possible requests omitted", check.OmittedRequests)
						}
					}
					if reg.OmittedChecks > 0 {
						line("      %d more path checks omitted", reg.OmittedChecks)
					}
				} else {
					line("    Registered at %s", reg.Location)
				}
			}
			for _, k := range h.ResponseKeys {
				label := "Response key"
				if k.Declared {
					label = "Declared key"
				}
				if k.Optional {
					label = "Optional key"
				}
				line("    %s %q at %s  ·  encoded at %s", label, k.Field, k.Location, k.Encode)
				if k.Writer != "" {
					line("      Writer call %s", k.Writer)
				}
			}
			for _, spec := range h.Specs {
				line("    Contract %s", spec.Path)
				if len(spec.ReferenceLines) > 0 {
					line("      Follow $ref lines %v", spec.ReferenceLines)
					if len(spec.SiblingLines) > 0 {
						line("      Then follow lines %v in the queried file", spec.SiblingLines)
					}
				}
			}
			if h.Omitted+h.OmittedKeys > 0 {
				line("    %d more sites or keys", h.Omitted+h.OmittedKeys)
			}
		}
	}
	if r.Impact != nil {
		writeTrace(r.Impact)
	}
	for _, loc := range r.Locations {
		where := loc.File
		if loc.Line != 0 {
			where += fmt.Sprintf(":%d", loc.Line)
		}
		if loc.Impact.QueryTracked != nil && !*loc.Impact.QueryTracked {
			where += " (untracked)"
		}
		line("%s  ·  %s  ·  %d matching", where, loc.Status, loc.MatchedTotal)
		if len(loc.FindingIDs) > 0 {
			line("  Findings  %s", strings.Join(loc.FindingIDs, ", "))
		}
		writeTrace(&loc.Impact)
	}
	var findings []localreview.BriefFinding
	if m := r.MatchedReview; m != nil {
		line("Findings  %d of %d matching  ·  %d elsewhere", len(m.Findings), m.MatchedTotal, m.OtherFindings)
		findings = m.Findings
	} else if b := r.Review; b != nil {
		line("Findings  %d of %d  ·  routes %s  ·  callers %s", len(b.Findings), b.Total, b.Coverage.Routes, b.Coverage.Callers)
		findings = b.Findings
	}
	for _, f := range findings {
		line("  %s  [%s]  %s", f.Rule, f.ID, f.Summary)
		if f.Path != "" {
			line("    %s", f.Path)
		}
		if m := f.PossibleMove; m != nil {
			line("    Possible move to %s at %s  ·  %s in %s:%d", m.Route, m.Registration, m.TargetHandler.Name, m.TargetHandler.File, m.TargetHandler.Start)
		}
		for _, e := range f.Evidence {
			if e.Kind == "removed_json_tag" {
				line("    Removed tag %q on %s  ·  base %s  ·  wire effect unknown", e.JSONKey, e.Symbol, e.Base)
				if t := e.Embedded; t != nil {
					line("    Matching tag on %s at %s  ·  embedded at %s  ·  verify promotion", t.Symbol, t.Declaration, t.Embedding)
				}
			}
			if e.Kind == "type_reference" {
				line("    Type reference for %s  ·  %s registered at %s", e.Producer, e.Operation, e.Target)
			}
			if e.Kind == "custom_codec" {
				line("    %s", codecLabel(e.Symbol, e.Base, e.Target, e.Changed, e.Ambiguous))
			}
			if call := e.CandidateCall; call != nil {
				line("    Updated registration %s  ·  test the new client against the previous server", call.Registration)
				break
			}
			if added := e.CandidateRead; added != nil {
				line("    Possible updated read %q at %s via %s", added.Key.Field, added.Read.Location, added.Call)
				line("    Base response %s  ·  updated key %s", e.Base, added.Key.Location)
				break
			}
			if read := e.PossibleRead; read.Location != "" {
				line("    Possible base read %q at %s via %s", read.Field, read.Location, e.Call)
				break
			}
		}
	}
	for _, target := range r.WatchTargets {
		if target.ControlOperation != "" {
			line("Watch %s  ·  %s  ·  suggested control %s", target.Service, target.Operation, target.ControlOperation)
		}
	}
	next := r.NextAction
	if h := r.RecentHistory; h != nil {
		line("History  %d pairs  ·  %d incomplete  ·  routes checked on %d of %d candidates", h.Compared, h.Incomplete, h.Routes.Checked, h.Routes.Candidates)
		for _, e := range h.Entries {
			line("  %s  %s", e.Head, e.Summary)
		}
		if page := h.Unchecked; page != nil && len(page.Checks) > 0 {
			pair := page.Checks[0]
			label := "unverified route candidates"
			if page.Total == 1 {
				label = "unverified route candidate"
			}
			line("  %d %s  ·  first %s", page.Total, label, pair.Commit)
			if len(h.Entries) == 0 {
				next = "Verify with tessera preflight -f text --head " + pair.Commit + " --expected-base " + pair.ExpectedBase
			}
		}
		if len(h.Entries) > 0 {
			next = "Replay with tessera preflight -f text --head " + h.Entries[0].Head
		}
	}
	if overview := r.Overview; overview != nil {
		line("Overview  %d of %d matches", len(overview.Results), overview.TotalMatches)
		for _, h := range overview.Results {
			line("  %s  %s  %s", h.Producer, h.Operation, h.Call)
		}
	}
	for _, u := range r.Unknowns {
		line("  ! %s", u)
	}
	if next != "" {
		line("Next  %s", next)
	}
	_, err := io.WriteString(w, out.String())
	return err
}
