package cli

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"

	"github.com/spf13/cobra"

	"github.com/ashita-ai/tessera/internal/discovery"
	"github.com/ashita-ai/tessera/internal/domain"
	"github.com/ashita-ai/tessera/internal/engine"
)

// ErrBreaking lets main set a failing exit status without polluting JSON output.
var ErrBreaking = errors.New("breaking changes detected")

type reviewReport struct {
	hasEdits   bool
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
	beforeName string
	Callers    []domain.InferredDepInfo `json:"callers,omitempty"`
	CallerNote string                   `json:"caller_note,omitempty"`
	Path       string                   `json:"path"`
	Diff       *domain.DiffResult       `json:"diff,omitempty"`
	Error      string                   `json:"error,omitempty"`
}

func newReviewCmd() *cobra.Command {
	var base, head, format string
	var callers, routes, failWire bool
	cmd := &cobra.Command{
		Use:     "review [directory]",
		Short:   "Check changed contracts against a local Git revision without a server",
		Example: "  tessera review\n  tessera review --head HEAD --routes\n  tessera review --base origin/main --callers --format json",
		Args:    cobra.MaximumNArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			if err := validateFormat(format); err != nil {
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
			if callers || routes {
				var index reviewCallerIndex
				index.annotate(cmd.Context(), dir, report, routes)
			}
			if format == "json" {
				if err := json.NewEncoder(cmd.OutOrStdout()).Encode(report); err != nil {
					return err
				}
			} else {
				report.print(cmd.OutOrStdout())
			}
			if report.Invalid > 0 {
				return fmt.Errorf("could not check %d contract(s)", report.Invalid)
			}
			if report.Breaking > 0 {
				return ErrBreaking
			}
			if report.RouteScan != nil && report.RouteScan.Error != "" {
				return errors.New("could not compare HTTP routes")
			}
			if scan := report.WireScan; failWire && scan != nil {
				if scan.Error != "" || len(scan.Issues) > 0 {
					return errors.New("Go JSON review incomplete")
				}
				if len(scan.Groups) > 0 {
					return errors.New("Go JSON changes require review")
				}
			}
			return nil
		},
	}
	cmd.Flags().StringVar(&base, "base", "HEAD", "Local Git baseline (defaults to the first parent with --head)")
	cmd.Flags().StringVar(&head, "head", "", "Compare a local Git revision instead of the tracked working tree, without checking it out")
	cmd.Flags().BoolVar(&failWire, "fail-on-wire", false, "Fail on Go JSON field advisories or incomplete Go JSON comparison")
	cmd.Flags().BoolVar(&callers, "callers", false, "Scan the base revision for possible callers of breaking operations")
	cmd.Flags().BoolVar(&routes, "routes", false, "Also check for missing HTTP registrations in tracked source (advisory, includes --callers)")
	cmd.Flags().StringVarP(&format, "format", "f", "table", "Output format (table|json)")
	return cmd
}

func (r reviewReport) print(w io.Writer) {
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

// Git's raw format supplies old blob IDs and NUL-delimited paths. This also
// handles renamed files and nested working directories without checking out a tree.
func reviewGit(ctx context.Context, dir, base string) (*reviewReport, error) {
	return reviewRange(ctx, dir, base, "")
}

func reviewRange(ctx context.Context, dir, base, head string) (*reviewReport, error) {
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
	var target string
	var err error
	if head != "" {
		target, err = resolveReviewBase(ctx, dir, head)
		if err != nil {
			return nil, fmt.Errorf("resolve --head: %w", err)
		}
	}
	// Pin the first parent to the resolved object, even if a branch moves.
	baseRef := base
	if target != "" && base == head+"^1" {
		baseRef = target + "^1"
	}
	commit, err := resolveReviewBase(ctx, dir, baseRef)
	if err != nil {
		return nil, err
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
	reg := newEngineRegistry()
	report := &reviewReport{Base: base, BaseCommit: commit, HeadCommit: target, Files: []reviewFile{}, hasEdits: raw != ""}
	wireDirs := map[string]bool{}
	var protoEdits []protoEdit
	for raw != "" {
		var header, oldPath, path string
		header, raw, _ = strings.Cut(raw, "\x00")
		fields := strings.Fields(header)
		if len(fields) != 5 {
			return nil, fmt.Errorf("unexpected Git diff header %q", header)
		}
		oldPath, raw, _ = strings.Cut(raw, "\x00")
		path = oldPath
		if strings.HasPrefix(fields[4], "R") {
			path, raw, _ = strings.Cut(raw, "\x00")
		}
		for _, name := range []string{oldPath, path} {
			if wireFile(name) {
				wireDirs[filepath.ToSlash(filepath.Dir(name))] = true
			}
		}
		if !specExtension(path) && !specExtension(oldPath) {
			continue
		}
		var before, after string
		oldFile := strings.HasPrefix(fields[0], ":100")
		newFile := strings.HasPrefix(fields[1], "100")
		if oldFile {
			before, err = git("cat-file", "blob", fields[2])
			if err != nil {
				return nil, fmt.Errorf("read baseline %s: %w", oldPath, err)
			}
		}
		if newFile && target != "" {
			after, err = git("cat-file", "blob", fields[3])
			if err != nil {
				return nil, fmt.Errorf("read candidate %s: %w", path, err)
			}
		} else if newFile {
			data, err := root.ReadFile(path)
			if err != nil {
				return nil, err
			}
			after = string(data)
		}
		proto, wasSpec := discovery.DetectSpec(oldPath, before)
		wasSpec = wasSpec && oldFile
		if !wasSpec {
			var ok bool
			proto, ok = discovery.DetectSpec(path, after)
			if !ok || !newFile {
				continue
			}
		}
		if proto == domain.ProtocolGRPC {
			protoEdits = append(protoEdits, protoEdit{beforeName: oldPath, afterName: path, before: before, after: after, existed: wasSpec, exists: newFile})
			continue
		}
		diff, err := reviewSpec(reg, proto, before, after, wasSpec, newFile)
		report.record(reviewFile{Path: path, beforeName: oldPath, Diff: diff}, err)
	}
	if len(protoEdits) > 0 {
		if err := report.reviewProtoEdits(ctx, root, protoEdits, reg); err != nil {
			return nil, err
		}
		slices.SortFunc(report.Files, func(a, b reviewFile) int { return strings.Compare(a.Path, b.Path) })
	}
	if len(wireDirs) > 0 {
		report.compareWire(ctx, root, wireDirs)
		if err := ctx.Err(); err != nil {
			return nil, err
		}
	}
	return report, nil
}

func specExtension(path string) bool {
	switch strings.ToLower(filepath.Ext(path)) {
	case ".graphql", ".graphqls", ".gql", ".proto", ".yaml", ".yml", ".json":
		return true
	}
	return false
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
