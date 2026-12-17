package localreview

import (
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/ashita-ai/tessera/internal/mcp"
)

func TestImportedRequestFromVue(t *testing.T) {
	p := newRangeFixture(t)
	p.write("compose.yaml", preflightBookshopCompose)
	p.write("services/catalog/main.go", responseWriterFixture)
	const root = "services/storefront/"
	const client = root + "src/api/index.js"
	const view = root + "src/views/Orders.vue"
	const detail = root + "src/views/Details.js"
	const config = `{"compilerOptions":{"baseUrl":".","paths":{"@shop/*":["src/*"]}}}`
	p.write(root+"jsconfig.json", config)
	p.write(client, `import axios from "axios"
const http=axios.create({timeout: 5000})
const list = (params) => http.get("/items", {params})
const detail = (id) =>
  http.get("/items/" + id)
export default {list, detail}`)
	const component = `<template><section><div v-if="active" /></section></template>
<script setup lang="ts">
import api from "@shop/api"
async function run() {
 const reply = await api.list()
 return reply.data.items
}
</script>`
	p.write(view, component)
	p.write(detail, `import service from "../api"
export const show = async () => {
 const result = await service.detail(42)
 return result.data.item
}`)
	for i := range 6 {
		p.write(fmt.Sprintf("%ssrc/Other%d.js", root, i), `import shop from "./api";
async function load(){ await shop.list(); }`)
	}
	base := p.save()
	project, err := NewProject(t.Context(), p.dir, "HEAD", "", false, false)
	if err != nil {
		t.Fatal(err)
	}
	req := mcp.PreflightRequest{ExpectedBase: base, Locations: []mcp.SourceLocation{
		{File: view, Line: 5}, {File: view, Line: 6}, {File: detail, Line: 3}, {File: view, Line: 1},
	}}
	check := func(r PreflightReport) {
		t.Helper()
		for i, l := range r.Locations {
			if i == 1 || i == 3 {
				if l.Impact.Total != 0 {
					t.Fatalf("unexpected field or template match %+v", l.Impact)
				}
				continue
			}
			if l.Impact.Total != 1 || l.Status != "located" {
				t.Fatalf("missing client call %d %+v", i, l.Impact)
			}
			h := l.Impact.Results[0]
			if len(h.Calls) != 1 || !slices.Equal(h.MatchedBy, []string{"client_call"}) || h.Calls[0].Read.Location != "" || len(h.ResponseKeys) != 0 {
				t.Fatalf("call is not a read %+v", h)
			}
			c := h.Calls[0]
			if i == 0 && (c.Location != client+":3" || h.Operation != "GET /items" || len(c.ClientCalls) != 4 || c.ClientCalls[0] != view+":5" || c.OmittedClientCalls != 3) {
				t.Fatalf("list %+v", c)
			}
			if i == 2 && (c.Location != client+":5" || h.Operation != "GET /items/{id}" || !slices.Equal(c.ClientCalls, []string{detail + ":3"})) {
				t.Fatalf("detail %+v", c)
			}
		}
	}
	check(runPreflight(t, project, req))
	// Remove only the new view's invocation. A watch still samples the base.
	p.write(view, strings.Replace(component, "api.list()", "getLocal()", 1))
	out := runPreflight(t, project, req)
	if out.Locations[0].Impact.Total != 0 {
		t.Fatalf("stale invocation %+v", out.Locations[0])
	}
	w, err := project.Watch(t.Context(), mcp.WatchRequest{ExpectedBase: base, Service: "catalog", Operation: "GET /items", ControlOperation: "GET /items/{id}"})
	if err != nil {
		t.Fatal(err)
	}
	watch := w.(AgentWatchReport)
	if watch.Target.EvidenceFrom != "base" || len(watch.Target.Calls) != 1 || watch.Target.Calls[0].OmittedClientCalls != 3 || watch.Control.Status != "unchanged" || len(watch.Control.Calls) != 1 || !slices.Equal(watch.Control.Calls[0].ClientCalls, []string{detail + ":3"}) {
		t.Fatalf("watch %+v", watch)
	}
}
