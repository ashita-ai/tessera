package gosource

import "testing"

func TestModulesResolve(t *testing.T) {
	modules := Modules{
		".": ModuleAt(".", "module example.org/root"),
		"web": ModuleAt("web", `module example.org/web
replace (
	example.org/root => ..
	example.org/root/api => "../shared"
	example.org/external => ../../outside
	example.org/missing => ./missing
	example.org/remote => example.org/fork v1.0.0
	example.org/pinned v1.0.0 => ../shared
	example.org/duplicate => ../shared
	example.org/duplicate => ..
)`),
		"shared": ModuleAt("shared", "module example.org/shared"),
		"bad":    ModuleAt("bad", "module foo\nbad"),
	}
	for _, tt := range []struct{ file, imported, want string }{
		{"main.go", "example.org/root", "."},
		{"main.go", "example.org/root/pkg", "pkg"},
		{"main.go", "example.org/rooted/pkg", ""},
		{"main.go", "example.org/root/web/pkg", ""},
		{"main.go", "example.org/root/bad", ""},
		{"main.go", "example.org/web/pkg", ""},
		{"web/service/main.go", "example.org/web", "web"},
		{"web/service/main.go", "example.org/root/pkg", "pkg"},
		{"web/main.go", "example.org/root/api", "shared"},
		{"web/main.go", "example.org/root/api/pkg", "shared/pkg"},
		{"web/main.go", "example.org/root/apiary", "apiary"},
		{"web/main.go", "example.org/external", ""},
		{"web/main.go", "example.org/missing", ""},
		{"web/main.go", "example.org/remote", ""},
		{"web/main.go", "example.org/pinned", ""},
		{"web/main.go", "example.org/duplicate", ""},
		{"web/main.go", "example.org/web/../shared", ""},
		{"web/main.go", "example.org/web/..\\shared", ""},
		{"web/main.go", "example.org/web/C:/shared", ""},
		{"/web/main.go", "example.org/root", ""},
		{"bad/main.go", "example.org/root", ""},
	} {
		if got := modules.Resolve(tt.file, tt.imported); got != tt.want {
			t.Errorf("Resolve(%q,%q)=%q, want %q", tt.file, tt.imported, got, tt.want)
		}
	}
}
