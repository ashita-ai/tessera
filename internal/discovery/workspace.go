package discovery

import (
	"context"
	"fmt"
	"io"
	"io/fs"
	"maps"
	"os"
	"path"
	"path/filepath"
	"strings"

	"github.com/ashita-ai/tessera/internal/domain"
	"github.com/ashita-ai/tessera/internal/sourcefs"
)

// Each input retains one confined directory handle until the last source
// pass. File sizes and directory caching follow the single-project scanner.
const maxWorkspaceInputs = 64

// AutoDetectWorkspace inventories local projects separately, then resolves
// calls against their combined contracts and handlers. Paths in the result
// are virtual: a directory mounts at its basename, a file at stem/filename.
// No Git commands are run, including for ownership.
func AutoDetectWorkspace(inputs []string, opts AutoDetectOptions) (*AutoDetectResult, error) {
	w, err := OpenWorkspace(inputs)
	if err != nil {
		return nil, err
	}
	defer w.Close()
	return w.Scan(context.Background(), opts, nil)
}

// AutoDetectWorkspaceInputs inventories local workspace inputs (with optional
// mount aliases) together, then resolves calls against their combined contracts
// and handlers.
func AutoDetectWorkspaceInputs(inputs []WorkspaceInput, opts AutoDetectOptions) (*AutoDetectResult, error) {
	w, err := OpenWorkspaceInputs(inputs)
	if err != nil {
		return nil, err
	}
	defer w.Close()
	return w.Scan(context.Background(), opts, nil)
}

// Workspace holds the directories selected at startup. Individual scans have
// independent inventories so a new request can see edits without retaining
// service ownership or contracts from an earlier scan.
type Workspace struct {
	roots  workspaceFS
	inputs []string
}

func OpenWorkspace(inputs []string) (*Workspace, error) {
	wrapped := make([]WorkspaceInput, len(inputs))
	for i, input := range inputs {
		wrapped[i] = WorkspaceInput{Path: input}
	}
	return OpenWorkspaceInputs(wrapped)
}

// OpenWorkspaceInputs opens a multi-project workspace from resolved inputs,
// honoring optional per-input mount aliases.
func OpenWorkspaceInputs(inputs []WorkspaceInput) (*Workspace, error) {
	if len(inputs) == 0 || len(inputs) > maxWorkspaceInputs {
		return nil, domain.InvalidInput(fmt.Sprintf("select between 1 and %d local directories or API files", maxWorkspaceInputs))
	}
	rawInputs := make([]string, len(inputs))
	for i, input := range inputs {
		if input.Name != "" {
			rawInputs[i] = input.Path + "\x01" + input.Name
		} else {
			rawInputs[i] = input.Path
		}
	}
	w := &Workspace{roots: workspaceFS{}, inputs: rawInputs}
	for i, input := range inputs {
		if err := w.roots.mount(input.Path, input.Name); err != nil {
			w.Close()
			return nil, domain.InvalidInput(fmt.Sprintf("workspace input %d: %v", i+1, err))
		}
	}
	return w, nil
}

func (w *Workspace) Close() {
	for _, m := range w.roots {
		_ = m.root.Close()
	}
}

// Scan runs visit against the same confined virtual paths used by discovery.
// The filesystem is only valid for the duration of visit.
func (w *Workspace) Scan(ctx context.Context, opts AutoDetectOptions, visit func(fs.FS, *AutoDetectResult)) (*AutoDetectResult, error) {
	cursor := sourcefs.NewCursor(ctx)
	defer cursor.Close()
	tree := workspaceFS{}
	for name, original := range w.roots {
		m := *original
		m.cursor = cursor
		// Editors often save by atomic replacement. Refresh only the selected
		// filename, never its siblings or a link, then pin it for this scan.
		if m.file != nil {
			info, err := m.root.Lstat(m.file.Name())
			if err != nil || !info.Mode().IsRegular() || info.Size() == 0 || info.Size() > 2<<20 {
				return nil, domain.InvalidInput(fmt.Sprintf("cannot read selected API file %q", m.file.Name()))
			}
			m.file = info
		}
		tree[name] = &m
	}

	combined := newScanPlan("workspace")
	combined.unclaimed = map[string]bool{}
	combined.result.serviceBindings = repoBindings{}
	combined.synthesize = opts.SynthesizeContracts && len(opts.SpecPaths) == 0
	owners := map[string]string{}
	for _, name := range sortedKeys(tree) {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		project, err := fs.Sub(tree, name)
		if err != nil {
			return nil, err
		}
		local := opts
		local.SpecPaths = nil
		if tree[name].file == nil {
			for _, filter := range opts.SpecPaths {
				filter = normalizeRelPath(filter)
				if filter == name {
					local.SpecPaths = nil
					break
				}
				local.SpecPaths = append(local.SpecPaths, strings.TrimPrefix(filter, name+"/"))
			}
		}
		plan, err := inventoryProject(filepath.Join(string(filepath.Separator), "workspace", name), newScanTree(project), local)
		if err != nil {
			return nil, domain.InvalidInput(fmt.Sprintf("workspace project %q: %v", name, err))
		}
		if file := tree[name].file; file != nil {
			if len(plan.result.Specs) == 0 {
				return nil, domain.InvalidInput(fmt.Sprintf("%q is not a supported OpenAPI, GraphQL or Protobuf file", file.Name()))
			}
			for i := range plan.result.Specs {
				plan.result.Specs[i].workspaceReference = true
			}
		}
		tree[name].indexOwners(plan.services)
		if err := combined.addProject(name, plan, owners); err != nil {
			return nil, err
		}
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	result, err := combined.analyze(tree, nil)
	if err != nil {
		return nil, err
	}
	if visit != nil && ctx.Err() == nil {
		visit(tree, result)
	}
	return result, ctx.Err()
}

// Only real declarations participate in collision detection. In particular,
// a manifest dependency may legitimately point to a service in another input,
// and shared infrastructure nodes (databases, queues, external APIs) merge
// cleanly when multiple workspace projects reference them.
func (p *scanPlan) addProject(mount string, local *scanPlan, owners map[string]string) error {
	for _, name := range sortedKeys(local.services) {
		rec := local.services[name]
		isInfra := rec.kind != "" && rec.kind != domain.NodeService
		if isInfra {
			if existing := findSharedInfraNode(p.services, name); existing != nil {
				mergeSharedInfraNode(existing, rec)
				// Ensure references in this mount still resolve to the canonical infra name.
				if existing.name != name {
					for i := range local.compose {
						if local.compose[i].producer == name {
							local.compose[i].producer = existing.name
						}
					}
				}
				continue
			}
		}
		for _, host := range append(sortedKeys(rec.aliases), name) {
			key := strings.ToLower(host)
			if other := owners[key]; other != "" && other != mount {
				return domain.InvalidInput(fmt.Sprintf("service or alias %q belongs to both %q and %q; choose distinct service names", host, other, mount))
			}
			owners[key] = mount
		}
		if rec.rootPath != "" && !fs.ValidPath(rec.rootPath) {
			return domain.InvalidInput(fmt.Sprintf("service %q has a build context outside project %q", name, mount))
		}
		rec.rootPath = path.Join(mount, rec.rootPath)
		p.services[name] = rec
	}
	for dir := range local.unclaimed {
		p.unclaimed[path.Join(mount, dir)] = true
	}
	for _, dep := range local.explicit {
		if dep.Evidence != "" {
			dep.Evidence = path.Join(mount, dep.Evidence)
		}
		p.explicit = append(p.explicit, dep)
	}
	p.kubeDeps = append(p.kubeDeps, local.kubeDeps...)
	p.compose = append(p.compose, local.compose...)

	dst, src := p.result, local.result
	for op, exports := range src.CollectorExports {
		if dst.CollectorExports == nil {
			dst.CollectorExports = map[string][]CollectorExport{}
		}
		for _, site := range exports {
			site.File = path.Join(mount, site.File)
			dst.CollectorExports[op] = append(dst.CollectorExports[op], site)
		}
	}
	for _, file := range sortedKeys(src.ComponentFragments) {
		dst.addFragment(path.Join(mount, file), src.ComponentFragments[file])
	}
	for _, file := range src.protoPaths {
		if len(dst.protoPaths) > 256 {
			break
		}
		dst.protoPaths = append(dst.protoPaths, path.Join(mount, file))
	}
	for _, spec := range src.Specs {
		spec.RelPath = path.Join(mount, spec.RelPath)
		dst.Specs = append(dst.Specs, spec)
	}
	for _, m := range src.Manifests {
		m.RelDir, m.RelPath = path.Join(mount, m.RelDir), path.Join(mount, m.RelPath)
		dst.Manifests = append(dst.Manifests, m)
	}
	for _, f := range src.ImplementationFindings {
		f.SpecPath = path.Join(mount, f.SpecPath)
		dst.ImplementationFindings = append(dst.ImplementationFindings, f)
	}
	for pattern, owner := range src.CodeOwners {
		dst.CodeOwners["/"+mount+"/"+strings.TrimPrefix(pattern, "/")] = owner
	}
	maps.Copy(dst.serviceBindings, src.serviceBindings)
	maps.Copy(dst.ServiceTeams, src.ServiceTeams)
	maps.Copy(dst.ServiceMeta, src.ServiceMeta)
	return nil
}

func findSharedInfraNode(services map[string]*serviceRecord, name string) *serviceRecord {
	if rec := services[name]; rec != nil && rec.kind != "" && rec.kind != domain.NodeService {
		return rec
	}
	lower := strings.ToLower(name)
	for _, existingName := range sortedKeys(services) {
		rec := services[existingName]
		if rec.kind != "" && rec.kind != domain.NodeService && strings.ToLower(existingName) == lower {
			return rec
		}
	}
	return nil
}

func mergeSharedInfraNode(dst, src *serviceRecord) {
	dst.rootPath = ""
	if dst.image == "" && src.image != "" {
		dst.image = src.image
	}
	if len(src.aliases) > 0 {
		if dst.aliases == nil {
			dst.aliases = map[string]string{}
		}
		for k, v := range src.aliases {
			if _, ok := dst.aliases[k]; !ok {
				dst.aliases[k] = v
			}
		}
	}
	if len(src.kubeNamespaces) > 0 {
		if dst.kubeNamespaces == nil {
			dst.kubeNamespaces = map[string]bool{}
		}
		maps.Copy(dst.kubeNamespaces, src.kubeNamespaces)
	}
	for k := range src.ifaces {
		dst.ifaces[k] = true
	}
	for k := range src.deps {
		dst.deps[k] = true
	}
	dst.envVars = append(dst.envVars, src.envVars...)
}

type workspaceMount struct {
	cursor          *sourcefs.Cursor
	root            *os.Root
	dir             fs.FileInfo
	file            fs.FileInfo // if set, the only readable file in this mount
	real            string
	soleApp, soleGo *serviceRecord
}

type workspaceFS map[string]*workspaceMount

// Preserve the independent scanner's sole-app fallback inside each input.
// In particular, cmd/<name> often serves handlers from internal/ or pkg/.
func (m *workspaceMount) indexOwners(services map[string]*serviceRecord) {
	apps, goApps := 0, 0
	for _, svc := range services {
		if svc.kind != domain.NodeService || svc.imageOnly {
			continue
		}
		apps++
		m.soleApp = svc
		if svc.language == "go" || strings.HasPrefix(svc.rootPath, "cmd/") {
			goApps++
			m.soleGo = svc
		}
	}
	if apps > 1 {
		m.soleApp = nil
	}
	if goApps > 1 {
		m.soleGo = nil
	}
}

func (w workspaceFS) fallbackOwner(rel string) *serviceRecord {
	key, _, _ := strings.Cut(rel, "/")
	m := w[key]
	if m == nil {
		return nil
	}
	base := strings.ToLower(path.Base(rel))
	if m.soleGo != nil && (base == "go.mod" || strings.HasSuffix(base, ".go")) {
		return m.soleGo
	}
	return m.soleApp
}

func (w workspaceFS) mount(input, alias string) error {
	if strings.TrimSpace(input) == "" || strings.Contains(input, "://") || strings.HasPrefix(filepath.ToSlash(input), "//") {
		return fmt.Errorf("expected a local directory or API file")
	}
	abs, err := filepath.Abs(input)
	if err != nil {
		return fmt.Errorf("invalid local path")
	}
	info, err := os.Lstat(abs)
	if err != nil {
		return fmt.Errorf("cannot access %q", filepath.Base(abs))
	}
	real, err := filepath.EvalSymlinks(abs)
	if err != nil || !info.IsDir() && !info.Mode().IsRegular() {
		return fmt.Errorf("expected a directory or regular API file, without symlinks")
	}
	m := &workspaceMount{real: real}
	name, base := info.Name(), real
	if !info.IsDir() {
		m.file, base = info, filepath.Dir(real)
		name = strings.TrimSuffix(name, filepath.Ext(name))
		if info.Size() == 0 || info.Size() > 2<<20 {
			return fmt.Errorf("API file %q must be nonempty and at most 2 MiB", info.Name())
		}
	}
	if alias != "" {
		if !validWorkspaceMountName(alias) {
			return fmt.Errorf("choose a distinct, non-hidden project basename")
		}
		name = alias
	}
	if !validWorkspaceMountName(name) {
		return fmt.Errorf("choose a distinct, non-hidden project basename")
	}
	for _, other := range sortedKeys(w) {
		prev := w[other]
		if strings.EqualFold(name, other) {
			if m.file != nil && prev.file != nil {
				return fmt.Errorf("duplicate workspace name %q; use distinct API filenames or select their separate project directories", name)
			}
			return fmt.Errorf("duplicate workspace name %q; rename one input", name)
		}
		if workspaceContains(real, prev.real) || workspaceContains(prev.real, real) {
			return fmt.Errorf("inputs %q and %q overlap; select disjoint projects", name, other)
		}
	}
	m.root, err = os.OpenRoot(base)
	if err != nil {
		return fmt.Errorf("cannot open %q", name)
	}
	w[name] = m
	m.dir, err = m.root.Stat(".")
	if err != nil || info.IsDir() && !os.SameFile(info, m.dir) {
		return fmt.Errorf("cannot access project %q", name)
	}
	if m.file != nil {
		raw, ok := readCandidate(w, path.Join(name, info.Name()), 2<<20)
		if _, detected := DetectSpec(info.Name(), string(raw)); !ok || !detected {
			return fmt.Errorf("%q is not a supported OpenAPI, GraphQL or Protobuf file", info.Name())
		}
	}
	return nil
}

func workspaceContains(base, target string) bool {
	rel, err := filepath.Rel(base, target)
	return err == nil && filepath.IsLocal(rel)
}

// Only virtual directories need a synthetic listing. A file mount never
// exposes its parent directory or allows opening an adjacent file.
type workspaceDir struct {
	fs.FileInfo
	name    string
	entries []fs.DirEntry
}

func (d *workspaceDir) Name() string               { return d.name }
func (d *workspaceDir) Stat() (fs.FileInfo, error) { return d, nil }
func (d *workspaceDir) Close() error               { return nil }
func (d *workspaceDir) Read([]byte) (int, error)   { return 0, fs.ErrInvalid }

func (d *workspaceDir) ReadDir(n int) ([]fs.DirEntry, error) {
	if n > 0 && len(d.entries) == 0 {
		return nil, io.EOF
	}
	if n <= 0 || n > len(d.entries) {
		n = len(d.entries)
	}
	out := d.entries[:n]
	d.entries = d.entries[n:]
	return out, nil
}

func (w workspaceFS) Open(name string) (fs.File, error) {
	if !fs.ValidPath(name) {
		return nil, fs.ErrInvalid
	}
	if name == "." {
		top := &workspaceDir{name: "."}
		for _, key := range sortedKeys(w) {
			top.FileInfo = w[key].dir
			top.entries = append(top.entries, fs.FileInfoToDirEntry(&workspaceDir{FileInfo: top.FileInfo, name: key}))
		}
		return top, nil
	}
	key, rel, _ := strings.Cut(name, "/")
	m := w[key]
	if m == nil {
		return nil, fs.ErrNotExist
	}
	if m.file != nil {
		if rel == "" {
			return &workspaceDir{FileInfo: m.dir, name: key, entries: []fs.DirEntry{fs.FileInfoToDirEntry(m.file)}}, nil
		}
		if rel != m.file.Name() {
			return nil, fs.ErrNotExist
		}
	}
	if m.file == nil {
		if rel == "" {
			rel = "."
		}
		return m.cursor.Open(m.root, rel)
	}
	// The standalone input has exactly one permitted basename. Pin each
	// open to the regular file selected for this scan.
	info, err := m.root.Lstat(rel)
	if err != nil || !info.Mode().IsRegular() || !os.SameFile(info, m.file) {
		return nil, fs.ErrNotExist
	}
	f, err := m.root.Open(rel)
	if err != nil {
		return nil, err
	}
	if opened, err := f.Stat(); err != nil || !opened.Mode().IsRegular() || !os.SameFile(opened, m.file) {
		_ = f.Close()
		return nil, fs.ErrNotExist
	}
	return f, nil
}
