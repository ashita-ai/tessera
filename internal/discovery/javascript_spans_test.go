package discovery

import (
	"testing"
	"testing/fstest"
)

func TestJSRouteSpansExpressFastifyAndIdentifiers(t *testing.T) {
	const expressSrc = `import express from "express";
const router = express.Router();

async function listOrders(req, res) {
  const items = await loadOrders();
  res.json({ items });
}

const deleteOrder = async (req, res) => {
  await removeOrder(req.params.id);
  res.status(204).end();
};

router.get("/orders", listOrders);

router.post("/orders", requireAuth, async (req, res) => {
  const note = "brace } in string";
  // comment with ) and }
  const created = await createOrder(req.body);
  res.status(201).json(created);
});

router.put("/orders/:id", function updateOrder(req, res) {
  res.json({ id: req.params.id });
});

router.delete("/orders/:id", deleteOrder);
`
	const fastifySrc = `export default async function routes(fastify) {
  fastify.get("/health", async (req, reply) => {
    return { ok: true };
  });
}
`
	tree := fstest.MapFS{
		"src/orders.ts":  {Data: []byte(expressSrc)},
		"src/fastify.js": {Data: []byte(fastifySrc)},
	}
	locs := []string{
		"src/orders.ts:14",
		"src/orders.ts:16",
		"src/orders.ts:23",
		"src/orders.ts:27",
		"src/fastify.js:2",
	}
	got := JSRouteSpans(tree, locs)
	want := map[string]HandlerSpan{
		"src/orders.ts:14": {File: "src/orders.ts", Name: "listOrders", Start: 4, End: 7},
		"src/orders.ts:16": {File: "src/orders.ts", Name: "inline", Start: 16, End: 21},
		"src/orders.ts:23": {File: "src/orders.ts", Name: "updateOrder", Start: 23, End: 25},
		"src/orders.ts:27": {File: "src/orders.ts", Name: "deleteOrder", Start: 9, End: 12},
		"src/fastify.js:2": {File: "src/fastify.js", Name: "inline", Start: 2, End: 4},
	}
	if len(got) != len(want) {
		t.Fatalf("got %d spans %+v, want %d", len(got), got, len(want))
	}
	for loc, w := range want {
		if got[loc] != w {
			t.Errorf("%s: got %+v, want %+v", loc, got[loc], w)
		}
	}
}

func TestJSRouteSpansNextJSAppRouter(t *testing.T) {
	const routeTS = `import { NextResponse } from "next/server";

export async function GET(request: Request): Promise<Response> {
  const data = { status: "ok" };
  return NextResponse.json(data);
}

export const POST = async (request: Request) => {
  const body = await request.json();
  return NextResponse.json(body, { status: 201 });
};

async function handleDelete(request: Request) {
  return new Response(null, { status: 204 });
}

export { handleDelete as DELETE };
`
	tree := fstest.MapFS{
		"app/api/orders/route.ts": {Data: []byte(routeTS)},
	}
	locs := []string{
		"app/api/orders/route.ts:3",
		"app/api/orders/route.ts:8",
		"app/api/orders/route.ts:17",
	}
	got := JSRouteSpans(tree, locs)
	want := map[string]HandlerSpan{
		"app/api/orders/route.ts:3":  {File: "app/api/orders/route.ts", Name: "GET", Start: 3, End: 6},
		"app/api/orders/route.ts:8":  {File: "app/api/orders/route.ts", Name: "POST", Start: 8, End: 11},
		"app/api/orders/route.ts:17": {File: "app/api/orders/route.ts", Name: "handleDelete", Start: 13, End: 15},
	}
	if len(got) != len(want) {
		t.Fatalf("got %d spans %+v, want %d", len(got), got, len(want))
	}
	for loc, w := range want {
		if got[loc] != w {
			t.Errorf("%s: got %+v, want %+v", loc, got[loc], w)
		}
	}
}
