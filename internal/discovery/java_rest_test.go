package discovery

import (
	"maps"
	"slices"
	"strings"
	"testing"
	"testing/fstest"
)

func TestJavaRestHandlerRoutes(t *testing.T) {
	const src = `package service;
public final class Document extends BaseRestHandler {
    @Override
    public List<Route> routes() {
        return List.of(
            new Route(GET, "/items/{id}"),
            new Route(RestRequest.Method.HEAD, "/items/{id}"),
            new Route(POST, PREFIX + "/new"),
            new Route(PUT, "/change" + suffix),
            new Route(UNKNOWN, "/no"),
            new Route(GET, "/wrong?token=hidden")
        );
    }
    public List<Route> examples(){ return List.of(new Route(POST,"/example")); }
    @Override
    protected RestChannelConsumer prepareRequest(final RestRequest request, NodeClient client) {
        return answer(request);
    }
}
class Other {
 public List<Route> routes(){ return List.of(new Route(DELETE, "/other")); }
}
`
	const file = "src/main/java/service/Document.java"
	sig := newCodeSignals()
	analyzeJavaRoutes(sig, file, src)
	want := map[string]string{"GET /items/{id}": file + ":6", "HEAD /items/{id}": file + ":7"}
	if !maps.Equal(sig.locations, want) {
		t.Fatal(sig.locations)
	}
	if len(HistoryHTTPKeys(file, src)) != 2 {
		t.Fatal("missing history keys")
	}
	spans := JavaRouteSpans(fstest.MapFS{file: &fstest.MapFile{Data: []byte(src)}}, slices.Collect(maps.Values(want)))
	for _, loc := range want {
		if got := spans[loc]; got.Name != "prepareRequest" || got.Start != 15 || got.End != 18 {
			t.Fatal(loc, got)
		}
	}
	for key, bad := range map[string]string{
		"abstract":  strings.Replace(src, "final class", "abstract class", 1),
		"unrelated": strings.Replace(src, "extends BaseRestHandler", "implements Other", 1),
		"dynamic":   strings.Replace(src, "return List.of(", "if (enabled) return List.of(", 1),
		"comment":   "/*" + src + "*/",
	} {
		s := newCodeSignals()
		analyzeJavaRoutes(s, file, bad)
		if len(s.locations) != 0 {
			t.Errorf("%s: %+v", key, s.locations)
		}
	}
	s := newCodeSignals()
	analyzeJavaRoutes(s, "src/test/java/Document.java", src)
	if len(s.locations) > 0 {
		t.Fatal(s.locations)
	}
}

const baseHandler = `package web;
public abstract class Parent extends BaseRestHandler {
    public final RestChannelConsumer prepareRequest(RestRequest request, Client c) {
        if (request != null) { return dispatch(request, c); }
        return fallback();
    }
    protected abstract RestChannelConsumer dispatch(RestRequest request, Client c);
}`

const leafHandler = `package feature;
import web.Parent;
class Items extends Parent {
    public List<Route> routes() {
        return List.of(new Route(GET, "/items"));
    }
    @Override
    public RestChannelConsumer dispatch(RestRequest request, Client c) {
        return answer();
    }
}`

func TestInheritedJavaRESTHandlers(t *testing.T) {
	for _, tc := range []struct {
		name, base, leaf, extra string
		want, span              bool
	}{
		{"explicit parent", baseHandler, leafHandler, "", true, true},
		{"unimported", baseHandler, strings.Replace(leafHandler, "import web.Parent;", "", 1), "", false, false},
		{"local", baseHandler, strings.Replace(leafHandler, "feature;\nimport web.Parent;", "web;", 1), "", true, true},
		{"overload", baseHandler, strings.Replace(leafHandler, "return answer();", "return answer(); }\n public RestChannelConsumer dispatch(RestRequest r) {return null;", 1), "", true, false},
		{"two parents", baseHandler, strings.Replace(leafHandler, "extends Parent", "extends Middle", 1), "package feature; import web.Parent; abstract class Middle extends Parent {}", true, true},
		{"duplicate", baseHandler, leafHandler, baseHandler, false, false},
		{"wrong import", baseHandler, strings.Replace(leafHandler, "import web.Parent", "import other.Parent", 1), "", false, false},
		{"wildcard", baseHandler, strings.Replace(leafHandler, "import web.Parent", "import web.*", 1), "", false, false},
		{"cycle", "package web; abstract class Parent extends Cycle {}", leafHandler, "package web; abstract class Cycle extends Parent {}", false, false},
		{"abstract leaf", baseHandler, strings.Replace(leafHandler, "class Items", "abstract class Items", 1), "", false, false},
		{"unrelated", strings.Replace(baseHandler, "BaseRestHandler", "SomethingElse", 1), leafHandler, "", false, false},
		{"no delegation", strings.Replace(baseHandler, "return dispatch(", "return elsewhere(", 1), leafHandler, "", true, false},
		{"only constructor", baseHandler, strings.Replace(leafHandler, "routes()", "other()", 1), "", false, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			sig := newCodeSignals()
			analyzeJavaRoutes(sig, "Items.java", tc.leaf)
			analyzeJavaRoutes(sig, "Parent.java", tc.base)
			analyzeJavaRoutes(sig, "Extra.java", tc.extra)
			var res AutoDetectResult
			sig.rest.resolve(nil, sig, &res)
			got := sig.locations["GET /items"]
			if (got != "") != tc.want || (len(res.InheritedHandlers) > 0) != tc.span {
				t.Fatal(sig.locations, res.InheritedHandlers)
			}
			if tc.span && res.InheritedHandlers[got].Name != "dispatch" {
				t.Fatal(res.InheritedHandlers)
			}
		})
	}
}

func TestJavaStringRouteFields(t *testing.T) {
	const source = `package api;
import endpoints.Paths;
import static endpoints.Paths.ROOT;
public class Books extends BaseRestHandler {
 public List<Route> routes() {
  return List.of(new Route(GET, ROOT + "books/{" + ID + "}"),
    new Route(POST, Paths.ROOT + "books"),
    new Route(PUT, ROOT + dynamic()),
    new Route(DELETE, Paths.UNKNOWN),
    new Route(PATCH, Paths.ROOT + OBJECT),
    new Route(GET, "/literal" + "/only"));
 }
 private static final String ID = "isbn";
 private static final Field OBJECT = new Field("isbn");
}`
	const fields = `package endpoints;
public class Paths {
 public static final String ROOT = "/v2/";
 private static class Nested { public static final String UNKNOWN = "/nested"; }
}`
	for _, tc := range []struct {
		name, handler, paths string
		duplicate, get, post bool
	}{
		{"both", source, fields, false, true, true},
		{"duplicate owner", source, fields, true, false, false},
		{"other package", source, strings.Replace(fields, "endpoints", "other", 1), false, false, false},
		{"dynamic field", source, strings.Replace(fields, `"/v2/"`, "load()", 1), false, false, false},
		{"mutable", source, strings.ReplaceAll(fields, "static final", "static"), false, false, false},
		{"shadow", strings.Replace(source, "public List", "String ROOT = load(); public List", 1), fields, false, false, true},
		{"wildcard", strings.Replace(source, "Paths.ROOT;", "Paths.*;", 1), fields, false, false, true},
		{"conflict", strings.Replace(source, "Paths.ROOT;", "Paths.ROOT; import static other.Paths.ROOT;", 1), fields, false, false, true},
		{"unknown suffix", strings.Replace(source, `"isbn"`, "key()", 1), fields, false, false, true},
		{"unsafe value", source, strings.Replace(fields, `"/v2/"`, `"/v2/?q="`, 1), false, false, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			const file = "src/main/java/api/Books.java"
			const other = "src/main/java/endpoints/Paths.java"
			tree := fstest.MapFS{file: {Data: []byte(tc.handler)}, other: {Data: []byte(tc.paths)}}
			sig := newCodeSignals()
			analyzeJavaRoutes(sig, file, tc.handler)
			analyzeJavaRoutes(sig, other, tc.paths)
			if tc.duplicate {
				analyzeJavaRoutes(sig, "duplicate/Paths.java", fields)
			}
			var result AutoDetectResult
			sig.rest.resolve(tree, sig, &result)
			want := map[string]string{"GET /literal/only": file + ":11"}
			if tc.get {
				want["GET /v2/books/{isbn}"] = file + ":6"
			}
			if tc.post {
				want["POST /v2/books"] = file + ":7"
			}
			if !maps.Equal(sig.locations, want) {
				t.Fatalf("routes %+v want %+v", sig.locations, want)
			}
			if tc.get && !slices.Equal(result.RouteConstants[file+":6"]["GET /v2/books/{isbn}"], []string{other + ":3", file + ":13"}) {
				t.Fatal(result.RouteConstants)
			}
		})
	}
}

func FuzzJavaRouteConstants(f *testing.F) {
	f.Add("ROOT", `public static final String ROOT="/books";`)
	f.Add(`Paths.ROOT + "/{id}"`, `static final String ROOT = "/books";`)
	f.Add("Paths.ROOT.getName()", `class Other { static final String ROOT = "/other"; }`)
	f.Add(`"/a" + ROOT`, "public final static String ROOT = dynamic();")
	f.Fuzz(func(t *testing.T, expression, declarations string) {
		if len(expression) > 4096 || len(declarations) > 8192 {
			t.Skip()
		}
		const file = "app/Paths.java"
		const handler = "web/Handler.java"
		fields := "package app; public class Paths { " + declarations + " }"
		src := `package web;
import app.Paths;
import static app.Paths.ROOT;
public class Handler extends BaseRestHandler {
 public List<Route> routes() { return List.of(new Route(GET, ` + expression + `)); }
}`
		tree := fstest.MapFS{file: {Data: []byte(fields)}, handler: {Data: []byte(src)}}
		scan := func(reverse bool) map[string]string {
			sig := newCodeSignals()
			if reverse {
				analyzeJavaRoutes(sig, file, fields)
			}
			analyzeJavaRoutes(sig, handler, src)
			if !reverse {
				analyzeJavaRoutes(sig, file, fields)
			}
			var res AutoDetectResult
			sig.rest.resolve(tree, sig, &res)
			for _, ops := range res.RouteConstants {
				for key, refs := range ops {
					if !sig.routes[key] || len(refs) > 16 {
						t.Fatal("unregistered constant or unbounded expression")
					}
					for _, ref := range refs {
						if !strings.HasPrefix(ref, file+":") && !strings.HasPrefix(ref, handler+":") {
							t.Fatal("unknown field site")
						}
					}
				}
			}
			return sig.locations
		}
		if !maps.Equal(scan(false), scan(true)) {
			t.Fatal("discovery depends on walk order")
		}
	})
}
