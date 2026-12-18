// Refresh the portable demo from real Git comparisons and Go HTTP responses.
// Run from the repository root after make build. No network beyond loopback.
import assert from "node:assert/strict";
import { execFileSync, spawn, spawnSync } from "node:child_process";
import { once } from "node:events";
import { createInterface } from "node:readline";
import { mkdtempSync, readFileSync, rmSync, writeFileSync } from "node:fs";
import { tmpdir } from "node:os";
import { join, resolve } from "node:path";
import { demoBinary, usage } from "./lib/demo.mjs";

const html = resolve("docs/bookshop.html");
const cases = ["original", "rename", "source", "array", "optional", "both", "reader"];
const [, , mode = "--check", example] = process.argv;
usage(`node scripts/bookshop-demo.mjs [option]
  --example NAME  Make a disposable checkout and print its path without Tessera.
                  Choose original, rename, source, array, optional, both or reader.
  --check         Compare a replay with docs/bookshop.html (default).
  --write         Replace the recorded results in docs/bookshop.html.
Run make build first for --check or --write. See docs/getting-started/first-review.md.`,
  mode === "--example" ? process.argv.length === 4 && cases.includes(example)
    : process.argv.length <= 3 && ["--check", "--write"].includes(mode));
const binary = demoBinary(mode !== "--example");
const temp = mkdtempSync(join(tmpdir(), "tessera-lab-"));
const env = { ...process.env, TMPDIR: temp, GOWORK: "off", GIT_CONFIG_GLOBAL: "/dev/null", GIT_CONFIG_NOSYSTEM: "1" };
for (const key of Object.keys(env)) {
  if (/^GIT_(DIR|WORK_TREE|COMMON_DIR|INDEX_FILE|OBJECT_DIRECTORY|ALTERNATE_OBJECT_DIRECTORIES|CONFIG_COUNT)$/.test(key)) delete env[key];
}
const catalog = "services/catalog/";
const location = "services/storefront/client.ts:4";
const main = `package main

import (
	"encoding/json"
	"net/http"
)

func routes() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /books/{id}", book)
	mux.HandleFunc("GET /authors", authors)
	return mux
}

func book(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(map[string]any{
		"id":    r.PathValue("id"),
		"title": "The Glass Sea",
	})
}

func authors(w http.ResponseWriter, r *http.Request) {
	json.NewEncoder(w).Encode([]string{"Mira Vale"})
}
`;

// Start an actual server so routing, status and encoding are exercised together.
const runner = `package main

import (
	"fmt"
	"io"
	"net/http/httptest"
	"os"
)

var seededTitle = "The Glass Sea"

func main() {
	if len(os.Args) == 2 && os.Args[1] == "--empty" { seededTitle = "" }
	server := httptest.NewServer(routes())
	defer server.Close()
	fmt.Println(server.URL)
	io.Copy(io.Discard, os.Stdin)
}
`;

// The example imports only its own fixture client. Resolve relative URLs
// against the Go test server and keep the real HTTP response for json().
const replay = `import { execFileSync, spawn } from "node:child_process";
import { mkdtempSync, rmSync, writeFileSync } from "node:fs";
import { tmpdir } from "node:os";
import { join } from "node:path";
import { createInterface } from "node:readline";
import { bookTitle } from "./services/storefront/client.ts";

const catalog = new URL("./services/catalog/", import.meta.url);
const base = process.argv.includes("--base");
const dir = mkdtempSync(join(tmpdir(), "bookshop-server-"));
try {
  if (base) {
    for (const file of ["main.go", "run.go"]) {
      const content = execFileSync("git", ["show", "HEAD:services/catalog/" + file], { cwd: catalog });
      writeFileSync(join(dir, file), content);
    }
  }
  const server = join(dir, "catalog");
  execFileSync("go", ["build", "-o", server, "main.go", "run.go"], { cwd: base ? dir : catalog });
  const child = spawn(server, process.argv.includes("--empty") ? ["--empty"] : [], { stdio: ["pipe", "pipe", "inherit"] });
  const done = new Promise((resolve, reject) => {
    child.on("error", reject);
    child.on("close", resolve);
  });
  try {
    const lines = createInterface({ input: child.stdout });
    const { value: url } = await lines[Symbol.asyncIterator]().next();
    if (!url) throw Error("Server did not start");
    const request = globalThis.fetch;
    let book, storefront;
    globalThis.fetch = async path => {
      if (path !== "/books/42") throw Error("Unexpected request");
      const response = await request(new URL(path, url));
      if (response.status !== 200) throw Error("Book HTTP " + response.status);
      book = await response.clone().json();
      return response;
    };
    try {
      storefront = await bookTitle();
    } catch (error) {
      if (!(error instanceof TypeError) || !book) throw error;
      storefront = error.name;
    }
    const control = await request(new URL("/authors", url));
    if (control.status !== 200) throw Error("Authors HTTP " + control.status);
    const authors = await control.json();
    console.log(JSON.stringify({ book, authors, storefront }, null, 2));
  } finally {
    child.stdin.end();
    if (await done !== 0) throw Error("Server failed");
  }
} finally {
  rmSync(dir, { recursive: true, force: true });
}
`;

async function capture(shop) {
  // Keep the same MCP process while the tracked files change. Checkpoints
  // live in that process and cannot be replayed in another session.
  const child = spawn(binary, ["mcp", "--local", shop], { cwd: shop, env, stdio: ["pipe", "pipe", "inherit"] });
  const closed = once(child, "close");
  const lines = createInterface({ input: child.stdout })[Symbol.asyncIterator]();
  let id = 0;
  const call = async (name, args) => {
    child.stdin.write(JSON.stringify({ jsonrpc: "2.0", id: ++id, method: "tools/call", params: { name, arguments: args } }) + "\n");
    const reply = JSON.parse((await lines.next()).value);
    assert.equal(reply.id, id);
    assert(!reply.result.isError, reply.result.content[0].text);
    assert.deepEqual(JSON.parse(reply.result.content[0].text), reply.result.structuredContent);
    return reply.result.structuredContent;
  };
  try {
    return await build(shop, call);
  } finally {
    child.stdin.end();
    const [code] = await closed;
    assert.equal(code, 0);
  }
}

async function build(shop, call) {
  const options = { cwd: shop, env, encoding: "utf8" };
  const git = (...args) => execFileSync("git", ["-c", "core.hooksPath=/dev/null", ...args], options).trim();
  const write = (file, content) => writeFileSync(join(shop, catalog, file), content);
  // Reuse the walkthrough's unchanged TypeScript client, open routes and schema.
  // Its Go variant can expose a source warning when the schema stays unchanged.
  git("restore", catalog);
  git("rm", "-q", catalog + "main.py");
  write("main.go", main);
  write("run.go", runner);
  writeFileSync(join(shop, "try.mjs"), replay);
  git("add", catalog, "try.mjs");
  git("-c", "user.name=Bookshop", "-c", "user.email=shop@example.invalid", "commit", "-qm", "Serve the book in Go");
  const base = git("rev-parse", "HEAD");
  const spec = readFileSync(join(shop, catalog, "openapi.yaml"), "utf8");
  const prop = "                  title: {type: string}";
  assert.ok(spec.includes(prop) && spec.includes("[id, title]"));
  const title = '"title": "The Glass Sea",';
  const name = '"name":  "The Glass Sea",';
  const client = readFileSync(join(shop, "services/storefront/client.ts"), "utf8").trimEnd();
  const setClient = expression => writeFileSync(join(shop, "services/storefront/client.ts"), client.replace("book.title", expression) + "\n");
  const results = { client, rollout: {}, repairs: {} };
  let recheck = { freeze: true, expected_base: base };
  for (const scenario of example ? [example] : cases) {
    const reader = scenario === "reader";
    const both = scenario === "both" || reader;
    setClient(reader ? "book.name" : "book.title");
    const rename = scenario === "rename";
    const array = scenario === "array";
    const optional = scenario === "optional";
    const handler = optional ? main.replace(/map\[string\]any\{[^}]*\}/, `struct {
		ID    string \`json:"id"\`
		Title string \`json:"title,omitempty"\`
	}{r.PathValue("id"), seededTitle}`)
      : array ? main.replace(title, '"title": []string{"The Glass Sea"},')
      : main.replace(title, both ? title + "\n\t\t" + name : scenario === "original" ? title : name);
    write("main.go", handler);
    const newProp = prop.replace("title", "name");
    const schema = rename ? spec.replace("[id, title]", "[id, name]").replace(prop, newProp)
      : both ? spec.replace(prop, prop + "\n" + newProp) : spec;
    write("openapi.yaml", schema);
    if (mode === "--example") return;

    const runClient = (...args) => JSON.parse(execFileSync(process.execPath,
      ["--experimental-strip-types", "try.mjs", ...args], options));
    const { book, authors, storefront } = runClient();
    const empty = optional ? runClient("--empty") : undefined;
    if (optional) {
      assert.deepEqual(empty.book, { id: "42" });
      assert.equal(empty.storefront, "TypeError");
      assert.deepEqual(empty.authors, authors);
    }
    assert.equal(storefront, both || optional || scenario === "original" ? "THE GLASS SEA" : "TypeError");
    assert.equal(book.id, "42");
    assert.deepEqual(authors, ["Mira Vale"]);
    assert.deepEqual(book.title, array ? ["The Glass Sea"] : both || optional || scenario === "original" ? "The Glass Sea" : undefined);
    assert.equal(book.name, array || optional || scenario === "original" ? undefined : "The Glass Sea");

    if (["original", "rename", "both"].includes(scenario)) {
      setClient("book.name");
      const updated = runClient();
      setClient("(book.name ?? book.title)");
      const fallback = runClient();
      setClient("book.title");
      for (const run of [updated, fallback]) {
        assert.deepEqual(run.book, book);
        assert.deepEqual(run.authors, authors);
      }
      assert.equal(updated.storefront, scenario === "original" ? "TypeError" : "THE GLASS SEA");
      assert.equal(fallback.storefront, "THE GLASS SEA");
      results.rollout[scenario] = { old: storefront, new: updated.storefront, fallback: fallback.storefront };
    }
    if (reader) {
      const rollback = runClient("--base");
      assert.deepEqual(rollback.book, results.original.book);
      assert.deepEqual(rollback.authors, authors);
      assert.equal(rollback.storefront, results.rollout.original.new);
    }

    const preflight = freeze => {
      const args = ["preflight", location, "--expected-base", base, ...(freeze ? ["--freeze"] : [])];
      const run = spawnSync(binary, args, options);
      if (run.error) throw run.error;
      assert.ok(run.stdout, run.stderr);
      const report = JSON.parse(run.stdout);
      assert.equal(report.base_commit, base);
      assert.equal(run.status, report.gate === "fail" ? 1 : 0, run.stderr);
      return report;
    };
    const report = preflight(false);
    const frozen = preflight(true);
    const hit = report.impact.results[0];
    const site = hit.call_sites[0];
    assert.equal(site.possible_read.location, location);
    assert.equal(site.possible_read.field, reader ? "name" : "title");
    assert.equal(hit.operation, "GET /books/{id}");
    const { expected_base: expectedBase, ...watchArguments } = hit.watch_arguments;
    assert.equal(expectedBase, base);
    assert.equal(watchArguments.expected_head, "working_tree");
    const args = { ...hit.watch_arguments, mode: "any", control_operation: "GET /authors" };
    const watch = await call("tessera_watch", args);
    assert.equal(watch.base_commit, base);
    assert.equal(watch.control.status, "unchanged");
    assert.equal(watch.target.signal, { original: "none", rename: "breaking_contract", source: "source_hint", array: "source_hint", optional: "source_hint", both: "contract_change", reader: "contract_change" }[scenario]);
    assert.equal(report.gate, rename ? "fail" : "pass");
    assert.equal(frozen.gate, rename || optional || array || scenario === "source" ? "fail" : "pass");
    const findings = report.matched_review?.findings ?? [];
    assert.deepEqual(findings.map(f => f.rule), {
      original: [], rename: ["RESPONSE_FIELD_REMOVED", "GO_RESPONSE_KEY_REMOVED"],
      source: ["GO_RESPONSE_KEY_REMOVED"], array: ["GO_RESPONSE_TYPE_CHANGED"],
      optional: ["GO_RESPONSE_KEY_MADE_OPTIONAL"], both: [], reader: ["GO_RESPONSE_READER_FIRST"],
    }[scenario]);
    if (["rename", "source", "both", "reader"].includes(scenario)) {
      const plan = await call("tessera_repair", recheck);
      assert.equal(plan.base_commit, base);
      assert.equal(plan.gate, frozen.gate);
      assert.equal(plan.total_findings, findings.length);
      assert.deepEqual(plan.tasks.map(t => t.rule), findings.map(f => f.rule));
      assert.equal(plan.delta?.since, recheck.since);
      const { resolved, remaining, introduced, unverified } = plan.delta ?? {};
      const delta = plan.delta && { resolved, remaining, introduced, unverified };
      if (delta) {
        assert.equal(unverified, 0);
        assert.deepEqual([resolved, remaining, introduced], {
          source: [1, 1, 0], both: [1, 0, 0], reader: [0, 0, 1],
        }[scenario]);
      }
      results.repairs[scenario] = {
        gate: plan.gate, total_findings: plan.total_findings, delta,
        tasks: plan.tasks.map(({ rule, state, path, rollout, test }) => ({ rule, state, path, rollout, test })),
      };
      recheck = plan.recheck_arguments;
      assert.equal(recheck.since, plan.review_id);
    }
    if (array) {
      const [writer, caller] = findings[0].evidence;
      assert.deepEqual([writer.base_type, writer.target_type], ["string", "array"]);
      assert.equal(caller.possible_read.location, location);
      assert.equal(caller.possible_read.field, "title");
    }
    if (reader) {
      const { candidate_read: read, base: previous } = findings[0].evidence[0];
      assert.equal(read.possible_read.location, location);
      assert.equal(read.key.location, catalog + "main.go:20");
      assert.equal(previous, catalog + "main.go:17");
      assert.deepEqual(watch.target.candidate_reads, [read]);
      results.reader = { rule: findings[0].rule, action: findings[0].action, gate: frozen.gate, previous, read };
      continue;
    }
    // Keep the actual sections the lesson uses. Omit transient Git IDs and local paths.
    results[scenario] = {
      book, authors, storefront, empty,
      handler: handler.slice(handler.indexOf("func book("), handler.indexOf("func authors(")).trimEnd(),
      schemaLine: schema.slice(0, schema.indexOf("required: [")).split("\n").length,
      schema: schema.slice(schema.indexOf("required: ["), schema.indexOf("  /authors:")).trimEnd().replaceAll("\n                ", "\n"),
      preflight: {
        status: report.status, gate: report.gate, impact: { ...hit, watch_arguments: watchArguments },
        findings: findings.map(({ rule, path, field_path, summary, action, evidence }) => ({
          rule, path, field_path, summary, action, evidence: array ? evidence : undefined,
        })),
      },
      freeze: { status: frozen.status, gate: frozen.gate },
      watch: { target: watch.target, control: watch.control },
    };
  }
  assert.ok(!JSON.stringify(results).includes(base), "The offline lesson must omit temporary Git IDs.");
  return results;
}

let keep = false;
try {
  const shop = execFileSync("sh", ["docs/getting-started/bookshop.sh"], { env, encoding: "utf8" }).trim();
  const results = mode === "--example" ? await build(shop) : await capture(shop);
  if (mode === "--example") {
    keep = true;
    console.log(shop);
  } else {
    const before = readFileSync(html, "utf8");
    const marker = /(<script id="captures" type="application\/json">)[\s\S]*?(<\/script>)/;
    assert.ok(marker.test(before));
    const data = JSON.stringify(results, null, 2).replaceAll("<", "\\u003c");
    const after = before.replace(marker, (_, start, end) => start + "\n" + data + "\n" + end);
    if (mode === "--write") writeFileSync(html, after);
    else assert.ok(after === before, "The bookshop demo changed. Run node scripts/bookshop-demo.mjs --write and inspect the diff.");
    console.log("Verified seven bookshop scenarios, nine client/server pairs, rollback, preflights, freeze gates, operation watches and repair deltas.");
  }
} finally {
  if (!keep) rmSync(temp, { recursive: true, force: true });
}
