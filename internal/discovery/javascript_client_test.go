package discovery

import (
	"slices"
	"strings"
	"testing"
)

const jsClientFixture = `async function load<T>(url: string, options?: RequestInit): Promise<T> {
  const response = await fetch(url, { ...options, headers: { Accept: "application/json" } })
  if (!response.ok) throw Error("request failed");
  return response.json();
}
export const store = {
  one: (id: string) => load<Item>("/books/" + id),
  all: () => load<List>("/books"),
};
export const getBook = (id) => load("/books/" + id);
`

const jsPageFixture = `import { store as catalog } from "@/client";
import { useQueryClient, useQuery as query } from "@tanstack/react-query";
function Book(id) {
  const {data: book, error} = query({
    queryKey: ["book", id],
    queryFn: () => catalog.one(id),
    enabled: !!id,
  });
  const title = book?.title ?? "Untitled";
  return show(book.owner.name);
}`

func clientReads(client, page string, extra ...string) map[string][]ResponseRead {
	index := newCodeSignals()
	analyzeJSSource(index, "shop/src/views/Book.tsx", page)
	for _, file := range extra {
		analyzeJSSource(index, file, "export const other = 3;")
	}
	analyzeJSSource(index, "shop/src/client.ts", client)
	index.clients.config("shop/tsconfig.json", []byte(`{"compilerOptions":{"baseUrl":".","paths":{"@/*":["src/*"]}}}`))
	index.clients.resolve()
	return index.clients.reads
}

func TestJSClientReads(t *testing.T) {
	const file = "shop/src/views/Book.tsx:"
	tests := []struct {
		name, page string
		line       string
		reads      []ResponseRead
	}{
		{"query", jsPageFixture, "7", []ResponseRead{
			{ClientCall: file + "6", Body: file + "4", Location: file + "9", Field: "title", Fallback: "nullish"},
			{ClientCall: file + "6", Body: file + "4", Location: file + "10", Field: "owner"},
		}},
		{"await", `import {store} from "../client"
async function Page(){
 const response = await store.one("123");
 return response.title.toUpperCase();
}`, "7", []ResponseRead{{ClientCall: file + "3", Body: file + "3", Location: file + "4", Field: "title", Method: "toUpperCase"}}},
		{"named", `import {getBook as lookup} from "../client.ts";
async function Page(){
 const row = await lookup(id);
 return row.id;
}`, "10", []ResponseRead{{ClientCall: file + "3", Body: file + "3", Location: file + "4", Field: "id"}}},
		{"reference", `import { store } from "@/client";
import { useQuery } from "@tanstack/react-query";
const { data } = useQuery({queryKey:["all"], queryFn:store.all});
const names = data?.items ?? [];`, "8", []ResponseRead{{ClientCall: file + "3", Body: file + "3", Location: file + "4", Field: "items", Fallback: "nullish"}}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := clientReads(jsClientFixture, tt.page)
			if len(got) != 1 || !slices.Equal(got["shop/src/client.ts:"+tt.line], tt.reads) {
				t.Fatalf("reads %+v", got)
			}
		})
	}
}

func TestJSClientRejectsUnprovenFlows(t *testing.T) {
	for _, tt := range []struct{ from, to string }{
		{"@/client", "other/client"},
		{"@tanstack/react-query", "other"},
		{"store as catalog", "type store as catalog"},
		{"Book(id)", "Book(catalog)"},
		{"Book(id)", "Book({catalog})"},
		{"Book(id)", "Book(query)"},
		{"enabled: !!id", "select: filter"},
		{"enabled: !!id", "...extra"},
		{"enabled: !!id", "initialData: original"},
		{"queryFn:", "queryFn: other, queryFn:"},
		{"catalog.one(id)", "catalog.one(id).then(select)"},
		{"catalog.one(id)", "catalog.one(id) || fallback"},
		{"catalog.one(id)", "other.one(id)"},
		{"catalog.one(id)", "catalog[method](id)"},
		{"const title", "catalog.one = fake; const title"},
		{"const title", "book.title = changed; const title"},
		{"const title", "if (local) { book.title = changed; } const title"},
		{"const title", "if (local) { update(book); } const title"},
		{"const title", "return (book) => book.name; const title"},
	} {
		page := strings.Replace(jsPageFixture, tt.from, tt.to, 1)
		if page == jsPageFixture {
			t.Fatal(tt.from)
		}
		if got := clientReads(jsClientFixture, page); len(got) > 0 {
			t.Errorf("%q: %+v", tt.to, got)
		}
	}
	for _, tt := range []struct{ from, to string }{
		{"return response.json();", "return other.json();"},
		{"return response.json();", "return response.json().then(map);"},
		{"return response.json();", "return {result:response.json()};"},
		{"return response.json();", "if (override) return other; return response.json();"},
		{"return response.json();", "response.json = custom; return response.json();"},
		{"export const store", "const store"},
		{"all: ()", "...other, all: ()"},
		{"all: ()", "one: custom, all: ()"},
		{"all: ()", "[key]: custom, all: ()"},
		{"load<Item>(\"/books/\" + id)", "load<Item>(\"/books/\" + id).then(map)"},
	} {
		client := strings.Replace(jsClientFixture, tt.from, tt.to, 1)
		if client == jsClientFixture {
			t.Fatal(tt.from)
		}
		if got := clientReads(client, jsPageFixture); len(got) > 0 {
			t.Errorf("%q: %+v", tt.to, got)
		}
	}
	for _, other := range []string{"shop/src/client.js", "shop/src/client/index.ts"} {
		if got := clientReads(jsClientFixture, jsPageFixture, other); len(got) > 0 {
			t.Errorf("ambiguous %s: %+v", other, got)
		}
	}
}

func TestJSDirectClientAndStatementBoundaries(t *testing.T) {
	const client = `export async function getBook(id: string): Promise<Book> {
 const r = await fetch("/books/" + id)
 return r.json()
}`
	const page = `import {getBook} from "../client";
async function Page(id: Parameters<typeof getBook>[0]) {
 const result = await getBook(id)
 return result.title
}`
	for _, src := range []string{client, strings.TrimSuffix(jsClientFixture, ";\n")} {
		got := clientReads(src, page)
		if len(got) != 1 {
			t.Fatalf("expected a possible read for %q: %+v", src, got)
		}
		for _, reads := range got {
			if len(reads) != 1 || reads[0].Field != "title" || reads[0].Location != "shop/src/views/Book.tsx:4" {
				t.Fatalf("wrong read %+v", reads)
			}
		}
	}
	for _, src := range []string{
		strings.Replace(client, "return r.json()", "return map(r.json())", 1),
		strings.Replace(client, "return r.json()", ".then(replace)\n return r.json()", 1),
		strings.Replace(client, "return r.json()", "if (x) return undefined; return r.json()", 1),
		strings.TrimSuffix(jsClientFixture, ";\n") + "\n.then(select);",
	} {
		if got := clientReads(src, page); len(got) > 0 {
			t.Errorf("unexpected read for %q: %+v", src, got)
		}
	}
	if got := clientReads(client, strings.Replace(page, "return result", " .then(map)\n return result", 1)); len(got) > 0 {
		t.Fatal(got)
	}
}

func TestJSClientOverrides(t *testing.T) {
	for _, write := range []string{`store.one = fake`, `store["one"] = fake`, `Object.assign(store, replacements)`, `delete store.one`} {
		if got := clientReads(jsClientFixture+write, jsPageFixture); len(got) > 0 {
			t.Errorf("export %q: %+v", write, got)
		}
		if got := clientReads(jsClientFixture, jsPageFixture+"\n"+strings.Replace(write, "store", "catalog", 1)); len(got) > 0 {
			t.Errorf("import %q: %+v", write, got)
		}
	}
	if got := clientReads(jsClientFixture, strings.Replace(jsPageFixture, "() => catalog.one", "catalog.one", 1)); len(got) > 0 {
		t.Fatal(got)
	}
}

func TestJSClientOperandsAndMutations(t *testing.T) {
	reads := func(expression string) map[string][]ResponseRead {
		return clientReads(jsClientFixture, `import {store} from "../client"
        async function load(){
            const item = await store.one("1");
            `+expression+`;
            return item.after;
        }`)
	}
	for _, op := range []string{"+", "-", "*", "/", "%", "==", "===", "!=", "!==", "||", "??", "&&"} {
		got := reads("const x=item.price " + op + " 1")["shop/src/client.ts:7"]
		if len(got) != 2 || got[0].Field != "price" || got[1].Field != "after" {
			t.Errorf("%s: %+v", op, got)
		}
	}
	for _, expr := range []string{"++item.price", "--item.price", "item.price++", "item.price--", "item.price += 1", "item.price -= 1", "item.price *= 1", "item.price /= 1", "item.price %= 1", "item.price **= 1", "item.price ||= 1", "item.price ??= 1", "item.price &&= 1", "item.price = 1", "delete item.price"} {
		if got := reads(expr); len(got) > 0 {
			t.Errorf("%s: %+v", expr, got)
		}
	}
}
