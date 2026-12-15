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
		{Field: "title", Body: "a.ts:5", Location: "a.ts:6"},
		{Field: "amount", Body: "a.ts:10", Location: "a.ts:10"},
	}
	if len(sig.calls) != len(want) {
		t.Fatal(sig.calls)
	}
	for i, c := range sig.calls {
		if c.read == nil || *c.read != want[i] {
			t.Fatalf("call %d: %+v", i, c.read)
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
	} {
		sig := newCodeSignals()
		src := strings.Replace(direct, tc[0], tc[1], 1)
		analyzeJSHTTP(sig, "test.js", src)
		for _, c := range sig.calls {
			if c.read != nil {
				t.Errorf("unexpected read %+v for %q", c.read, src)
			}
		}
	}
}
