package discovery

import (
	"fmt"
	"reflect"
	"slices"
	"strings"
	"testing"
)

const axiosAPI = `import axios from "axios"
const transport = axios.create({ timeout: 5000 })
const find = (id) => transport.get("/books/" + id)
export default { find }`

const vuePage = `<template><img><div>await api.find("fake")</div></template>
<script setup lang="ts">
import api from "./api";
const res = await api.find("one")
const title = res.data.title;
</script>
<style>.red { color: red }</style>`

func vueCalls(api, page string) *jsClientIndex {
	sig := newCodeSignals()
	analyzeJSHTTP(sig, "app/api.ts", api)
	sig.clients.vue("app/Page.vue", page)
	sig.clients.resolve()
	return &sig.clients
}

func TestVueClientInvocation(t *testing.T) {
	for _, tt := range []struct {
		from, to string
		want     bool
	}{
		{"", "", true},
		{"const res = ", "", true},
		{"const res = ", "const { data } = ", true},
		{"const res = ", "return ", true},
		{"<img>", "<Textarea />", true},
		{"import api from", "import api, { settings } from", true},
		{"import api from", "import api, { settings as api } from", false},
		{"import api from", "import type api from", false},
		{"<script setup", "<script src='other' /><script setup", false},
		{"./api", "./api.ts", true},
		{"./api", "./missing", false},
		{"./api", "./api?raw", false},
		{"api.find(\"one\")", "api.drop(\"one\")", false},
		{"await api.find(\"one\")", "await api[method](1)", false},
		{"const res =", "api.find = fake;const res =", false},
		{"const res =", "const fn = (api) => await api.find(1); const res =", false},
		{"const res =", "const fn = api => await api.find(1); const res =", false},
		{"const res =", "const api = fake; const res =", false},
		{"<script setup", "<script src='elsewhere' setup", false},
		{"lang=\"ts\"", "lang=\"yaml\"", false},
		{"</script>", "", false},
		{"</script>", "</script><script>run()</script>", false},
		{"<script", "<!-- <script", false},
		{"<script", "<template><script", false},
		{"<script", "<style><script", false},
	} {
		page := strings.Replace(vuePage, tt.from, tt.to, 1)
		got := vueCalls(axiosAPI, page)
		if len(got.reads) != 0 || tt.want && !slices.Equal(got.invocations["app/api.ts:3"], []string{"app/Page.vue:4"}) || !tt.want && len(got.invocations) != 0 {
			t.Errorf("change %q to %q: calls %+v reads %+v", tt.from, tt.to, got.invocations, got.reads)
		}
	}
	for _, replacement := range []string{"{ find, ...other }", "{ ...other, find }", "{ find, find: fake }", "{ find, get find() { return fake } }", "{ find, [key]: other }", "{ missing }"} {
		c := vueCalls(strings.Replace(axiosAPI, "{ find }", replacement, 1), vuePage)
		if len(c.invocations) > 0 {
			t.Errorf("%q: %+v", replacement, c.invocations)
		}
	}
}

func TestClientInvocationAmbiguity(t *testing.T) {
	for _, other := range []string{"app/src/api.js", "app/src/api/index.ts", "app/tsconfig.json"} {
		sig := newCodeSignals()
		config := []byte(`{"compilerOptions":{"paths":{"@/*":["src/*"]}}}`)
		sig.clients.config("app/jsconfig.json", config)
		sig.clients.vue("app/Page.vue", strings.Replace(vuePage, "./api", "@/api", 1))
		analyzeJSHTTP(sig, "app/src/api.ts", axiosAPI)
		if strings.HasSuffix(other, ".json") {
			sig.clients.config(other, config)
		} else {
			analyzeJSHTTP(sig, other, "export default null")
		}
		sig.clients.resolve()
		if len(sig.clients.invocations) != 0 {
			t.Errorf("ambiguous %s: %+v", other, sig.clients.invocations)
		}
	}
}

func FuzzClientInvocation(f *testing.F) {
	f.Add(axiosAPI, vuePage)
	f.Add(`export default {find: (id) => fetch("/books/"+id)}`, vuePage)
	f.Add(axiosAPI, strings.ReplaceAll(vuePage, "\n", "\r\n"))
	f.Add(axiosAPI, `<template><!-- <script> --><input /></template><script setup>import api from "./api"; await api.find(id);</script>`)
	f.Add(jsClientFixture, "<script>"+strings.Replace(jsPageFixture, "@/client", "./api", 1)+"</script>")
	f.Fuzz(func(t *testing.T, api, page string) {
		if len(api)+len(page) > 32<<10 {
			return
		}
		a, b := vueCalls(api, page), vueCalls(api, page)
		if !reflect.DeepEqual(a.invocations, b.invocations) || !reflect.DeepEqual(a.reads, b.reads) {
			t.Fatal("unstable evidence")
		}
		for call, refs := range a.invocations {
			if len(refs) > 64 || !strings.HasPrefix(call, "app/api.ts:") {
				t.Fatalf("invalid calls for %q", call)
			}
			for _, loc := range refs {
				var n int
				if _, err := fmt.Sscanf(loc, "app/Page.vue:%d", &n); err != nil || n < 1 || n > strings.Count(page, "\n")+1 {
					t.Fatalf("invalid line %s", loc)
				}
			}
		}
	})
}
