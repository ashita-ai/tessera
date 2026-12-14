package discovery

import (
	"path"

	"github.com/ashita-ai/tessera/internal/domain"
)

func workloadProject(svcs map[string]*serviceRecord, dir string) *serviceRecord {
	rec := svcs[path.Base(dir)]
	if dir == "" || rec == nil || rec.source != "kubernetes" || rec.kind != domain.NodeService || rec.hasExplicitR {
		return nil
	}
	return rec
}

// An overlay can repeat several workloads in a single manifest directory.
// Match each to one exact project name before assigning source or language.
func alignWorkloadProjects(svcs map[string]*serviceRecord, markers map[string]*projectMarker, unclaimed map[string]bool) {
	reserved := map[string]bool{}
	for name, rec := range svcs {
		dir := rec.rootPath
		if dir != "" && (rec.source != "kubernetes" || rec.hasExplicitR || markers[dir] != nil ||
			dir == "services/"+name || dir == "apps/"+name || dir == "cmd/"+name) {
			reserved[dir] = true
		}
	}

	choices := map[*serviceRecord][]string{}
	for dir, m := range markers {
		rec := workloadProject(svcs, dir)
		if rec == nil || reserved[dir] || (!m.runnable(dir) && m.lang != "java") {
			continue
		}
		// Generic directories such as "app" take their actual service name
		// from the package declaration in the regular marker pass.
		if isSimpleDirName(rec.name) && m.inferredSvc != "" && m.inferredSvc != rec.name {
			continue
		}
		// Preserve projects already contained in another service.
		nested := false
		for parent := path.Dir(dir); parent != "."; parent = path.Dir(parent) {
			p := markers[parent]
			if reserved[parent] || (p != nil && !p.workspace && p.runnable(parent)) {
				nested = true
				break
			}
		}
		if !nested {
			choices[rec] = append(choices[rec], dir)
		}
	}
	for rec, dirs := range choices {
		if len(dirs) == 1 && !reserved[rec.rootPath] {
			rec.rootPath = dirs[0]
			continue
		}
		// Prevent the first marker or the single-service fallback from
		// attributing files in competing projects to this deployment.
		for _, dir := range dirs {
			unclaimed[dir] = true
		}
	}
}
