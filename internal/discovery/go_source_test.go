package discovery

import "testing"

func TestGoDeclarationsAcrossAnalyzers(t *testing.T) {
	const prefix = "package app\n"
	const suffix = "const Topic = \"orders\"\n"
	for _, tc := range []struct {
		name, content string
		full, valid   bool
	}{
		{"http", prefix + "import \"net/http\"\n" + suffix, true, true},
		{"response", prefix + "type Receipt struct{}\n" + suffix, true, true},
		{"imports", prefix + "import \"time\"\n" + suffix, false, true},
		{"plain", prefix + suffix, false, true},
		{"broken body", prefix + "import \"net/http\"\n" + suffix + "func f(", false, false},
		{"broken declaration", prefix + suffix + "var =", false, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			src := analyzeGoSource(newCodeSignals(), "svc/app.go", tc.content)
			if src == nil || (src.full != nil) != tc.full {
				t.Fatalf("initial parse: %+v", src)
			}
			before := src.full
			q, w := newQueueContractIndex(nil), newWorkflowContractIndex(nil)
			q.observeGo("orders", src)
			after := src.full
			w.observeGo("orders", src)
			if !src.tried || (src.full != nil) != tc.valid || (tc.full && before != after) || after != src.full {
				t.Fatal("expected one shared, valid declaration parse or no declarations on invalid source")
			}
			queue := q.goDirBindings[goQueueDirKey{service: "orders", dir: "svc", name: "Topic"}].literal
			workflow := w.goDirConsts[goWorkflowDirConstKey{service: "orders", dir: "svc", name: "Topic"}]
			want := ""
			if tc.valid {
				want = "orders"
			}
			if queue != want || workflow != want {
				t.Fatalf("queue %q, workflow %q, want %q", queue, workflow, want)
			}
		})
	}
	if analyzeGoSource(newCodeSignals(), "events.pb.go", prefix+suffix) != nil {
		t.Fatal("generated files should not contribute declarations")
	}
}
