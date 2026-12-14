package discovery

import (
	"fmt"
	"maps"
	"path/filepath"
	"strings"
	"testing"
	"testing/fstest"

	"github.com/ashita-ai/tessera/internal/engine/openapi"
)

func TestJavaSpringMappings(t *testing.T) {
	sig := newCodeSignals()
	analyzeJavaRoutes(sig, "Library.java", `package library;
import org.springframework.web.bind.annotation.*;
import org.springframework.stereotype.Controller;
import static org.springframework.web.bind.annotation.RequestMethod.HEAD;

@RestController
@RequestMapping(path = {"/v1/books/", "/books"})
public final class Books {
    @GetMapping
    public List<Book> all() { return search(); }

    @PostMapping(consumes = "application/json", path = "/new")
    @ResponseStatus(HttpStatus.CREATED)
    public ResponseEntity<?> create(@RequestBody Book b) { return save(b); }

    @RequestMapping(
        produces = {"application/json", "application/xml"},
        method = { RequestMethod.GET, HEAD },
        value = {"{id}", "/by/{name}",}
    )
    Book fetch() { return load(); }
}

@Controller("accounts")
@RequestMapping("accounts")
class Accounts {
    @PatchMapping(value = "/{key}") void update() {}
    @PutMapping(path = {"/{key}", "/me"}) void replace() {}
    @DeleteMapping("/{key}") void remove() {}
}

@RestController class Health {
    @GetMapping("/ready") String ready() { return "ready"; }
}`)
	want := map[string]string{
		"PATCH /accounts/{key}":  "Library.java:27",
		"PUT /accounts/{key}":    "Library.java:28",
		"PUT /accounts/me":       "Library.java:28",
		"DELETE /accounts/{key}": "Library.java:29",
		"GET /ready":             "Library.java:33",
	}
	for _, prefix := range []string{"/v1/books", "/books"} {
		want["GET "+prefix] = "Library.java:9"
		want["POST "+prefix+"/new"] = "Library.java:12"
		for _, verb := range []string{"GET", "HEAD"} {
			for _, suffix := range []string{"/{id}", "/by/{name}"} {
				want[verb+" "+prefix+suffix] = "Library.java:16"
			}
		}
	}
	if !maps.Equal(sig.locations, want) {
		t.Fatalf("got %v, want %v", sig.locations, want)
	}
}

func TestJavaSpringQualifiedNames(t *testing.T) {
	sig := newCodeSignals()
	analyzeJavaRoutes(sig, "Api.java", `import org.springframework.web.bind.annotation.RequestMapping;
import static org.springframework.web.bind.annotation.RequestMethod.*;
@org.springframework.web.bind.annotation.RestController
@RequestMapping(path = "/settings", method = org.springframework.web.bind.annotation.RequestMethod.GET)
class Settings {
    @RequestMapping String read() { return ""; }
    String helper() { return ""; }
}
@org.springframework.stereotype.Controller class Pages {
    @org.springframework.web.bind.annotation.GetMapping("home") String home() { return ""; }
    @RequestMapping(method=OPTIONS, value={"/contact"}) void options() {}
}`)
	want := map[string]string{
		"GET /settings":    "Api.java:6",
		"GET /home":        "Api.java:10",
		"OPTIONS /contact": "Api.java:11",
	}
	if !maps.Equal(sig.locations, want) {
		t.Fatalf("got %v, want %v", sig.locations, want)
	}
}

func TestJavaSpringAvoidsSpeculativeRoutes(t *testing.T) {
	sig := newCodeSignals()
	analyzeJavaRoutes(sig, "Orders.java", `import org.springframework.web.bind.annotation.*;
import another.framework.PutMapping;
// @RestController class Fake { @GetMapping("/comment") void get() {} }
@RestController interface RemoteClient { @GetMapping("/remote") String get(); }
@RestController abstract class Base { @GetMapping("/abstract") void fetch() {} }
class Helper { @GetMapping("/helper") void read() {} }
@RestController @RequestMapping("${base}/x")
class Configured { @DeleteMapping("/relative") void drop() {} }
@RestController @RequestMapping({"/prefix", CONFIG})
class Mixed { @PostMapping("/missing") void create() {} }

@RestController @RequestMapping("/orders")
class Orders {
    /* @GetMapping("/old") void old() {} */
    String example = "@GetMapping(\"/example\")";
    String document = """
        A "quote" and sample controller code.
        @GetMapping("/text") void text() {}
        """;
    class Nested { @GetMapping("/nested") void nested() {} }
    void helper() { class Local { @GetMapping("/local") void local() {} } }
    @PutMapping("/another") void foreign() {}
    @other.GetMapping("/custom") void custom() {}
    @RequestMapping("/all") void all() {}
    @RequestMapping(method=OtherRequestMethod.GET, path="/wrong") void other() {}
    @GetMapping(path=PATH) void variable() {}
    @GetMapping("/dynamic" + VERSION) void concat() {}
    @GetMapping("/${version}") void property() {}
    @GetMapping("#{settings.prefix}") void expr() {}
    @GetMapping({"/first", CONSTANT}) void mixed() {}
    @GetMapping(path="/a", value="/b") void conflicting() {}
    @GetMapping("/one") @PostMapping("/two") void duplicate() {}
    @GetMapping("/**") void wildcard() {}
    @GetMapping("/{code:[0-9]+}") void regex() {}
    @GetMapping(value = """
        /textblock
        """) void multiline() {}
    @Test @GetMapping("/test") void check() {}
    @GetMapping("/actual") void actual() {}
}`)
	if !maps.Equal(sig.locations, map[string]string{"GET /orders/actual": "Orders.java:39"}) {
		t.Fatalf("unexpected Spring registration: %v", sig.locations)
	}
}

func TestJavaSpringRequiresApplicationSourceAndImports(t *testing.T) {
	const handler = `@RestController class Api { @GetMapping("/books") void list() {} }`
	const web = "import org.springframework.web.bind.annotation.*;\n"
	sig := newCodeSignals()
	for _, file := range []string{
		"ApiTest.java", "ApiTests.java", "TestApi.java", "ControllerIT.java", "src/test/java/Api.java",
		"src/integrationTest/java/Api.java", "docs/Api.java", "examples/Api.java", "src/generated/java/Api.java",
	} {
		analyzeJavaRoutes(sig, file, web+handler)
	}
	for _, prefix := range []string{
		"// " + web, "/* " + web + " */", "import org.springframework.web.bind.annotation.RestController;",
		"import org.springframework.web.bind.annotation.GetMapping;", "import custom.*;",
		web + "import other.RestController;", web + "import custom.GetMapping;",
	} {
		analyzeJavaRoutes(sig, "Books.java", prefix+handler)
	}
	if len(sig.routes) != 0 {
		t.Fatalf("unsupported registrations: %v", sig.locations)
	}
}

func TestJavaSpringBoundedExpansion(t *testing.T) {
	var paths []string
	for i := range 40 {
		paths = append(paths, fmt.Sprintf(`"/path%d"`, i))
	}
	sig := newCodeSignals()
	const source = `import org.springframework.web.bind.annotation.*;
@RestController @RequestMapping({%[1]s}) class Big {
    @GetMapping({%[1]s}) void serve() {}
}`
	analyzeJavaRoutes(sig, "Big.java", fmt.Sprintf(source, strings.Join(paths, ",")))
	if len(sig.routes) != 0 {
		t.Fatalf("expanded an excessive mapping into %d operations", len(sig.routes))
	}
}

func TestJavaSpringAutoDetectFS(t *testing.T) {
	const file = "src/main/java/com/example/catalog/Items.java"
	files := fstest.MapFS{
		"tessera.yaml": {Data: []byte("service: catalog\n")},
		"pom.xml":      {Data: []byte("<project/>")},
		file: {Data: []byte(`import org.springframework.web.bind.annotation.RestController;
import org.springframework.web.bind.annotation.GetMapping;
@RestController
class Items {
    @GetMapping("/items/{sku}") Item get() { return load(); }
}`)},
	}
	label := filepath.Join(t.TempDir(), "catalog")
	scan := func() *AutoDetectResult {
		t.Helper()
		r, err := AutoDetectFS(label, files, AutoDetectOptions{SynthesizeContracts: true})
		if err != nil {
			t.Fatal(err)
		}
		return r
	}
	initial := scan()
	const op = "GET /items/{sku}"
	if len(initial.Specs) != 1 || initial.RouteLocations["catalog"][op] != file+":5" {
		t.Fatalf("missing contract or evidence: %+v, %+v", initial.Specs, initial.RouteLocations)
	}
	spec, err := openapi.New().Parse(initial.Specs[0].Content)
	if err != nil || len(spec.Operations) != 1 || spec.Operations[0].Key != op {
		t.Fatalf("invalid inferred operation: %+v, %v", spec, err)
	}
	delete(files, file)
	removed := NewRouteIndex(initial).MissingFrom(scan())
	if len(removed) != 1 || removed[0].Route != op || removed[0].Location != file+":5" {
		t.Fatalf("missing removal evidence: %+v", removed)
	}
}
