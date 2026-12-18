package discovery

import (
	"strings"
	"testing"
)

const queryClient = `import client from "axios";
import {useQuery} from "@tanstack/react-query";
export function Widget(){
 const {data}=useQuery<{sku: string}>({
  queryKey: ['items'],
  queryFn: async () => {
   const reply = await client.get('/items/12');
   return reply.data;
  },
 });
 if(data){
  display(data.sku);
 }
}`

func TestAxiosResponseRead(t *testing.T) {
	for _, tc := range []struct {
		src  string
		want ResponseRead
	}{
		{queryClient, ResponseRead{Field: "sku", Body: "ui.ts:8", Location: "ui.ts:12"}},
		// Only the returned subobject is read directly from the response.
		{strings.Replace(queryClient, "reply.data;", "reply.data.other;", 1), ResponseRead{Field: "other", Body: "ui.ts:8", Location: "ui.ts:8"}},
		{strings.Replace(queryClient, "display(data.sku);", "return data.title;", 1), ResponseRead{Field: "title", Body: "ui.ts:8", Location: "ui.ts:12"}},
		{`import client from "axios";
async function read() {
 const result = await client.get('/widgets/3')
 return result.data.code;
}`, ResponseRead{Field: "code", Body: "ui.ts:4", Location: "ui.ts:4"}},
		{`import client from "axios";
async function read() {
 const result = await client.get('/widgets/3')
 return result.data?.code?.trim();
}`, ResponseRead{Method: "trim", Optional: true, Field: "code", Body: "ui.ts:4", Location: "ui.ts:4"}},
		{strings.Replace(queryClient, "if(data){\n  display(data.sku);\n }", "if (!data) return null;\n return data.sku;", 1), ResponseRead{Field: "sku", Body: "ui.ts:8", Location: "ui.ts:12"}},
		{strings.Replace(queryClient, "if(data){\n  display(data.sku);\n }", "if (!data) { return <Loading />; }\n display(data?.sku);", 1), ResponseRead{Field: "sku", Body: "ui.ts:8", Location: "ui.ts:12"}},
		{strings.Replace(queryClient, "if(data){\n  display(data.sku);\n }", "if (!data) return <div className=\"loading\" />;\n return data?.sku?.trim();", 1), ResponseRead{Method: "trim", Optional: true, Field: "sku", Body: "ui.ts:8", Location: "ui.ts:12"}},
		{strings.Replace(queryClient, "useQuery<{sku: string}>", "useQuery<() => {sku: string}>", 1), ResponseRead{Field: "sku", Body: "ui.ts:8", Location: "ui.ts:12"}},
	} {
		sig := newCodeSignals()
		analyzeJSHTTP(sig, "ui.ts", tc.src)
		if len(sig.calls) != 1 || len(sig.clients.reads[sig.calls[0].location]) != 1 || sig.clients.reads[sig.calls[0].location][0] != tc.want {
			t.Errorf("wrong response read for %s: %+v", tc.src, sig.calls)
		}
	}
}

func TestAxiosNoImplicitDataFlow(t *testing.T) {
	for _, repl := range [][2]string{
		{"@tanstack/react-query", "local-hooks"}, {"axios", "local-http"}, {"Widget()", "Widget(client)"}, {"Widget()", "Widget(useQuery)"},
		{"queryKey:", "select: pick, queryKey:"}, {"queryKey:", "...options, queryKey:"}, {"queryKey:", "initialData: cache, queryKey:"},
		{"queryFn:", "queryFn: cached, queryFn:"}, {"queryFn:", "load:"}, {"reply.data;", "reply.data ?? cache;"},
		{"return reply.data;", "return convert(reply.data);"}, {"return reply.data;", "return other.data;"}, {"return reply.data;", "return reply.headers;"},
		{"client.get('/items/12')", "client.get('/items/12', {transformResponse: parse})"},
		{"client.get('/items/12')", "client.get('/items/12').then(other)"}, {"});\n if", "}).alternate;\n if"},
		{"export function", "client.interceptors.response.use(map); export function"},
		{"export function", "client.defaults.baseURL = 'elsewhere'; export function"},
		{"if(data){", "if (other) {"}, {"if(data){", "() => {"}, {"if(data){", "data.sku = 'local'; if (data) {"},
		{"if(data){", "if(data){ const data = other;"}, {"display(data.sku);", "display(data.sku++);"},
		{"display(data.sku);", "display(item.data.sku);"}, {"display(data.sku);", "display(data.sku.nested);"},
		{"display(data.sku);", "display(data[key]);"}, {"display(data.sku);", "display('data.sku');"},
		{"display(data.sku);", "//display(data.sku);"}, {"display(data.sku);", "return\rdata.sku;"}, {"display(data.sku);", "return\u2028data.sku;"},
		{"if(data){\n  display(data.sku);\n }", "if (!data) { log(); return null; }\n display(data.sku);"},
		{"if(data){\n  display(data.sku);\n }", "if (!data) return null; else return data.sku;"},
		{"if(data){\n  display(data.sku);\n }", "if (!data) { const data = other; }\n display(data.sku);"},
		{"if(data){\n  display(data.sku);\n }", "if (!other) return null;\n display(data.sku);"},
		{"if(data){\n  display(data.sku);\n }", "if (!data) return data.fallback;\n display(data.sku);"},
		{"display(data.sku);", "display(data?.sku.nested);"},
		{"display(data.sku);", "display(data?.sku?.nested);"},
		{"display(data.sku);", "return data ? data.sku : '';"},
	} {
		sig := newCodeSignals()
		src := strings.Replace(queryClient, repl[0], repl[1], 1)
		if src == queryClient {
			t.Fatal("ineffective fixture change", repl)
		}
		analyzeJSHTTP(sig, "component.tsx", src)
		for _, call := range sig.calls {
			if reads := sig.clients.reads[call.location]; len(reads) > 0 {
				t.Errorf("unexpected read %+v for %q", reads, repl)
			}
		}
	}
}
