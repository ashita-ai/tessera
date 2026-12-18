package cli

import (
	"fmt"
	"io"
	"strings"

	"github.com/ashita-ai/tessera/internal/localreview"
)

func printReport(w io.Writer, r *localreview.Report) {
	if r.Frozen() {
		fmt.Fprintln(w, "Compatibility freeze active. Go JSON advisories, missing HTTP registrations and incomplete comparisons also block this check.")
	}
	if r.HeadCommit != "" {
		fmt.Fprintf(w, "Comparing %.12s → %.12s\n", r.BaseCommit, r.HeadCommit)
	}
	if r.WireScan != nil {
		printWireScan(w, r.WireScan)
	}
	if sql := r.SQL; sql != nil {
		fmt.Fprintf(w, "SQL review of %d tracked file(s). %d column change(s), %d advisory finding(s). SQL does not affect the gate.\n", sql.Files, sql.Changes, len(sql.Findings))
		if sql.Partial || sql.Baseline.Truncated || sql.Baseline.Partial+sql.Baseline.Skipped > 0 {
			fmt.Fprintln(w, "  SQL coverage is partial. Check unscanned statements and limits.")
		}
		for _, f := range sql.Findings {
			rule, summary, action := f.Description()
			fmt.Fprintf(w, "  %s  [%s]  %s\n    %s\n", f.Path, rule, summary, action)
			for _, at := range f.AlsoAdded {
				fmt.Fprintf(w, "    Also added at %s\n", at)
			}
			sites, label := f.Uses, "baseline"
			if len(f.CandidateUses) > 0 {
				sites, label = f.CandidateUses, "candidate"
			}
			for _, s := range sites[:min(3, len(sites))] {
				fmt.Fprintf(w, "    Possible %s %s (%s) at %s:%d\n", label, s.Kind, s.Evidence, s.File, s.Line)
			}
			if len(sites) > 3 {
				fmt.Fprintf(w, "    %d more %s sites\n", len(sites)-3, label)
			}
		}
	}
	if r.RouteScan != nil {
		printRouteScan(w, r.RouteScan)
	}
	if scan := r.CallerScan; scan != nil {
		fmt.Fprintf(w, "Caller scan at %.12s. %s\n", scan.Commit, scan.Summary)
		if scan.Error != "" {
			fmt.Fprintf(w, "  Caller scan failed. %s\n", scan.Error)
		}
	}
	if scan := r.ServerScan; scan != nil {
		env := ""
		if scan.Environment != "" {
			env = fmt.Sprintf(" (environment %s)", scan.Environment)
		}
		fmt.Fprintf(w, "Server consumer check%s: %s (%d/%d producer(s) matched, %d consumer dependency row(s)).\n",
			env, scan.Status, scan.ProducersMatched, scan.ProducersQueried, scan.ConsumersFound)
		for _, gap := range scan.Gaps {
			fmt.Fprintf(w, "  [server gap] %s\n", gap)
		}
	}
	for _, gap := range r.SharedComponents {
		fmt.Fprintf(w, "%s  [incomplete] %d unchanged OpenAPI contract(s) reference this file, including %s. Bundle each revision before comparing.\n", gap.Path, gap.Contracts, gap.Example)
	}
	if len(r.Files) == 0 && len(r.SharedComponents) > 0 {
		return
	}
	if len(r.Files) == 0 {
		if r.WireScan != nil || r.HeadCommit != "" {
			fmt.Fprintln(w, "No tracked API specification changes.")
			return
		}
		fmt.Fprintf(w, "No tracked contract changes against %s. Stage new specs or run tessera scan . to explore services.\n", r.Base)
		return
	}
	for _, file := range r.Files {
		if file.Error != "" {
			fmt.Fprintf(w, "%s  [ERROR] %s\n", file.Path, file.Error)
			if ref := file.Reference; ref != nil {
				fmt.Fprintf(w, "  Check the local schema reference in the %s at line %d.\n", ref.Side, ref.Lines[0])
			}
			printPartialReview(w, file.Partial)
			continue
		}
		fmt.Fprintf(w, "%s  %s  %s\n", file.Path, file.Diff.Protocol, file.Diff.Summary)
		for _, ch := range file.Diff.Changes {
			fmt.Fprintf(w, "  [%s] %s  %s\n", ch.Severity, ch.Code, ch.Message)
			if ch.Suggestion != "" {
				fmt.Fprintf(w, "    %s\n", ch.Suggestion)
			}
		}
		printReviewCallers(w, file)
	}
	fmt.Fprintf(w, "\nCompared %d tracked contract(s) with %s. %d breaking change(s), %d invalid file(s).\n", len(r.Files), r.Base, r.Breaking, r.Invalid)
}

func printPartialReview(w io.Writer, p *localreview.PartialReview) {
	if p == nil {
		return
	}
	cause := "duplicate paths"
	if p.Reason == "unresolved_schema" {
		cause = "paths with unresolved references"
	}
	fmt.Fprintf(w, "  Possible changes outside %s (%d excluded). Repair the contract and compare again.\n", cause, p.Excluded)
	for _, h := range p.Hints {
		fmt.Fprintf(w, "    %s  %s  %s\n", h.Operation, h.Field, h.Summary)
		if h.Test != "" {
			fmt.Fprintf(w, "      %s\n", h.Test)
		}
	}
	if p.Omitted > 0 {
		fmt.Fprintf(w, "    %d additional hints omitted.\n", p.Omitted)
	}
}

func codecLabel(method, base, target string, changed, ambiguous bool) string {
	parts := []string{method}
	if changed {
		parts[0] += " changed"
	}
	if base != "" {
		parts = append(parts, "base "+base)
	}
	if target != "" {
		parts = append(parts, "target "+target)
	}
	if ambiguous {
		parts = append(parts, "multiple declarations")
	}
	return strings.Join(parts, "  ·  ")
}

func printWireScan(w io.Writer, scan *localreview.WireScan) {
	if scan.Error != "" {
		fmt.Fprintf(w, "Go JSON review incomplete. %s\n", scan.Error)
		return
	}
	if len(scan.Groups) > 0 {
		fmt.Fprintf(w, "Go JSON advisory (%d). Check older senders and readers before rolling out.\n", len(scan.Groups))
	}
	for i, g := range scan.Groups {
		if i == 12 {
			fmt.Fprintln(w, "  Use --format json for the remaining groups.")
			break
		}
		label := g.Kind
		if g.Candidate {
			label = "possible rename"
		}
		if g.Kind == "strict_addition" {
			fmt.Fprintf(w, "  [strict baseline decoder] new key %q", g.After)
		} else {
			fmt.Fprintf(w, "  [%s] %q", label, g.Before)
		}
		switch g.Kind {
		case "renamed":
			fmt.Fprintf(w, " → %q", g.After)
		case "shape_changed":
			fmt.Fprintf(w, "  %s → %s", g.Changes[0].BeforeShape, g.Changes[0].AfterShape)
		}
		fmt.Fprintln(w)
		if e := g.Example; e != nil {
			label := "default reader skips the unknown key"
			if e.Outcome == "strict_unknown_key" {
				label = "strict reader rejects the unknown key"
			} else if e.Outcome == "incompatible_type" {
				label = "reader rejects the value type"
			}
			if e.Direction == "new_to_old" {
				fmt.Fprintf(w, "    Synthetic new payload %s → old %s in this single-field model.\n", e.Payload, label)
			} else {
				fmt.Fprintf(w, "    Synthetic old payload %s → %s in this single-field model.\n", e.Payload, label)
			}
		}
		for j, s := range g.Changes {
			if j == 6 {
				fmt.Fprintf(w, "    %d more types. Use --format json.\n", len(g.Changes)-j)
				break
			}
			fmt.Fprintf(w, "    %s.%s.%s  %s → %s\n", s.Package, s.Type, s.Field, s.PreviousLocation, s.Location)
			for _, c := range s.Calls[:min(3, len(s.Calls))] {
				pair := c.Producer
				if c.Consumer != "" {
					pair = c.Consumer + " → " + pair
				}
				fmt.Fprintf(w, "      Base %s  %s  %s  decode %s\n", c.Role, pair, c.Operation, c.Decode)
				if c.Call != "" {
					fmt.Fprintf(w, "        Request %s\n", c.Call)
				}
				if c.Registration != "" {
					fmt.Fprintf(w, "        Registration %s\n", c.Registration)
				}
			}
			for _, u := range s.Uses[:min(3, len(s.Uses))] {
				fmt.Fprintf(w, "      Base %s  %s", u.Kind, u.Location)
				if u.Symbol != "" {
					fmt.Fprintf(w, "  %s", u.Symbol)
				}
				if u.StrictAt != "" {
					fmt.Fprintf(w, " · DisallowUnknownFields %s", u.StrictAt)
				}
				if u.Helper != "" {
					fmt.Fprintf(w, " via %s", u.Helper)
				}
				fmt.Fprintln(w)
			}
		}
	}
	if len(scan.Groups) > 0 {
		fmt.Fprintln(w, "  Unknown keys can be silently ignored. Test old → new and new → old payloads and assert the decoded values.")
	}
	for i, issue := range scan.Issues {
		if i == 5 {
			fmt.Fprintf(w, "  %d more comparison issues. Use --format json.\n", len(scan.Issues)-i)
			break
		}
		fmt.Fprintf(w, "  [incomplete] %s  %s\n", issue.Location, issue.Message)
		for j, tag := range issue.RemovedTags {
			if j >= 3 {
				fmt.Fprintf(w, "    %d more removed tags. Use --format json.\n", len(issue.RemovedTags)-j)
				break
			}
			fmt.Fprintf(w, "    Removed tag %q on %s  ·  base %s  ·  wire effect unknown\n", tag.Key, tag.Symbol, tag.Base)
			if t := tag.Embedded; t != nil {
				fmt.Fprintf(w, "      Matching tag on %s at %s  ·  embedded at %s  ·  verify promotion\n", t.Symbol, t.Declaration, t.Embedding)
			}
		}
		for _, m := range issue.Codecs {
			fmt.Fprintln(w, "   ", codecLabel(m.Method, m.Base, m.Target, m.Changed, m.Ambiguous))
		}
	}
	if len(scan.Groups) == 0 && len(scan.Issues) == 0 {
		fmt.Fprintf(w, "Go JSON review compared %d package(s). No matching field losses detected.\n", scan.Packages)
	}
}

func printReviewCallers(w io.Writer, f localreview.File) {
	const limit = 20
	if len(f.Callers) > 0 {
		fmt.Fprintf(w, "  Possible callers in the base revision (%d)\n", len(f.Callers))
		for _, d := range f.Callers[:min(len(f.Callers), limit)] {
			fmt.Fprintf(w, "    %s -> %s  %s  %s\n", d.Consumer, d.Producer, d.OperationKey, d.Evidence)
		}
		if n := len(f.Callers) - limit; n > 0 {
			fmt.Fprintf(w, "    %d more. Use --format json for every match.\n", n)
		}
	}
	if f.CallerNote != "" {
		fmt.Fprintf(w, "  %s\n", f.CallerNote)
	}
	if len(f.ServerConsumers) > 0 {
		printServerConsumers(w, f.ServerConsumers)
	}
}

func printServerConsumers(w io.Writer, consumers []localreview.ServerConsumer) {
	groups := []struct {
		provenance string
		label      string
	}{
		{localreview.ProvenanceServerDeclared, "Server-declared consumers"},
		{localreview.ProvenanceServerObserved, "Server-observed consumers (OTLP)"},
		{localreview.ProvenanceServerStatic, "Server-static consumers"},
	}
	const limit = 20
	for _, g := range groups {
		var rows []localreview.ServerConsumer
		for _, c := range consumers {
			if c.Provenance == g.provenance {
				rows = append(rows, c)
			}
		}
		if len(rows) == 0 {
			continue
		}
		fmt.Fprintf(w, "  %s (%d)\n", g.label, len(rows))
		for _, c := range rows[:min(len(rows), limit)] {
			op := c.OperationKey
			if c.ContractOperationKey != "" && c.ContractOperationKey != c.OperationKey {
				op = fmt.Sprintf("%s (contract: %s)", c.OperationKey, c.ContractOperationKey)
			}
			var extras []string
			if c.InterfaceID != "" {
				extras = append(extras, "interface="+c.InterfaceID)
			}
			if len(c.UsedFields) > 0 {
				extras = append(extras, "used_fields="+strings.Join(c.UsedFields, ","))
			}
			if c.CallCount > 0 {
				extras = append(extras, fmt.Sprintf("calls=%d", c.CallCount))
			}
			if c.CallSite != "" {
				extras = append(extras, c.CallSite)
			}
			if len(extras) > 0 {
				fmt.Fprintf(w, "    %s -> %s  %s  [%s]\n", c.Consumer, c.Producer, op, strings.Join(extras, " · "))
			} else {
				fmt.Fprintf(w, "    %s -> %s  %s\n", c.Consumer, c.Producer, op)
			}
		}
		if n := len(rows) - limit; n > 0 {
			fmt.Fprintf(w, "    %d more. Use --format json for every match.\n", n)
		}
	}
}

func printRouteScan(w io.Writer, scan *localreview.RouteScan) {
	if scan.Error != "" {
		fmt.Fprintf(w, "HTTP route check failed. %s\n", scan.Error)
		return
	}
	if scan.BranchesSkipped {
		fmt.Fprintln(w, "Some Go error branches could not be checked. Review the changed handlers directly.")
	}
	for i, c := range scan.Branches {
		if i == 20 {
			fmt.Fprintln(w, "  Use --format json for every error branch.")
			break
		}
		fmt.Fprintf(w, "Go error branch · %s · %s · ", c.ServiceName, c.Route)
		if c.Before != nil {
			fmt.Fprintf(w, "base %s passes %d at %s:%d · ", c.Before.Error, c.Before.Status, c.File, c.Before.StatusLine)
		}
		if c.After != nil {
			fmt.Fprintf(w, "candidate %s passes %d at %s:%d. Verify the refusal and side effects.\n", c.After.Error, c.After.Status, c.File, c.After.StatusLine)
		} else {
			fmt.Fprintln(w, "no longer recognized. Check for a refactor.")
		}
	}
	for i, r := range scan.NewSDKRoutes {
		if i == 20 {
			fmt.Fprintln(w, "  Use --format json for every new SDK route.")
			break
		}
		first := r.Sites[0]
		fmt.Fprintf(w, "SDK request at %s:%d matches %s on %s, newly registered at %s. Check usage and test against the previous server.\n", first.File, first.Line, r.Operation, r.Producer, r.Registration)
	}
	for i, c := range scan.NewCalls {
		if i == 20 {
			fmt.Fprintln(w, "  Use --format json for every new route call.")
			break
		}
		fmt.Fprintf(w, "Updated %s at %s calls %s on %s, newly registered at %s. Test against the previous server.\n", c.Consumer, c.Call, c.Operation, c.Producer, c.Registration)
	}
	for i, change := range scan.Responses {
		if i == 20 {
			fmt.Fprintln(w, "  Use --format json for every response change.")
			break
		}
		if change.Unresolved {
			fmt.Fprintf(w, "Could not trace the Go response for %s  %s  %s. Compare the response bodies.\n", change.ServiceName, change.Route, change.Base)
		}
		for _, read := range change.NewReads {
			fmt.Fprintf(w, "Updated %s client may read %q at %s before %s serves it on %s. Test against the base response at %s.\n", read.Consumer, read.Key.Field, read.Read.Location, change.ServiceName, change.Route, change.Base)
		}
		for _, k := range change.ChangedTypes {
			fmt.Fprintf(w, "Go response key %q changed from %s to %s in %s  %s  %s → %s. Test both rollout orders.\n", k.Field, k.JSONType, k.TargetType, change.ServiceName, change.Route, k.Location, k.Target)
		}
		for _, k := range change.MadeOptional {
			fmt.Fprintf(w, "Go response key %q newly optional in %s  %s  %s → %s. Test empty and populated values.\n", k.Field, change.ServiceName, change.Route, k.Location, k.Target)
		}
		for _, k := range change.Removed {
			fmt.Fprintf(w, "Go response key %q missing from %s  %s  %s → %s. Test the old client.\n", k.Field, change.ServiceName, change.Route, k.Location, change.Target)
		}
	}
	if len(scan.Removed) == 0 {
		fmt.Fprintln(w, "No missing HTTP registrations detected.")
		return
	}
	fmt.Fprintf(w, "HTTP route advisory against %.12s (%d). %s\n", scan.Commit, len(scan.Removed), scan.Summary)
	const limit = 20
	for i, r := range scan.Removed {
		if i == limit {
			fmt.Fprintln(w, "  Use --format json for every route and caller.")
			break
		}
		fmt.Fprintf(w, "  %s  %s  %s\n", r.ServiceName, r.Route, r.Location)
		if m := r.PossibleMove; m != nil {
			fmt.Fprintf(w, "    Possible move to %s at %s. Check %s in %s:%d.\n", m.Route, m.Registration, m.TargetHandler.Name, m.TargetHandler.File, m.TargetHandler.Start)
		}
		if r.SpecPath != "" {
			fmt.Fprintf(w, "    Documented in %s as %s\n", r.SpecPath, r.Operation)
		}
		if r.Guidance != "" {
			fmt.Fprintf(w, "    %s\n", r.Guidance)
		}
		for _, location := range r.TestReferences {
			fmt.Fprintf(w, "    Changed test file mentions this method and path at %s. Check the assertion.\n", location)
		}
		for j, p := range r.Probes {
			if j == 5 {
				fmt.Fprintf(w, "    %d more probe references. Use --format json for all matches.\n", len(r.Probes)-j)
				break
			}
			if p.Chart != "" {
				fmt.Fprintf(w, "    Possible %s in Helm chart %s  %s  Render the chart to verify.\n", p.Kind, p.Chart, p.Location)
				continue
			}
			target := p.Workload
			if p.Namespace != "" {
				target = p.Namespace + "/" + target
			}
			fmt.Fprintf(w, "    Current %s in %s  %s\n", p.Kind, target, p.Location)
		}
		for j, c := range r.Callers {
			if j == 5 {
				fmt.Fprintf(w, "    %d more call sites. Use --format json for all matches.\n", len(r.Callers)-j)
				break
			}
			fmt.Fprintf(w, "    Possible caller %s  %s\n", c.Consumer, c.Evidence)
		}
	}
}
