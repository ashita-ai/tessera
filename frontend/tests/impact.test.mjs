import test from "node:test";
import assert from "node:assert/strict";
import { parseLocation, responseDifferences, impactHandoff } from "../src/lib/impact.ts";

test("source input is a checkout path and optional one-based line", () => {
  assert.deepEqual(parseLocation(" routes/books.go:12 "), { file: "routes/books.go", line: 12 });
  assert.deepEqual(parseLocation("public api/spec.yaml"), { file: "public api/spec.yaml" });
  for (const bad of ["", "../dir", "absolute/../dir", "//example.org", "/tmp", "a/.git/config", "a:0", "a:-3", "a:", "a:2147483648", "a:22:4", "x?key=token", "é".repeat(129)]) {
    assert.equal(parseLocation(bad), undefined, bad);
  }
});

test("show only literal status differences across declarations", () => {
  const a = { responses: ["204", "404"] };
  const b = { responses: ["204", "503", "404"] };
  assert.deepEqual(responseDifferences([a]), []);
  assert.deepEqual(responseDifferences([a, b]), ["503"]);
  assert.deepEqual(responseDifferences([a, b, {}]), ["204", "404", "503"]);
});

test("handoff preserves the input page, commit and coverage", () => {
  const input = { file: "routes.go", line: 14, offset: 5 };
  const result = { commit: "abc", unknowns: ["traffic"] };
  assert.deepEqual(JSON.parse(impactHandoff(input, result)), { request: { name: "tessera_impact", arguments: input }, result });
});
