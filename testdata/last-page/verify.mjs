// scripts/last-page.mjs copies this test beside two local builds and one
// reader. The producer under test has no access to the signing key.
import assert from "node:assert/strict";
import { createHash } from "node:crypto";
import { once } from "node:events";
import { readFileSync, writeFileSync } from "node:fs";
import { createServer } from "node:http";
import test from "node:test";
import { handle as original } from "./original.mjs";
import { handle as candidate } from "./candidate.mjs";
import { exportOrders } from "./export.mjs";

const { READER, PRODUCER, SERVING } = process.env;
const bytes = readFileSync(new URL("./candidate.mjs", import.meta.url));
const artifact = "api=sha256:" + createHash("sha256").update(bytes).digest("hex");
const expected = [101, 102, 103, 104, 105];

for (const pattern of ["original", "candidate", "mixed", "rollback"]) {
  const startNew = pattern === "candidate" || pattern === "rollback";
  const switches = pattern === "mixed" || pattern === "rollback";
  const label = switches ? "switch" : "steady";
  const first = startNew ? PRODUCER : SERVING;
  test("export " + label + " reader " + READER + " build " + PRODUCER + " first " + first + " " + artifact, async t => {
    const pages = [];
    const server = createServer((req, res) => {
      // The count request does not advance the export.
      const useNew = switches && pages.length > 0 ? !startNew : startNew;
      res.setHeader("x-build", useNew ? "candidate" : "original");
      (useNew ? candidate : original)(req, res);
    });
    server.listen(0, "127.0.0.1");
    await once(server, "listening");
    t.after(() => server.close());
    async function get(path) {
      const url = "http://127.0.0.1:" + server.address().port + path;
      const response = await fetch(url, { redirect: "error", signal: AbortSignal.timeout(3000) });
      assert.equal(response.status, 200);
      const body = await response.json();
      if (path !== "/orders/count") {
        pages.push({ path, build: response.headers.get("x-build"), status: response.status, body });
      }
      return body;
    }
    const { count } = await get("/orders/count");
    assert.equal(count, expected.length);
    const ids = await exportOrders(get);
    writeFileSync(pattern + ".json", JSON.stringify({ count, ids, pages }));
    assert.deepEqual(ids, expected, "Export lost or duplicated orders");
  });
}
