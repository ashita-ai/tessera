package cli

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"slices"
	"strings"

	"github.com/spf13/cobra"

	"github.com/ashita-ai/tessera/internal/discovery"
	"github.com/ashita-ai/tessera/internal/domain"
	"github.com/ashita-ai/tessera/internal/engine"
	"github.com/ashita-ai/tessera/internal/engine/openapi"
)

// ErrBreaking lets main set a failing exit status without polluting JSON output.
var ErrBreaking = errors.New("breaking changes detected")

type reviewReport struct {
	candidate  *reviewCallerIndex
	edits      gitEdits
	freeze     bool
	HeadCommit string            `json:"head_commit,omitempty"`
	WireScan   *reviewWireScan   `json:"wire_scan,omitempty"`
	RouteScan  *reviewRouteScan  `json:"route_scan,omitempty"`
	BaseCommit string            `json:"base_commit"`
	CallerScan *reviewCallerScan `json:"caller_scan,omitempty"`
	Base       string            `json:"base"`
	Files      []reviewFile      `json:"files"`
	Breaking   int               `json:"breaking_count"`
	Invalid    int               `json:"invalid_count"`
}

type reviewFile struct {
	watches          map[string]*watchArguments
	emptyRange       *openapi.EmptyRangeError
	Reference        *referenceSites `json:"unresolved_reference,omitempty"`
	reads            map[string]discovery.ResponseRead
	Partial          *partialReview `json:"partial_review,omitempty"`
	declarations     []domain.InferredDepInfo
	callerIncomplete bool
	beforeName       string
	Callers          []domain.InferredDepInfo `json:"callers,omitempty"`
	CallerNote       string                   `json:"caller_note,omitempty"`
	Path             string                   `json:"path"`
	Diff             *domain.DiffResult       `json:"diff,omitempty"`
	Error            string                   `json:"error,omitempty"`
}

func newReviewCmd() *cobra.Command {
	var base, head, format, findingID string
	var limit, offset int
	var callers, routes, failWire, freeze bool
	cmd := &cobra.Command{
		Use:     "review [directory]",
		Short:   "Check changed contracts against a local Git revision without a server",
		Example: "  tessera review --format brief\n  tessera review --base origin/main --freeze --format brief\n  tessera review --head HEAD --routes\n  tessera review --base origin/main --callers --format json",
		Args:    cobra.MaximumNArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			if freeze {
				if cmd.Flags().Changed("routes") && !routes ||
					cmd.Flags().Changed("callers") && !callers ||
					cmd.Flags().Changed("fail-on-wire") && !failWire {
					return errors.New("--freeze requires route, caller and Go JSON checks. Remove the conflicting false flag")
				}
				routes, callers = true, true
			}
			if format == "brief" {
				if limit < 1 || limit > 20 || offset < 0 {
					return errors.New("brief requires --limit 1..20 and a nonnegative --offset")
				}
				if !cmd.Flags().Changed("callers") {
					callers = true
				}
				if !cmd.Flags().Changed("routes") {
					routes = callers
				}
				if routes && !callers {
					return errors.New("--routes requires --callers in brief output")
				}
			} else if cmd.Flags().Changed("finding") || cmd.Flags().Changed("limit") || cmd.Flags().Changed("offset") {
				return errors.New("--finding, --limit and --offset require --format brief")
			} else if err := validateFormat(format); err != nil {
				return err
			}
			dir := "."
			if len(args) > 0 {
				dir = args[0]
			}
			if cmd.Flags().Changed("head") && strings.TrimSpace(head) == "" {
				return errors.New("--head requires a local Git revision")
			}
			if head != "" && !cmd.Flags().Changed("base") {
				base = head + "^1"
			}
			report, err := reviewRange(cmd.Context(), dir, base, head)
			if err != nil {
				return err
			}
			report.freeze = freeze
			if callers || routes {
				var index reviewCallerIndex
				index.annotate(cmd.Context(), dir, report, routes)
			}
			if format == "brief" {
				brief, err := report.brief(briefPage{limit: limit, offset: offset, id: findingID}, failWire)
				if err != nil {
					return err
				}
				if err := json.NewEncoder(cmd.OutOrStdout()).Encode(brief); err != nil {
					return err
				}
			} else if format == "json" {
				if err := json.NewEncoder(cmd.OutOrStdout()).Encode(report); err != nil {
					return err
				}
			} else {
				report.print(cmd.OutOrStdout())
			}
			return report.gateError(failWire)
		},
	}
	cmd.Flags().StringVar(&base, "base", "HEAD", "Local Git baseline (defaults to the first parent with --head)")
	cmd.Flags().StringVar(&head, "head", "", "Compare a local Git revision instead of the tracked working tree, without checking it out")
	cmd.Flags().BoolVar(&freeze, "freeze", false, "Enforce a compatibility freeze. Also block Go JSON findings, missing HTTP registrations and incomplete checks (includes --fail-on-wire, --routes and --callers)")
	cmd.Flags().BoolVar(&failWire, "fail-on-wire", false, "Fail on Go JSON field advisories or incomplete Go JSON comparison")
	cmd.Flags().BoolVar(&callers, "callers", false, "Scan base callers of breaking operations and link Go JSON decodes to HTTP calls")
	cmd.Flags().BoolVar(&routes, "routes", false, "Also check for missing HTTP registrations in tracked source (advisory, includes --callers)")
	cmd.Flags().StringVarP(&format, "format", "f", "table", "Output format (table|json|brief). Brief JSON includes callers and routes")
	cmd.Flags().StringVar(&findingID, "finding", "", "Show one brief finding by ID and page through evidence or partial hints")
	cmd.Flags().IntVar(&limit, "limit", 5, "Findings per brief, or items per finding with --finding (1..20)")
	cmd.Flags().IntVar(&offset, "offset", 0, "Skip ranked findings, or items within --finding")
	return cmd
}

func (report *reviewReport) gateError(failWire bool) error {
	if report.Invalid > 0 {
		return fmt.Errorf("could not check %d contract(s)", report.Invalid)
	}
	if report.Breaking > 0 {
		return ErrBreaking
	}
	if report.freeze && report.RouteScan == nil {
		return errors.New("compatibility freeze requires an HTTP route comparison")
	}
	if report.RouteScan != nil && report.RouteScan.Error != "" {
		return errors.New("could not compare HTTP routes")
	}
	if scan := report.WireScan; (failWire || report.freeze) && scan != nil {
		if scan.Error != "" || len(scan.Issues) > 0 {
			return errors.New("Go JSON review incomplete")
		}
		if len(scan.Groups) > 0 {
			return errors.New("Go JSON changes require review")
		}
	}
	if report.freeze && len(report.RouteScan.Removed) > 0 {
		return errors.New("compatibility freeze blocks missing HTTP registrations")
	}
	return nil
}

func (r reviewReport) print(w io.Writer) {
	if r.freeze {
		fmt.Fprintln(w, "Compatibility freeze active. Go JSON advisories, missing HTTP registrations and incomplete comparisons also block this check.")
	}
	if r.HeadCommit != "" {
		fmt.Fprintf(w, "Comparing %.12s → %.12s\n", r.BaseCommit, r.HeadCommit)
	}
	if r.WireScan != nil {
		r.WireScan.print(w)
	}
	if r.RouteScan != nil {
		r.RouteScan.print(w)
	}
	if scan := r.CallerScan; scan != nil {
		fmt.Fprintf(w, "Caller scan at %.12s. %s\n", scan.Commit, scan.Summary)
		if scan.Error != "" {
			fmt.Fprintf(w, "  Caller scan failed. %s\n", scan.Error)
		}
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
			file.Partial.print(w)
			continue
		}
		fmt.Fprintf(w, "%s  %s  %s\n", file.Path, file.Diff.Protocol, file.Diff.Summary)
		for _, ch := range file.Diff.Changes {
			fmt.Fprintf(w, "  [%s] %s  %s\n", ch.Severity, ch.Code, ch.Message)
			if ch.Suggestion != "" {
				fmt.Fprintf(w, "    %s\n", ch.Suggestion)
			}
		}
		file.printCallers(w)
	}
	fmt.Fprintf(w, "\nCompared %d tracked contract(s) with %s. %d breaking change(s), %d invalid file(s).\n", len(r.Files), r.Base, r.Breaking, r.Invalid)
}

func resolveReviewBase(ctx context.Context, dir, base string) (string, error) {
	if strings.TrimSpace(base) == "" {
		return "", errors.New("--base requires a local Git revision")
	}
	out, err := reviewGitCommand(ctx, dir, "rev-parse", "--verify", "--end-of-options", base+"^{commit}").Output()
	if err != nil {
		return "", fmt.Errorf("cannot resolve %q in %s: %w. Use --base with a local commit or run tessera scan to inspect a project without a Git baseline", base, dir, err)
	}
	commit := strings.TrimSpace(string(out))
	if !reviewObjectID.MatchString(commit) {
		return "", fmt.Errorf("unexpected commit ID for %q", base)
	}
	return commit, nil
}

func resolveReviewPair(ctx context.Context, dir, base, head string) (string, string, error) {
	var target string
	var err error
	if head != "" {
		target, err = resolveReviewBase(ctx, dir, head)
		if err != nil {
			return "", "", fmt.Errorf("cannot resolve --head %q to a local commit in %s", head, dir)
		}
	}
	// Pin the first parent to the resolved object, even if a branch moves.
	baseRef := base
	if target != "" && base == head+"^1" {
		baseRef = target + "^1"
	}
	commit, err := resolveReviewBase(ctx, dir, baseRef)
	if err != nil {
		return "", "", err
	}
	return commit, target, nil
}

func reviewRange(ctx context.Context, dir, base, head string) (*reviewReport, error) {
	commit, target, err := resolveReviewPair(ctx, dir, base, head)
	if err != nil {
		return nil, err
	}
	return reviewResolved(ctx, dir, base, commit, target, true)
}

// A local session keeps the first successfully resolved working-tree
// baseline even if the comparison fails or the branch subsequently moves.
// Historical sessions already supply a pinned pair. The caller serializes
// access to frozenBase.
func reviewFrozenRange(ctx context.Context, dir, base, head string, frozenBase *string) (*reviewReport, error) {
	if head == "" {
		if *frozenBase == "" {
			commit, err := resolveReviewBase(ctx, dir, base)
			if err != nil {
				return nil, err
			}
			*frozenBase = commit
		}
		base = *frozenBase
	}
	report, err := reviewRange(ctx, dir, base, head)
	if err != nil {
		return nil, err
	}
	report.freeze = true
	return report, nil
}

// Summaries defer the full-tree reference search until a user opens a row.
func reviewResolved(ctx context.Context, dir, base, commit, target string, evidence bool) (*reviewReport, error) {
	git := func(args ...string) (string, error) {
		out, err := reviewGitCommand(ctx, dir, args...).Output()
		if err != nil {
			var exit *exec.ExitError
			if errors.As(err, &exit) {
				return "", fmt.Errorf("git %s: %s", args[0], strings.TrimSpace(string(exit.Stderr)))
			}
			return "", err
		}
		return string(out), nil
	}
	diffArgs := []string{"diff", "--no-ext-diff", "--no-textconv", "--raw", "--no-abbrev", "--relative", "-z", "-M", commit}
	if target != "" {
		diffArgs = append(diffArgs, target)
	}
	raw, err := git(append(diffArgs, "--", ".")...)
	if err != nil {
		return nil, err
	}
	absRoot, err := filepath.Abs(dir)
	if err != nil {
		return nil, err
	}
	root, err := os.OpenRoot(absRoot)
	if err != nil {
		return nil, err
	}
	defer root.Close()
	edits, rest, err := parseEdits(raw)
	if err != nil || rest != "" {
		return nil, errors.New("invalid Git diff")
	}
	report := &reviewReport{Base: base, BaseCommit: commit, HeadCommit: target, edits: edits}
	blob := func(id string) (string, error) { return git("cat-file", "blob", id) }
	if err := report.reviewSpecs(ctx, root, edits, blob); err != nil {
		return nil, err
	}
	if dirs := edits.goDirs(); len(dirs) > 0 {
		report.compareWire(ctx, root, dirs, evidence)
	}
	return report, ctx.Err()
}

type gitEdit struct {
	oldName, name string
	// Empty for a side with no regular file. The working tree may use a
	// zero object ID for tracked content that is not in Git yet.
	before, after string
}
type gitEdits []gitEdit

// Parse one NUL-delimited raw diff. In a batch the next commit ID follows
// the final path. A filename resembling a hash is never a record separator.
func parseEdits(raw string) (gitEdits, string, error) {
	var edits gitEdits
	for strings.HasPrefix(raw, ":") {
		header, tail, _ := strings.Cut(raw, "\x00")
		fields := strings.Fields(header)
		if len(fields) != 5 || !reviewObjectID.MatchString(fields[2]) || !reviewObjectID.MatchString(fields[3]) {
			return nil, "", errors.New("invalid Git diff header")
		}
		var item gitEdit
		var ok bool
		item.oldName, raw, ok = strings.Cut(tail, "\x00")
		item.name = item.oldName
		if strings.HasPrefix(fields[4], "R") {
			item.name, raw, ok = strings.Cut(raw, "\x00")
		}
		if !ok || item.name == "" || item.oldName == "" {
			return nil, "", errors.New("invalid Git diff path")
		}
		if strings.HasPrefix(fields[0], ":100") {
			item.before = fields[2]
		}
		if strings.HasPrefix(fields[1], "100") {
			item.after = fields[3]
		}
		edits = append(edits, item)
	}
	return edits, raw, nil
}

func (edits gitEdits) goDirs() map[string]bool {
	dirs := map[string]bool{}
	for _, edit := range edits {
		for _, name := range []string{edit.oldName, edit.name} {
			if wireFile(name) {
				dirs[path.Dir(name)] = true
			}
		}
	}
	return dirs
}

func (report *reviewReport) reviewSpecs(ctx context.Context, root *os.Root, edits gitEdits, blob func(string) (string, error)) error {
	reg := newEngineRegistry()
	report.Files = []reviewFile{}
	var protoEdits []protoEdit
	var err error
	for _, edit := range edits {
		oldPath, path := edit.oldName, edit.name
		if !specExtension(path) && !specExtension(oldPath) {
			continue
		}
		var before, after string
		// A rename to a different protocol or an undiscoverable extension
		// removes the former contract even when the blobs are identical.
		oldFile := edit.before != "" && specExtension(oldPath)
		newFile := edit.after != "" && specExtension(path)
		if oldFile {
			before, err = blob(edit.before)
			if err != nil {
				return fmt.Errorf("read baseline %s: %w", oldPath, err)
			}
		}
		if newFile && report.HeadCommit != "" {
			after, err = blob(edit.after)
			if err != nil {
				return fmt.Errorf("read candidate %s: %w", path, err)
			}
		} else if newFile {
			data, err := root.ReadFile(path)
			if err != nil {
				return err
			}
			after = string(data)
		}
		compare := func(proto domain.Protocol, oldName, newName string, existed, exists bool) {
			if proto == domain.ProtocolGRPC {
				protoEdits = append(protoEdits, protoEdit{beforeName: oldName, afterName: newName, before: before, after: after, existed: existed, exists: exists})
				return
			}
			diff, err := reviewSpec(reg, proto, before, after, existed, exists)
			file := reviewFile{Path: newName, beforeName: oldName, Diff: diff}
			if err != nil && exists && proto == domain.ProtocolOpenAPI {
				file.diagnoseOpenAPI(err, before, after)
			}
			report.record(file, err)
		}
		oldProtocol, wasSpec := discovery.DetectSpec(oldPath, before)
		if oldFile && wasSpec {
			if newFile && specKind(path) == oldProtocol {
				// Always validate the candidate, even if a malformed version
				// marker would make discovery skip it.
				compare(oldProtocol, oldPath, path, true, true)
				continue
			}
			compare(oldProtocol, oldPath, oldPath, true, false)
		}
		if newFile {
			if protocol, ok := discovery.DetectSpec(path, after); ok {
				compare(protocol, path, path, false, true)
			}
		}
	}
	if len(protoEdits) > 0 {
		if err := report.reviewProtoEdits(ctx, root, protoEdits, reg); err != nil {
			return err
		}
		slices.SortFunc(report.Files, func(a, b reviewFile) int { return strings.Compare(a.Path, b.Path) })
	}
	return ctx.Err()
}

func specExtension(path string) bool { return specKind(path) != "" }

func specKind(path string) domain.Protocol {
	switch strings.ToLower(filepath.Ext(path)) {
	case ".graphql", ".graphqls", ".gql":
		return domain.ProtocolGraphQL
	case ".proto":
		return domain.ProtocolGRPC
	case ".yaml", ".yml", ".json":
		return domain.ProtocolOpenAPI
	}
	return ""
}

func reviewSpec(reg *engine.Registry, proto domain.Protocol, before, after string, existed, exists bool) (*domain.DiffResult, error) {
	eng, err := reg.Get(proto)
	if err != nil {
		return nil, err
	}
	if existed && exists {
		return eng.Diff(before, after, domain.CompatBackward)
	}
	var change domain.DiffChange
	if exists {
		parsed, err := eng.Parse(after)
		if err != nil {
			return nil, err
		}
		change = domain.DiffChange{Code: "CONTRACT_ADDED", Direction: "operation", Severity: domain.SeverityInfo, Message: fmt.Sprintf("New contract with %d operation(s)", len(parsed.Operations))}
	} else {
		change = domain.DiffChange{Code: "CONTRACT_REMOVED", Direction: "operation", Severity: domain.SeverityBreaking, Message: "The contract file was removed"}
	}
	return engine.FinalizeDiff(proto, domain.CompatBackward, []domain.DiffChange{change}), nil
}
