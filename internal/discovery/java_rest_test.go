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
			sig.rest.resolve(sig, &res)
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
