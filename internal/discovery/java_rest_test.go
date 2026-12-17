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
