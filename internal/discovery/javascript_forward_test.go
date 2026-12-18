package discovery

import "testing"

func TestFetchForwarder(t *testing.T) {
	const src = `async function send<T>(url: string, options?: RequestInit): Promise<T> {
		const auth = url.startsWith("/v1/");
		const response = await fetch(url, {
			...options, headers: {...options?.headers},
			...(auth ? { redirect: "error", mode: "same-origin" } : {}),
		});
		return response.json();
	}
	const get = (id: string) => send<Item>(` + "\u0060/v1/items/${encodeURIComponent(id)}\u0060" + `);
	send<void>("/v1/items", { method: "POST", body: JSON.stringify({method: "GET"}) });
	send("/ignored", unknown);
	send("/ignored", {...init});
	send("/ignored", {method: verb});
	function unrelated(send) { send("/ignored"); }
	other.send("/ignored");
	const shadow = send => send("/ignored");
	async function initAsync() { return { method: "PUT" } }
	send("/ignored", initAsync());
	send = another;
	send("/ignored");
	`
	sig := newCodeSignals()
	analyzeJSSource(sig, "api.ts", src)
	if len(sig.calls) != 2 || sig.calls[0].key != "GET /v1/items/{}" || sig.calls[0].location != "api.ts:9" || sig.calls[1].key != "POST /v1/items" {
		t.Fatalf("calls %+v", sig.calls)
	}
}

func TestFetchForwarderAbstains(t *testing.T) {
	for _, body := range []string{
		`return fetch("/other" + url, opts)`, `url = rewrite(url); return fetch(url, opts)`,
		`return fetch(url, {...opts, method:"POST"})`, `return fetch(url, {...opts, ...extra})`,
		`return fetch(url, {...opts, ...(ok ? {method:"DELETE"} : {})})`,
		`return fetch(url, opts || defaults)`, `return client.fetch(url, opts)`,
		`return () => fetch(url, opts)`, `return cache(url)`,
	} {
		sig := newCodeSignals()
		analyzeJSSource(sig, "api.ts", "function send(url, opts) { "+body+" } send('/never');")
		for _, call := range sig.calls {
			if call.key == "GET /never" {
				t.Errorf("false positive for %s", body)
			}
		}
	}
}

func TestFetchForwarderOptionsAndQuery(t *testing.T) {
	const src = `function read(url, opts) {return fetch(url, opts)}
	function query(s) {return s ? "?page=" : ""}
	function suffix(s) {return s ? "/next" : ""}
	function update(token) {return {method:"PATCH", headers:{token}}}
	function unknown(method) {return {method}}
	read(` + "\u0060/items${query(page)}\u0060" + `)
	read("/items/1",update(token))
	read("/items/2",{...update(token),body: JSON.stringify({method:"GET"})})
	read("/items/3",{...update(token),method:"DELETE"})
	read("/ignore",{...unknown(verb)})
	read("/ignore",{[verb]:"POST"})
	read("/ignore",{method})
	read("/ignore",update(token) || fallback)
	read(` + "\u0060/items${suffix(id)}\u0060" + `)
	`
	sig := newCodeSignals()
	analyzeJSSource(sig, "client.js", src)
	want := []string{"GET /items", "PATCH /items/1", "PATCH /items/2", "DELETE /items/3", "GET /items{}"}
	if len(sig.calls) != len(want) {
		t.Fatalf("calls %+v", sig.calls)
	}
	for i, call := range sig.calls {
		if call.key != want[i] {
			t.Errorf("got %s want %s", call.key, want[i])
		}
	}
}

func TestFetchResponseSelector(t *testing.T) {
	const helper = `async function send<T>(url: string, options?: RequestInit, format?: "text"): Promise<T> {
        const response = await fetch(url, options);
        if (format === "text") { return await response.text() as T; }
        return response.json();
    }
    export const store = {
        one: () => send<Item>("/items"),
        raw: () => send<string>("/raw", {}, "text")
    };
    send("/update",{method:"PUT"},"text");
    `
	sig := newCodeSignals()
	analyzeJSSource(sig, "client.ts", helper)
	if len(sig.calls) != 3 || sig.calls[0].key != "GET /items" || sig.calls[1].key != "GET /raw" || sig.calls[2].key != "PUT /update" {
		t.Fatalf("calls %+v", sig.calls)
	}
	const use = `import {store} from "../client"
    async function load(){
        const item = await store.one();
        const raw = await store.raw();
        return item.title + raw.length;
    }`
	reads := clientReads(helper, use)
	if got := reads["shop/src/client.ts:7"]; len(reads) != 1 || len(got) != 1 || got[0].Field != "title" {
		t.Fatalf("only JSON reads should propagate, got %+v", reads)
	}
}

func TestFetchResponseSelectorAbstains(t *testing.T) {
	for _, src := range []string{
		`function send(url,options,mode) {return fetch(url,{...options,method:mode})}`,
		`function send(url,options,mode) {if(mode)url="/other";return fetch(url,options)}`,
		`function send(url,options,mode="text") {return fetch(url,options)}`,
		`function send(url,options,mode) {return fetch(url,mode)}`,
		`function send(url,options,mode) {return fetch(url,{...options,...mode})}`,
	} {
		sig := newCodeSignals()
		analyzeJSSource(sig, "client.ts", src+` send("/ignore",{},"POST");`)
		for _, c := range sig.calls {
			if c.key == "GET /ignore" || c.key == "POST /ignore" {
				t.Fatalf("unexpected HTTP call for %s", src)
			}
		}
	}
}
