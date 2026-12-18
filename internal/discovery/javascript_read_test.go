package discovery

import (
	"strings"
	"testing"
)

func TestJSFetchRead(t *testing.T) {
	src := `export async function title() {
  const response = await fetch(
    "/books/12"
  )
  const book = await response.json()
  return book.title.toUpperCase()
}
async function display(){
  const res = await fetch("/orders"); /* comment */
  const order = await res.json(); return order.amount;
}`
	sig := newCodeSignals()
	analyzeJSHTTP(sig, "a.ts", src)
	want := []ResponseRead{
		{Field: "title", Method: "toUpperCase", Body: "a.ts:5", Location: "a.ts:6"},
		{Field: "amount", Body: "a.ts:10", Location: "a.ts:10"},
	}
	if len(sig.calls) != len(want) {
		t.Fatal(sig.calls)
	}
	for i, c := range sig.calls {
		reads := sig.clients.reads[c.location]
		if len(reads) != 1 || reads[0] != want[i] {
			t.Fatalf("call %d: %+v", i, reads)
		}
	}
}

func TestJSFetchReadRequiresDirectDataFlow(t *testing.T) {
	const direct = `async function load(){
  const resp = await fetch("/books");
  const book = await resp.json();
  return book.title;
 }`
	for _, tc := range [][2]string{
		{"load()", "load(fetch)"}, {"async function", "import fetch from 'elsewhere'; async function"},
		{"const resp", "let resp"}, {"const book", "let book"}, {"resp.json()", "other.json()"}, {"resp.json()", "resp.json().then(transform)"},
		{"resp.json()", "resp.text()"}, {"return book", "return other"}, {"return book", "return\nbook"},
		{"return book", "if (ok) return book"}, {"return book", "{const book = other; return book"},
		{"return book", "book.title = 'local'; return book"}, {"book.title", "book.title = 'new'"}, {"book.title", "book.title++"},
		{"book.title", "book['title']"}, {"book.title", "book[key]"}, {"book.title", "book.author.title"},
		{"book.title", "'book.title'"}, {"return book", "return /*\n*/ book"}, {"return book", "// return book"},
		{"const book", "/* const book"}, {"resp.json()", "resp.json(1)"}, {"resp.json()", "resp.'json'()"},
		{"const book", "const resp2 = fetch('/sales'); const book"}, {"resp = await fetch", "resp = await mock.fetch"},
		{"async function", "class Client { async fetch(u: string) { return null; } }\nasync function"},
		{"async function", "const api = { fetch(u) { return null; } };\nasync function"},
		{"async function", "class Client { fetch(u: string): Promise<Response> { return null; } }\nasync function"},
		{"const resp", "let resp: Response"},
		{"const book", "if (!resp.ok) { log(); throw new Error('x'); }\n  const book"},
		{"const book", "if (!resp.ok) { return null; } else { return other; }\n  const book"},
		{"const book", "if (!resp.ok) { resp = other; }\n  const book"},
		{"const book", "if (other) return null;\n  const book"},
		{"const book", "if (!resp.ok) return (resp = other);\n  const book"},
		{"book.title", "book?.title?.nested"},
		{"book.title", "book.title ??= 'default'"},
		{"book.title", "book?.title = 'new'"},
	} {
		sig := newCodeSignals()
		src := strings.Replace(direct, tc[0], tc[1], 1)
		analyzeJSHTTP(sig, "test.js", src)
		for _, c := range sig.calls {
			if reads := sig.clients.reads[c.location]; len(reads) > 0 {
				t.Errorf("unexpected read %+v for %q", reads, src)
			}
		}
	}
}

func TestJSFetchReadGuardsAnnotationsAndOptionalChaining(t *testing.T) {
	// Long options object (>400 tokens) verifies jsArguments does not truncate rest.
	var longHeaders strings.Builder
	for i := range 90 {
		if i > 0 {
			longHeaders.WriteString(", ")
		}
		longHeaders.WriteString("x: '1'")
	}
	for _, tc := range []struct {
		name string
		src  string
		want string
	}{
		{
			name: "block throw guard",
			src: `async function load() {
  const res = await fetch("/books/1");
  if (!res.ok) { throw new Error("HTTP " + res.status); }
  const book = await res.json();
  return book.title;
}`,
			want: "title",
		},
		{
			name: "single statement return guard without semicolon",
			src: `async function load() {
  const res = await fetch("/books/2")
  if (!res.ok) return null
  const book = await res.json()
  return book?.title
}`,
			want: "title",
		},
		{
			name: "status comparison guard and TS annotations",
			src: `async function load(): Promise<string | undefined> {
  const res: Response = await fetch("/books/3");
  if (res.status !== 200) { return undefined; }
  const book: Api.Book | null = await res.json();
  return book?.title?.trim();
}`,
			want: "title",
		},
		{
			name: "bare return guard and optional method call",
			src: `async function load() {
  const res: globalThis.Response = await fetch("/books/4")
  if (!res.ok) return
  const book: Readonly<Book> = await res.json()
  return book.summary?.trim()
}`,
			want: "summary",
		},
		{
			name: "long fetch arguments do not truncate rest",
			src: `async function load() {
  const res = await fetch("/books/5", { headers: {` + longHeaders.String() + `} });
  const book = await res.json();
  return book.isbn;
}`,
			want: "isbn",
		},
		{
			name: "ternary after fetch is not a method declaration",
			src: `async function load(ok: boolean) {
  const pending = ok ? fetch("/health") : { ok: false };
  const res = await fetch("/books/6");
  const book = await res.json();
  return book.author;
}`,
			want: "author",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			sig := newCodeSignals()
			analyzeJSHTTP(sig, "a.ts", tc.src)
			var reads []ResponseRead
			for _, c := range sig.calls {
				reads = append(reads, sig.clients.reads[c.location]...)
			}
			if len(reads) != 1 || reads[0].Field != tc.want {
				t.Fatalf("got reads %+v (calls=%+v), want field %q", reads, sig.calls, tc.want)
			}
		})
	}
}

func TestFetchConsecutiveReads(t *testing.T) {
	const prefix = `async function load() {
 const res=await fetch("/books");
 const book=await res.json()
`
	for _, tc := range []struct {
		body   string
		fields []string
	}{
		{"const id:number=book.id\nconst price=book?.price;\nreturn book.title.trim()", []string{"id", "price", "title"}},
		{"return book.id + book.title", []string{"id", "title"}},
		{"return book.price * book?.copies - book.discount;", []string{"price", "copies", "discount"}},
		{"return book.price + other.discount", nil},
		{"return book.price + book.discount++", nil},
		{"return book.price + book.discount + transform(book)", nil},
		{"return book.price + book.discount.local", nil},
		{"return book.price += book.discount", nil},
		{"return book.price + book.discount = 1", nil},
		{"const id=book.id; book.title='local'; return book.title", []string{"id"}},
		{"const id=book.id; if (ok) return book.title", []string{"id"}},
		{"const id=book.id\nreturn\nbook.title", []string{"id"}},
		{"const id=book.id; const alias=book; return alias.title", []string{"id"}},
		{"const id=book.id\n++book.title", nil},
		{"const id=book.id = 7; return book.title", nil},
		{"const id=book.id++; return book.title", nil},
		{"const id=book[key]; return book.title", nil},
		{"const id=other.id; return book.title", nil},
		{"const id=book.author.id; return book.title", nil},
		{"const book=book.id; return book.title", nil},
		{"const id=book.id; const book=other; return book.title", []string{"id"}},
	} {
		sig := newCodeSignals()
		analyzeJSHTTP(sig, "client.ts", prefix+tc.body+"\n}")
		got := sig.clients.reads["client.ts:2"]
		if len(got) != len(tc.fields) {
			t.Errorf("%s: got %+v, want %v", tc.body, got, tc.fields)
			continue
		}
		for i, r := range got {
			if r.Field != tc.fields[i] || r.Body != "client.ts:3" {
				t.Errorf("%s: read %d %+v", tc.body, i, r)
			}
		}
	}
}
