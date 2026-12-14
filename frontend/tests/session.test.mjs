import assert from "node:assert/strict";
import test from "node:test";
import { api, loadServiceCatalog, session } from "../src/lib/api.ts";

test("only verified keys reach API requests and stale 401 responses do not end a new session", async (t) => {
  const states = [];
  const unsubscribe = session.subscribe(() => states.push(session.status()));
  t.after(unsubscribe);
  const requests = [];
  let rejectOldRequest;
  t.mock.method(globalThis, "fetch", async (path, init) => {
    requests.push([path, init]);
    if (path === "/api/v1/teams") {
      return new Promise((resolve) => { rejectOldRequest = () => resolve(new Response(null, { status: 401 })); });
    }
    if (path === "/healthz" || init.headers["X-API-Key"] === "valid") return Response.json({ services: 0 });
    return new Response(null, { status: 401 });
  });
  const pending = api.listTeams();
  await assert.rejects(api.stats(), /401/);
  await assert.rejects(session.connect("bad"), /invalid/);
  assert.equal(session.status(), "required");
  await session.connect(" valid ");
  rejectOldRequest();
  await assert.rejects(pending, /401/);
  assert.equal(session.status(), "connected");
  await api.stats();
  const [path, init] = requests.at(-1);
  assert.equal(path, "/api/v1/stats");
  assert.equal(init.redirect, "error");
  assert.equal(init.mode, "same-origin");
  assert.equal(init.headers["X-API-Key"], "valid");
  await api.health();
  assert.equal(requests.at(-1)[1].headers["X-API-Key"], undefined);
  session.disconnect();
  await assert.rejects(api.stats(), /401/);
  assert.equal(requests.at(-1)[1].headers["X-API-Key"], undefined);
  assert.deepEqual(states, ["required", "connected", "required"]);
});

test("catalog includes services beyond 300 and handles overlapping pages", async (t) => {
  const services = Array.from({length: 300}, (_, id) => ({ id: String(id) }));
  t.mock.method(globalThis, "fetch", async (path) => {
    const offset = new URL(path, "https://example.test").searchParams.get("offset");
    return Response.json({ services: offset === "0" ? services : [services[299], { id: "extra" }] });
  });
  const catalog = await loadServiceCatalog(new AbortController());
  assert.equal(catalog.services.length, 301);
  assert.equal(catalog.services.at(-1).id, "extra");
});
