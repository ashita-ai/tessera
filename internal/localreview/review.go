package localreview

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"slices"
	"strings"

	"github.com/ashita-ai/tessera/internal/discovery"
	"github.com/ashita-ai/tessera/internal/domain"
	"github.com/ashita-ai/tessera/internal/engine"
	graphqlengine "github.com/ashita-ai/tessera/internal/engine/graphql"
	grpcengine "github.com/ashita-ai/tessera/internal/engine/grpc"
	"github.com/ashita-ai/tessera/internal/engine/openapi"
)

func newEngineRegistry() *engine.Registry {
	return engine.NewRegistry(openapi.New(), grpcengine.New(), graphqlengine.New())
}

// ErrBreaking lets main set a failing exit status without polluting JSON output.
var ErrBreaking = errors.New("breaking changes detected")

type Report struct {
	SQL              *SQLReview `json:"sql_review,omitempty"`
	basePayloads     map[reviewOperation]*discovery.QueuePayload
	SharedComponents []SharedComponentGap `json:"shared_component_gaps,omitempty"`
	candidate        *reviewCallerIndex
	edits            gitEdits
	freeze           bool
	HeadCommit       string              `json:"head_commit,omitempty"`
	WireScan         *WireScan           `json:"wire_scan,omitempty"`
	RouteScan        *RouteScan          `json:"route_scan,omitempty"`
	BaseCommit       string              `json:"base_commit"`
	CallerScan       *CallerScan         `json:"caller_scan,omitempty"`
	ServerScan       *ServerLookupStatus `json:"server_scan,omitempty"`
	Base             string              `json:"base"`
	Files            []File              `json:"files"`
	Breaking         int                 `json:"breaking_count"`
	Invalid          int                 `json:"invalid_count"`
}

type File struct {
	decoders         map[string]*discovery.QueueDecoder
	subscribers      map[string][]BriefEvidence
	watches          map[string]*WatchArguments
	emptyRange       *openapi.EmptyRangeError
	Reference        *ReferenceSites `json:"unresolved_reference,omitempty"`
	reads            map[string][]discovery.ResponseRead
	Partial          *PartialReview `json:"partial_review,omitempty"`
	declarations     []domain.InferredDepInfo
	callerIncomplete bool
	beforeName       string
	Callers          []domain.InferredDepInfo `json:"callers,omitempty"`
	ServerConsumers  []ServerConsumer         `json:"server_consumers,omitempty"`
	CallerNote       string                   `json:"caller_note,omitempty"`
	Path             string                   `json:"path"`
	Diff             *domain.DiffResult       `json:"diff,omitempty"`
	Error            string                   `json:"error,omitempty"`
}

// Options configures a local Git contract review.
type Options struct {
	Base    string
	Head    string
	Callers bool
	Routes  bool
	Freeze  bool
	Server  *ServerConfig
}

// Review compares tracked contracts and Go JSON types between a Git baseline
// and either the tracked working tree or a target commit.
func Review(ctx context.Context, dir string, opts Options) (*Report, error) {
	base := opts.Base
	if base == "" {
		if opts.Head != "" {
			base = opts.Head + "^1"
		} else {
			base = "HEAD"
		}
	}
	report, err := reviewRange(ctx, dir, base, opts.Head)
	if err != nil {
		return nil, err
	}
	report.freeze = opts.Freeze
	var index reviewCallerIndex
	if opts.Callers || opts.Routes || opts.Freeze {
		index.annotate(ctx, dir, report, opts.Routes || opts.Freeze)
	}
	if opts.Server != nil {
		report.enrichFromServer(ctx, dir, &index, opts.Server)
	}
	return report, nil
}

// Frozen reports whether compatibility freeze mode is enabled for this review.
func (report *Report) Frozen() bool {
	return report.freeze
}

func (report *Report) GateError(failWire bool) error {
	if report.Invalid > 0 {
		return fmt.Errorf("could not check %d contract(s)", report.Invalid)
	}
	if report.Breaking > 0 {
		return ErrBreaking
	}
	if report.freeze && len(report.SharedComponents) > 0 {
		return errors.New("compatibility freeze requires comparison of changed shared OpenAPI components")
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
	if report.freeze && slices.ContainsFunc(report.RouteScan.Responses, discovery.ResponseMapChange.WriterRisk) {
		return errors.New("compatibility freeze requires review of changed or unresolved Go response keys")
	}
	return nil
}

func ResolveBase(ctx context.Context, dir, base string) (string, error) {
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

func ResolvePair(ctx context.Context, dir, base, head string) (string, string, error) {
	var target string
	var err error
	if head != "" {
		target, err = ResolveBase(ctx, dir, head)
		if err != nil {
			return "", "", fmt.Errorf("cannot resolve --head %q to a local commit in %s", head, dir)
		}
	}
	// Pin the first parent to the resolved object, even if a branch moves.
	baseRef := base
	if target != "" && base == head+"^1" {
		baseRef = target + "^1"
	}
	commit, err := ResolveBase(ctx, dir, baseRef)
	if err != nil {
		return "", "", err
	}
	return commit, target, nil
}

func reviewRange(ctx context.Context, dir, base, head string) (*Report, error) {
	commit, target, err := ResolvePair(ctx, dir, base, head)
	if err != nil {
		return nil, err
	}
	return reviewResolved(ctx, dir, base, commit, target, true)
}

// A local session keeps the first successfully resolved working-tree
// baseline even if the comparison fails or the branch subsequently moves.
// Historical sessions already supply a pinned pair. The caller serializes
// access to frozenBase.
func reviewFrozenRange(ctx context.Context, dir, base, head string, frozenBase *string) (*Report, error) {
	if head == "" {
		if *frozenBase == "" {
			commit, err := ResolveBase(ctx, dir, base)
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
func reviewResolved(ctx context.Context, dir, base, commit, target string, evidence bool) (*Report, error) {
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
	report := &Report{Base: base, BaseCommit: commit, HeadCommit: target, edits: edits}
	blob := func(id string) (string, error) { return git("cat-file", "blob", id) }
	if err := report.reviewSpecs(ctx, root, edits, blob); err != nil {
		return nil, err
	}
	if dirs := edits.goDirs(); len(dirs) > 0 {
		report.compareWire(ctx, root, dirs, evidence)
	}
	if evidence {
		report.reviewSQL(ctx, dir)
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

func (report *Report) reviewSpecs(ctx context.Context, root *os.Root, edits gitEdits, blob func(string) (string, error)) error {
	reg := newEngineRegistry()
	report.Files = []File{}
	var protoEdits []protoEdit
	fragments := map[string]bool{}
	considerFragment := func(file, raw string) {
		if specKind(file) == domain.ProtocolOpenAPI && discovery.ComponentCandidate(raw) && openapi.IsComponentFragment(raw) {
			fragments[file] = true
		}
	}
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
			file := File{Path: newName, beforeName: oldName, Diff: diff}
			if err != nil && exists && proto == domain.ProtocolOpenAPI {
				file.diagnoseOpenAPI(err, before, after)
			}
			report.record(file, err)
		}
		considerFragment(oldPath, before)
		considerFragment(path, after)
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
	if len(fragments) > 0 {
		if err := report.sharedComponents(ctx, root.Name(), edits, fragments); err != nil {
			return fmt.Errorf("check shared OpenAPI components: %w", err)
		}
	}
	if len(protoEdits) > 0 {
		if err := report.reviewProtoEdits(ctx, root, protoEdits, reg); err != nil {
			return err
		}
		slices.SortFunc(report.Files, func(a, b File) int { return strings.Compare(a.Path, b.Path) })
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
