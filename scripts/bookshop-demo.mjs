// Refresh the portable demo from real Git comparisons and Go HTTP responses.
// Run from the repository root after make build. No network beyond loopback.
import assert from "node:assert/strict";
import { execFileSync, spawnSync } from "node:child_process";
import { mkdtempSync, readFileSync, rmSync, writeFileSync } from "node:fs";
import { tmpdir } from "node:os";
import { join, resolve } from "node:path";

const html = resolve("docs/bookshop.html");
const binary = resolve("bin/tessera");
const cases = ["original", "rename", "source", "optional", "both"];
const [, , mode = "--check", example] = process.argv;
if (!["--check", "--write", "--example"].includes(mode) || (mode === "--example" ? !cases.includes(example) : example !== undefined)) {
  throw Error("Use --check, --write or --example original|rename|source|optional|both");
}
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
	json.NewEncoder(w).Encode(map[string]string{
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
	"io"
	"net/http"
	"net/http/httptest"
	"os"
)

var seededTitle = "The Glass Sea"

func main() {
	if len(os.Args) == 2 && os.Args[1] == "--empty" { seededTitle = "" }
	server := httptest.NewServer(routes())
	defer server.Close()
	for _, path := range []string{"/books/42", "/authors"} {
		response, err := http.Get(server.URL + path)
		if err != nil { panic(err) }
		if response.StatusCode != 200 { panic(response.Status) }
		if _, err := io.Copy(os.Stdout, response.Body); err != nil { panic(err) }
		response.Body.Close()
	}
}
`;

// Keep this runnable in --example so an agent can verify the old reader
// independently of the static result. Only the fixture client is imported.
const replay = `import { execFileSync } from "node:child_process";
import { bookTitle } from "./services/storefront/client.ts";

const output = execFileSync("go", ["run", "main.go", "run.go", ...process.argv.slice(2)], {
  cwd: new URL("./services/catalog/", import.meta.url),
  encoding: "utf8"
});
const [book, authors] = output.trim().split("\\n").map(body => JSON.parse(body));
globalThis.fetch = async path => {
  if (path !== "/books/42") throw Error("Unexpected request");
  return Response.json(book);
};
let storefront;
try {
  storefront = await bookTitle();
} catch (error) {
  if (!(error instanceof TypeError)) throw error;
  storefront = error.name;
}
console.log(JSON.stringify({ book, authors, storefront }, null, 2));
`;

function build(shop) {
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
  const results = { client };
  for (const scenario of example ? [example] : cases) {
    const both = scenario === "both";
    const rename = scenario === "rename";
    const optional = scenario === "optional";
    const handler = optional ? main.replace(/map\[string\]string\{[^}]*\}/, `struct {
		ID    string \`json:"id"\`
		Title string \`json:"title,omitempty"\`
	}{r.PathValue("id"), seededTitle}`)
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
    assert.equal(book.title, both || optional || scenario === "original" ? "The Glass Sea" : undefined);
    assert.equal(book.name, optional || scenario === "original" ? undefined : "The Glass Sea");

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
    const call = hit.call_sites[0];
    assert.equal(call.possible_read.location, location);
    assert.equal(call.possible_read.field, "title");
    assert.equal(hit.operation, "GET /books/{id}");
    const args = { ...hit.watch_arguments, mode: "any", control_operation: "GET /authors", expected_base: base };
    const request = JSON.stringify({ jsonrpc: "2.0", id: 1, method: "tools/call", params: { name: "tessera_watch", arguments: args } });
    const reply = execFileSync(binary, ["mcp", "--local", shop], { ...options, input: request + "\n" });
    const watch = JSON.parse(reply).result.structuredContent;
    assert.equal(watch.base_commit, base);
    assert.equal(watch.control.status, "unchanged");
    assert.equal(watch.target.signal, { original: "none", rename: "breaking_contract", source: "source_hint", optional: "source_hint", both: "contract_change" }[scenario]);
    assert.equal(report.gate, rename ? "fail" : "pass");
    assert.equal(frozen.gate, rename || optional || scenario === "source" ? "fail" : "pass");
    const findings = report.matched_review?.findings ?? [];
    assert.deepEqual(findings.map(f => f.rule), {
      original: [], rename: ["RESPONSE_FIELD_REMOVED", "GO_RESPONSE_KEY_REMOVED"],
      source: ["GO_RESPONSE_KEY_REMOVED"], optional: ["GO_RESPONSE_KEY_MADE_OPTIONAL"], both: [],
    }[scenario]);
    // Keep the actual sections the lesson uses. Omit transient Git IDs and local paths.
    results[scenario] = {
      book, authors, storefront, empty,
      handler: handler.slice(handler.indexOf("func book("), handler.indexOf("func authors(")).trimEnd(),
      schemaLine: schema.slice(0, schema.indexOf("required: [")).split("\n").length,
      schema: schema.slice(schema.indexOf("required: ["), schema.indexOf("  /authors:")).trimEnd().replaceAll("\n                ", "\n"),
      preflight: {
        status: report.status, gate: report.gate, impact: report.impact.results[0],
        findings: findings.map(({ rule, path, field_path, summary, action }) => ({ rule, path, field_path, summary, action })),
      },
      freeze: { status: frozen.status, gate: frozen.gate },
      watch: { target: watch.target, control: watch.control },
    };
  }
  return results;
}

let keep = false;
try {
  const shop = execFileSync("sh", ["docs/getting-started/bookshop.sh"], { env, encoding: "utf8" }).trim();
  const results = build(shop);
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
    console.log("Verified five bookshop scenarios and six HTTP responses, preflights, freeze gates and operation watches.");
  }
} finally {
  if (!keep) rmSync(temp, { recursive: true, force: true });
}
