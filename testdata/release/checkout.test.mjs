// This trusted test receives a contract fixture and no signing credentials.
// Serve its example over HTTP so both revisions exercise the real decoder.
import assert from "node:assert/strict";
import { randomBytes } from "node:crypto";
import { once } from "node:events";
import { readFileSync, writeFileSync } from "node:fs";
import { createServer } from "node:http";
import test from "node:test";

function checkout(book, reader) {
  const fields = reader === "old" ? ["id", "title"] : ["id", "title", "format"];
  for (const key of Object.keys(book)) {
    if (!fields.includes(key)) throw new Error("Unknown book property " + key);
  }
  return { title: book.title.toUpperCase(), format: book.format ?? "print" };
}

test("checkout reads a book", async () => {
  const spec = JSON.parse(readFileSync("catalog.json", "utf8"));
  const operation = spec.paths["/books/{id}"].get;
  const body = operation.responses["200"].content["application/json"].example;
  const traceId = randomBytes(16).toString("hex");
  const spanId = () => randomBytes(8).toString("hex");
  const parent = spanId();
  const now = () => String(BigInt(Date.now()) * 1_000_000n);
  const startTimeUnixNano = now();
  const spans = [];
  function span(service, data) {
    const attributes = [
      { key: "http.request.method", value: { stringValue: "GET" } },
      { key: "http.route", value: { stringValue: "/books/{id}" } },
      { key: "http.response.status_code", value: { intValue: "200" } },
    ];
    spans.push({
      resource: { attributes: [{ key: "service.name", value: { stringValue: service } }] },
      scopeSpans: [{ spans: [{ name: "GET /books/{id}", attributes, startTimeUnixNano, endTimeUnixNano: now(), ...data }] }],
    });
  }
  const server = createServer((req, res) => {
    if (req.method !== "GET" || req.url !== "/books/7") return res.writeHead(404).end();
    const context = /^00-([0-9a-f]{32})-([0-9a-f]{16})-01$/.exec(req.headers.traceparent);
    if (!context) return res.writeHead(400).end();
    res.writeHead(200, { "Content-Type": "application/json" }).end(JSON.stringify(body));
    span(process.env.PRODUCER, { traceId: context[1], spanId: spanId(), parentSpanId: context[2], kind: 2 });
  });
  server.listen(0, "127.0.0.1");
  await once(server, "listening");
  try {
    const response = await fetch("http://127.0.0.1:" + server.address().port + "/books/7", {
      headers: { traceparent: "00-" + traceId + "-" + parent + "-01" },
    });
    assert.equal(response.status, 200);
    const value = await response.json();
    span("checkout", { traceId, spanId: parent, kind: 3 });
    writeFileSync("trace.json", JSON.stringify({ resourceSpans: spans }));
    const observed = { status: response.status, body: value };
    try {
      observed.decoded = checkout(value, process.env.READER);
    } catch (error) {
      observed.error = error.message;
      throw error;
    } finally {
      writeFileSync("response.json", JSON.stringify(observed));
    }
    assert.deepEqual(observed.decoded, {
      title: "THE GLASS SEA",
      format: process.env.CATALOG === "new" ? "audio" : "print",
    });
  } finally {
    server.close();
  }
});
