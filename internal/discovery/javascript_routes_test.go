package discovery

import (
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"testing"
)

func scanJSRoutes(t *testing.T, files map[string]string) map[string]string {
	t.Helper()
	sig := newCodeSignals()
	for _, file := range sortedKeys(files) {
		analyzeJSSource(sig, file, files[file])
	}
	sig.js.resolve(sig)
	return sig.locations
}

func TestNextJSAppRouterPositive(t *testing.T) {
	got := scanJSRoutes(t, map[string]string{
		"app/route.ts": `export function GET() { return Response.json({ ok: true }); }`,
		"app/api/orders/route.ts": `export async function GET() {}
export const POST: RouteHandler = async () => {};
export let PATCH = () => {};`,
		"src/app/(marketing)/blog/[...slug]/route.jsx": `function read() {}
function remove() {}
export { read as GET, remove as DELETE, type Fake as POST };`,
		"apps/web/app/(admin)/docs/[[...path]]/route.mjs": `export { GET, handlePut as PUT } from './handlers';`,
		"apps/app/app/items/[id]/route.cjs": `export async function HEAD() {}
export const OPTIONS = () => {};`,
	})
	want := map[string]string{
		"GET /":               "app/route.ts:1",
		"GET /api/orders":     "app/api/orders/route.ts:1",
		"POST /api/orders":    "app/api/orders/route.ts:2",
		"PATCH /api/orders":   "app/api/orders/route.ts:3",
		"GET /blog/{slug}":    "src/app/(marketing)/blog/[...slug]/route.jsx:3",
		"DELETE /blog/{slug}": "src/app/(marketing)/blog/[...slug]/route.jsx:3",
		"GET /docs/{path}":    "apps/web/app/(admin)/docs/[[...path]]/route.mjs:1",
		"PUT /docs/{path}":    "apps/web/app/(admin)/docs/[[...path]]/route.mjs:1",
		"HEAD /items/{id}":    "apps/app/app/items/[id]/route.cjs:1",
		"OPTIONS /items/{id}": "apps/app/app/items/[id]/route.cjs:2",
	}
	if !maps.Equal(got, want) {
		t.Fatalf("Next.js positive routes:\ngot:  %v\nwant: %v", got, want)
	}
}

func TestNextJSAppRouterNegative(t *testing.T) {
	got := scanJSRoutes(t, map[string]string{
		"my-app/api/orders/route.ts":   `export async function GET() {}`,
		"app/_private/orders/route.ts": `export async function GET() {}`,
		"app/@modal/orders/route.ts":   `export async function GET() {}`,
		"app/(.)photo/route.ts":        `export async function GET() {}`,
		"app/(..)photo/route.ts":       `export async function GET() {}`,
		"app/(..)(..)photo/route.ts":   `export async function GET() {}`,
		"app/(...)photo/route.ts":      `export async function GET() {}`,
		"app/api/orders/page.ts":       `export async function GET() {}`,
		"app/api/types-only/route.ts": `export type GET = () => Response;
export type { POST };
export { type Handler as PUT };
export function get() {}
// export async function DELETE() {}
/* export const PATCH = () => {} */
const example = "export async function HEAD() {}";
const tpl = ` + "`export const OPTIONS = () => {}`" + `;
function nested() {
  export function GET() {}
}`,
	})
	if len(got) != 0 {
		t.Fatalf("unexpected Next.js routes: %v", got)
	}
}

func TestNextJSPagesRouterAPIPositiveAndNegative(t *testing.T) {
	got := scanJSRoutes(t, map[string]string{
		"pages/api/health.ts": `export default function handler(req, res) {
  res.status(200).json({ ok: true });
}`,
		"src/pages/api/orders/[id].ts": `export default async function handler(req, res) {
  if (req.method !== 'POST') {
    return res.status(405).end();
  }
  res.json({ created: true });
}`,
		"pages/api/items/[...slug].js": `export default function handler(request, res) {
  switch (request.method) {
    case 'GET':
      return res.json([]);
    case 'DELETE':
      return res.status(204).end();
  }
}`,
		"pages/api/cart/index.tsx": `export default async function cartHandler(r, res) {
  if (r.method === 'PUT') return res.json({});
  if ('PATCH' === r.method) return res.json({});
}`,
		"pages/api/webhooks.mjs": `export default function handler(req, res) {
  if (!['POST', 'OPTIONS'].includes(req.method)) return res.status(405).end();
}`,
		// Negative controls:
		"pages/api/_helpers.ts": `export default function helper(req, res) {}`,
		"pages/_app.tsx":        `export default function App() {}`,
		"pages/_document.tsx":   `export default function Doc() {}`,
		"pages/api/lib/util.ts": `export function parse(req) { if (req.method === 'POST') return true; }`,
		"my-pages/api/fake.ts":  `export default function handler(req, res) {}`,
		"pages/api/commented.ts": `// if (req.method === 'DELETE') return res.end();
export default function handler(req, res) {
  res.json({ ok: true });
}`,
	})
	want := map[string]string{
		"GET /api/health":          "pages/api/health.ts:1",
		"POST /api/orders/{id}":    "src/pages/api/orders/[id].ts:1",
		"GET /api/items/{slug}":    "pages/api/items/[...slug].js:1",
		"DELETE /api/items/{slug}": "pages/api/items/[...slug].js:1",
		"PUT /api/cart":            "pages/api/cart/index.tsx:1",
		"PATCH /api/cart":          "pages/api/cart/index.tsx:1",
		"POST /api/webhooks":       "pages/api/webhooks.mjs:1",
		"OPTIONS /api/webhooks":    "pages/api/webhooks.mjs:1",
		"GET /api/commented":       "pages/api/commented.ts:2",
	}
	if !maps.Equal(got, want) {
		t.Fatalf("Next.js Pages API routes:\ngot:  %v\nwant: %v", got, want)
	}
}

func TestNormalizeRoutePathNextOptionalCatchAll(t *testing.T) {
	if got := normalizeRoutePath("/docs/[[...slug]]"); got != "/docs/{slug}" {
		t.Fatalf("normalizeRoutePath optional catch-all = %q, want /docs/{slug}", got)
	}
	if got := normalizeRoutePath("/docs/[...slug]"); got != "/docs/{slug}" {
		t.Fatalf("normalizeRoutePath catch-all = %q, want /docs/{slug}", got)
	}
}

func TestExpressMountedSubRoutersESMAndCJS(t *testing.T) {
	got := scanJSRoutes(t, map[string]string{
		"src/app.ts": `import express from 'express';
import ordersRouter from './routes/orders.js';
import { healthRouter } from './routes';
const admin = require('./routes/admin');
const app = express();
const API_PREFIX = '/api/v1';
app.use(API_PREFIX, authMiddleware, rateLimit(), ordersRouter);
app.use(healthRouter);
app.use('/admin', admin.adminRouter);
app.use('/direct', require('./routes/direct'));
`,
		"src/routes/orders.ts": `import { Router } from 'express';
const router = Router();
router.get('/', listOrders);
router.post('/:id/cancel', cancelOrder);
export default router;
`,
		"src/routes/index.ts": `export { healthRouter } from './health';`,
		"src/routes/health.ts": `import express from 'express';
export const healthRouter = express.Router();
healthRouter.get('/healthz', check);
`,
		"src/routes/admin.js": `const express = require('express');
const adminRouter = express.Router();
adminRouter.delete('/users/:id', dropUser);
exports.adminRouter = adminRouter;
`,
		"src/routes/direct.js": `const { Router } = require('express');
const r = Router();
r.put('/settings', updateSettings);
module.exports = r;
`,
		"src/routes/unmounted.ts": `import express from 'express';
const dead = express.Router();
dead.get('/never-mounted', noop);
export default dead;
`,
	})
	want := map[string]string{
		"GET /api/v1":              "src/routes/orders.ts:3",
		"POST /api/v1/{id}/cancel": "src/routes/orders.ts:4",
		"GET /healthz":             "src/routes/health.ts:3",
		"DELETE /admin/users/{id}": "src/routes/admin.js:3",
		"PUT /direct/settings":     "src/routes/direct.js:3",
	}
	if !maps.Equal(got, want) {
		t.Fatalf("Express mounted routes:\ngot:  %v\nwant: %v", got, want)
	}
}

func TestFastifyPluginsAndInlineRegister(t *testing.T) {
	got := scanJSRoutes(t, map[string]string{
		"src/server.ts": `import Fastify from 'fastify';
import ordersPlugin from './plugins/orders';
import { usersPlugin } from './plugins/users';
const app = Fastify({ logger: true });
app.register(ordersPlugin, { prefix: '/v1/orders' });
app.register(usersPlugin, { prefix: '/v1/users' });
app.register(async (v2) => {
  v2.get('/status', statusHandler);
  v2.register(async (nested) => {
    nested.post('/items', createItem);
  }, { prefix: '/catalog' });
}, { prefix: '/v2' });
`,
		"src/plugins/orders.ts": `export default async function ordersPlugin(instance: FastifyInstance, opts: unknown) {
  instance.get('/:id', getOrder);
}
`,
		"src/plugins/users.ts": `export const usersPlugin = async (f: FastifyInstance) => {
  f.patch('/:userId', updateUser);
};
export async function unusedPlugin(f: FastifyInstance) {
  f.delete('/dead', noop);
}
`,
	})
	want := map[string]string{
		"GET /v1/orders/{id}":      "src/plugins/orders.ts:2",
		"PATCH /v1/users/{userId}": "src/plugins/users.ts:2",
		"GET /v2/status":           "src/server.ts:8",
		"POST /v2/catalog/items":   "src/server.ts:10",
	}
	if !maps.Equal(got, want) {
		t.Fatalf("Fastify routes:\ngot:  %v\nwant: %v", got, want)
	}
}

func TestHonoMountedAndStandalone(t *testing.T) {
	// Multi-file Hono with mounted sub-app: sub-app must not emit unmounted routes.
	got := scanJSRoutes(t, map[string]string{
		"src/index.ts": `import { Hono } from 'hono';
import books from './books';
const app = new Hono().basePath('/api');
app.get('/ping', (c) => c.text('pong'));
app.route('/books', books);
export default app;
`,
		"src/books.ts": `import { Hono } from 'hono';
const books = new Hono();
books.get('/:isbn', (c) => c.json({}));
books.post('/', (c) => c.json({}));
export default books;
`,
	})
	want := map[string]string{
		"GET /api/ping":         "src/index.ts:4",
		"GET /api/books/{isbn}": "src/books.ts:3",
		"POST /api/books":       "src/books.ts:4",
	}
	if !maps.Equal(got, want) {
		t.Fatalf("Hono multi-file routes:\ngot:  %v\nwant: %v", got, want)
	}

	// Single-file standalone Hono app (unmounted root) emits its routes.
	standalone := scanJSRoutes(t, map[string]string{
		"worker.ts": `import { Hono } from 'hono';
const app = new Hono();
app.get('/health', (c) => c.text('ok'));
export default app;
`,
	})
	if !maps.Equal(standalone, map[string]string{"GET /health": "worker.ts:3"}) {
		t.Fatalf("Hono standalone routes: got %v", standalone)
	}
}

func TestJSRoutesFailClosedAndCyclesAndBackwardsCompat(t *testing.T) {
	// Dynamic prefixes, spread options, non-object options, non-express Router must fail closed.
	bad := scanJSRoutes(t, map[string]string{
		"app.ts": `import express from 'express';
import Fastify from 'fastify';
import { Hono } from 'hono';
import { Router as FakeRouter } from 'react-router';
const app = express();
const sub = express.Router();
sub.get('/secret', h);
app.use(getPrefix(), sub);
app.use(dynamicPrefix, sub);
app.use(` + "`/v1/${ver}`" + `, sub);
app.use('/v1', ...middlewares, sub);

const f = Fastify();
async function plugin(inst) { inst.get('/hidden', h); }
f.register(plugin, opts);
f.register(plugin, { ...opts, prefix: '/v1' });
f.register(plugin, { prefix: getPrefix() });
f.register(plugin, { [key]: '/v1' });

const hApp = new Hono();
const hSub = new Hono();
hSub.get('/hono-hidden', h);
hApp.route(getPrefix(), hSub);

const fake = FakeRouter();
fake.get('/react', h);
`,
	})
	if len(bad) != 0 {
		t.Fatalf("dynamic/unsafe mounts leaked routes: %v", bad)
	}

	// Cycle detection + repeated mounts.
	cyclic := scanJSRoutes(t, map[string]string{
		"cycle.ts": `import express from 'express';
const app = express();
const a = express.Router();
const b = express.Router();
b.get('/leaf', h);
a.use('/b', b);
b.use('/a', a);
app.use('/v1', a);
app.use('/v2', a);
`,
	})
	wantCyclic := map[string]string{
		"GET /v1/b/leaf": "cycle.ts:5",
		"GET /v2/b/leaf": "cycle.ts:5",
	}
	if !maps.Equal(cyclic, wantCyclic) {
		t.Fatalf("cyclic mount resolution: got %v, want %v", cyclic, wantCyclic)
	}

	// Backwards compatibility for unbound conventional names.
	compat := scanJSRoutes(t, map[string]string{
		"legacy.js": `app.get('/legacy', h);
router.post('/items/:id', h);
`,
	})
	wantCompat := map[string]string{
		"GET /legacy":      "legacy.js:1",
		"POST /items/{id}": "legacy.js:2",
	}
	if !maps.Equal(compat, wantCompat) {
		t.Fatalf("backwards compat routes: got %v, want %v", compat, wantCompat)
	}
}

func TestJSMountedRouterEndToEndAutoDetect(t *testing.T) {
	dir := t.TempDir()
	write := func(rel, content string) {
		t.Helper()
		full := filepath.Join(dir, rel)
		if err := os.MkdirAll(filepath.Dir(full), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(full, []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	write("services/catalog/package.json", `{"name":"catalog","dependencies":{"express":"^4.19.0"}}`)
	write("services/catalog/src/index.ts", `import express from 'express';
import booksRouter from './routes/books.js';
const app = express();
app.use('/v1/books', booksRouter);
`)
	write("services/catalog/src/routes/books.ts", `import { Router } from 'express';
const router = Router();
router.get('/:isbn', getBook);
export default router;
`)
	write("services/web/package.json", `{"name":"web","dependencies":{"axios":"^1.7.0"}}`)
	write("services/web/src/client.ts", `import axios from 'axios';
const catalog = axios.create({ baseURL: 'http://catalog/v1' });
export function loadBook(isbn: string) {
  return catalog.get(`+"`books/${isbn}`"+`);
}
`)

	res, err := AutoDetect(dir, nil)
	if err != nil {
		t.Fatalf("AutoDetect failed: %v", err)
	}
	if !slices.Contains(res.Services[0].RuntimeNeeds.ExposedRoutes, "GET /v1/books/{isbn}") &&
		res.RouteLocations["catalog"]["GET /v1/books/{isbn}"] == "" {
		t.Fatalf("missing mounted Express route in AutoDetect: %+v", res.RouteLocations)
	}
	foundEdge := false
	for _, d := range res.Dependencies {
		if d.Consumer == "web" && d.Producer == "catalog" && d.OperationKey == "GET /v1/books/{isbn}" {
			foundEdge = true
			break
		}
	}
	if !foundEdge {
		t.Fatalf("expected web -> catalog GET /v1/books/{isbn} via Axios baseURL + Express sub-router, got deps: %+v", res.Dependencies)
	}
	_ = fmt.Sprint(res)
}
