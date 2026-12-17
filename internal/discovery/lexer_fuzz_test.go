package discovery

import (
	"maps"
	"slices"
	"strings"
	"testing"
)

func FuzzJSTokens(f *testing.F) {
	seeds := []string{
		`const x = /abc\/[a-z]+/gi; fetch('/v1/books');`,
		strings.Repeat("(/[ ", 64),
		strings.Repeat("(/[ ][ ", 48),
		`const ui = () => <input placeholder="https://example.org/p" /><div>hi</div><button onClick={() => fetch("/v2/orders")} />;`,
		"const s = `prefix/${a ? `nested/${b}` : 'c'}/end`;",
		`// line comment /* not block
/* block comment // not line */
export async function GET() { return Response.json({ ok: true }); }`,
		`import express, { Router } from 'express';
const app = express();
const r = Router();
r.get('/:id', h);
app.use('/api', r);`,
		`import axios, { AxiosInstance } from 'axios';
const api: AxiosInstance = axios.create({ baseURL: process.env.API_URL + '/v1' });
api.post('orders', body);`,
		`const unclosed = "hello`,
		"const badTpl = `${unclosed",
		`/* unclosed comment`,
		`const a = x / y / z; const b = a++ / c;`,
		`export { handler as POST, type Fake as DELETE } from './h';`,
		`app.register(async (f) => { f.get('/ping', h); }, { prefix: '/v1' });`,
	}
	for _, s := range seeds {
		f.Add(s)
	}

	f.Fuzz(func(t *testing.T, src string) {
		if len(src) > 32<<10 {
			return
		}
		toks1, masked1 := jsTokens(src)
		toks2, masked2 := jsTokens(src)
		if masked1 != masked2 || !slices.Equal(toks1, toks2) {
			t.Fatal("non-deterministic jsTokens output")
		}
		if len(masked1) != len(src) {
			t.Fatalf("masked length mismatch: got %d, want %d", len(masked1), len(src))
		}
		totalLines := strings.Count(src, "\n") + 1
		if strings.Count(masked1, "\n")+1 != totalLines {
			t.Fatalf("masked newline count changed")
		}
		prevLine := 1
		for _, tok := range toks1 {
			if tok.literal && tok.skipped {
				t.Fatalf("token marked both literal and skipped: %+v", tok)
			}
			if tok.line < prevLine || tok.line > totalLines {
				t.Fatalf("invalid token line %d (prev=%d, total=%d)", tok.line, prevLine, totalLines)
			}
			prevLine = tok.line
		}

		// Exercise full JS route + HTTP analysis for panic-freedom.
		sig := newCodeSignals()
		analyzeJSSource(sig, "app/api/items/[id]/route.ts", src)
		sig.js.resolve(sig)
	})
}

func FuzzPythonStatements(f *testing.F) {
	seeds := []string{
		`from fastapi import FastAPI, APIRouter
from pydantic import BaseModel, Field

class OrderOut(BaseModel):
    id: str
    total: float = Field(..., alias="totalAmount")
    note: str | None = None

app = FastAPI()
router = APIRouter(prefix="/v1")

@router.get("/orders/{id}", response_model=OrderOut)
async def get_order(id: str) -> OrderOut:
    return {}

app.include_router(router)
`,
		"def f():\r\n    x = 1\r\n    if x:\r\n\ty = 2\r\n    return x\r\n",
		`# comment
"""multiline
docstring with "quotes" and 'single'
"""
@app.get("/ok")
def ok(): pass`,
		`broken = value)
@app.get("/after")
def after(): pass`,
		`x = "unclosed string
y = 1`,
		`x = """unclosed triple`,
		`from flask import Flask
def create_app():
    app = Flask(__name__)
    @app.route("/items/<int:id>", methods=["GET", "POST"])
    def items(id): pass
    return app
if __name__ == "__main__":
    create_app().run()`,
		`class A(B):
    model_config = ConfigDict(alias_generator=to_camel)
    @field_serializer("x")
    def s(self, v): return v`,
	}
	for _, s := range seeds {
		f.Add(s)
	}

	type stmt struct {
		tokens  []jsToken
		indent  int
		endLine int
	}
	collect := func(src string) []stmt {
		var out []stmt
		pythonStatementLines(src, func(ts []jsToken, indent, endLine int) {
			cp := make([]jsToken, len(ts))
			copy(cp, ts)
			out = append(out, stmt{tokens: cp, indent: indent, endLine: endLine})
		})
		return out
	}

	f.Fuzz(func(t *testing.T, src string) {
		if len(src) > 32<<10 {
			return
		}
		s1 := collect(src)
		s2 := collect(src)
		if len(s1) != len(s2) {
			t.Fatalf("non-deterministic statement count: %d vs %d", len(s1), len(s2))
		}
		totalLines := strings.Count(src, "\n") + 1
		prevLine := 1
		for i := range s1 {
			if s1[i].indent != s2[i].indent || s1[i].endLine != s2[i].endLine || !slices.Equal(s1[i].tokens, s2[i].tokens) {
				t.Fatalf("non-deterministic statement %d", i)
			}
			if len(s1[i].tokens) == 0 || len(s1[i].tokens) > 1024 {
				t.Fatalf("invalid statement token length %d", len(s1[i].tokens))
			}
			if s1[i].indent < 0 {
				t.Fatalf("negative indent %d", s1[i].indent)
			}
			firstLine := s1[i].tokens[0].line
			lastLine := s1[i].tokens[len(s1[i].tokens)-1].line
			if firstLine < prevLine || lastLine < firstLine || s1[i].endLine < lastLine || s1[i].endLine > totalLines {
				t.Fatalf("invalid statement lines: first=%d last=%d end=%d prev=%d total=%d",
					firstLine, lastLine, s1[i].endLine, prevLine, totalLines)
			}
			prevLine = firstLine
			for _, tok := range s1[i].tokens {
				if tok.literal && tok.skipped {
					t.Fatalf("token marked both literal and skipped: %+v", tok)
				}
			}
		}

		pt1 := pythonTokens(src)
		pt2 := pythonTokens(src)
		if !slices.Equal(pt1, pt2) {
			t.Fatal("non-deterministic pythonTokens output")
		}

		m1 := maskPythonCommentsAndDocstrings(src)
		m2 := maskPythonCommentsAndDocstrings(src)
		if m1 != m2 || len(m1) != len(src) || strings.Count(m1, "\n") != strings.Count(src, "\n") {
			t.Fatal("maskPythonCommentsAndDocstrings invariant violated")
		}

		// Exercise full Python route + model analysis for panic-freedom.
		sig := newCodeSignals()
		analyzePythonSource(sig, "app.py", src)
		sig.python.resolve(sig, "svc", nil)
		_ = sig.pyModels.resolveSchemas(sortedKeys(sig.routes), sig.pyResponseModels)
	})
}

func FuzzJSFetchRead(f *testing.F) {
	seeds := []string{
		`async function load() {
  const res = await fetch("/v1/books");
  const data = await res.json();
  return data.title;
}`,
		`async function load(): Promise<string> {
  const res: Response = await fetch("/v1/books");
  if (!res.ok) { throw new Error("boom"); }
  const data: Book | null = await res.json();
  return data?.items.map(x => x.id);
}`,
		`async function load() {
  const res = await fetch("/v1/books");
  if (res.status >= 400) return null
  const body = await res.json()
  return body.count;
}`,
		`import axios from 'axios';
async function load() {
  const { data } = await axios.get<Book>('/v1/books');
  return data.isbn;
}`,
		`import axios from 'axios';
import { useQuery } from '@tanstack/react-query';
function useBook() {
  return useQuery({
    queryKey: ['book'],
    queryFn: async () => {
      const res = await axios.get('/v1/books');
      return res.data.title;
    },
  });
}`,
		`async function bad() {
  const res = await fetch("/v1/books");
  if (!res.ok) { throw new Error(); } else { log(); }
  const data = await res.json();
  return data.title;
}`,
		`const obj = { fetch(url): Promise<Response> { return get(url); } };`,
	}
	for _, s := range seeds {
		f.Add(s)
	}

	f.Add(`async function load(){
 const r=await fetch("/books")
 const book=await r.json()
 const id:number=book.id
 const price=book?.price;
 return book.title.toUpperCase()
}`)

	f.Add(`async function load(){
 const r=await fetch("/books")
 const {title: label = "untitled", id}: Book = await r.json()
 return label
}`)
	f.Add(`async function load(){
 const r=await fetch("/books")
 const value=await r.json()
 return value.name ?? value.title
}`)

	f.Fuzz(func(t *testing.T, src string) {
		if len(src) > 32<<10 {
			return
		}
		sig1 := newCodeSignals()
		analyzeJSHTTP(sig1, "client.ts", src)
		sig2 := newCodeSignals()
		analyzeJSHTTP(sig2, "client.ts", src)
		if !slices.Equal(sig1.calls, sig2.calls) || !maps.EqualFunc(sig1.clients.reads, sig2.clients.reads, slices.Equal[[]ResponseRead]) {
			t.Fatal("non-deterministic analyzeJSHTTP / jsFetchRead output")
		}
		for _, reads := range sig1.clients.reads {
			if len(reads) > 64 {
				t.Fatal("unbounded read list")
			}
			for _, read := range reads {
				if !jsPlainProperty(jsToken{value: read.Field}) || !strings.HasPrefix(read.Body, "client.ts:") || !strings.HasPrefix(read.Location, "client.ts:") {
					t.Fatalf("invalid ResponseRead: %+v", read)
				}
			}
		}
	})
}
