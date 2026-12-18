// Compare operation alerts with responses to actual old-client requests.
// The optional JSON file supplies route shapes only. No project code runs.
import assert from "node:assert/strict";
import { execFileSync } from "node:child_process";
import { createHash } from "node:crypto";
import { mkdtempSync, readFileSync, rmSync, writeFileSync } from "node:fs";
import { tmpdir } from "node:os";
import { join, resolve } from "node:path";
import { localProject } from "./lib/public-project.mjs";

const binary = resolve(process.env.TESSERA_BIN || "bin/tessera");
const hash = x => createHash("sha256").update(x).digest("hex");
const doc = process.argv[2] && readFileSync(process.argv[2]);
const paths = doc ? JSON.parse(doc).paths : Object.fromEntries(
  Array.from({ length: 200 }, (_, n) => ["/items" + n + "/{id}", { get: {}, post: {} }]));
const rows = [];
let excluded = 0;
for (const [path, ops] of Object.entries(paths)) {
  for (const key of ["get", "post", "put", "patch", "delete", "head", "options"]) {
    if (!Object.hasOwn(ops, key)) continue;
    // Each case gets a private namespace. A fallback from another case
    // cannot serve this request. Normalize whole-segment parameter names.
    if (path.length > 220 || !/^\/(?:[\w.~-]+|\{[\w.-]+\})(?:\/(?:[\w.~-]+|\{[\w.-]+\}))*$/.test(path)
        || /\/\.{1,2}(?:\/|$)/.test(path)) {
      excluded++;
      continue;
    }
    const method = key.toUpperCase();
    const digest = hash(method + " " + path);
    const id = "r" + digest.slice(0, 10);
    let j = 0;
    const template = "/" + id + path.replace(/\{[^}]+\}/g, () => "{p" + j++ + "}");
    const request = template.replace(/\{\w+\}/g, "sample");
    // Assign cases before observing either outcome. About one operation
    // in thirty loses support. The rest include benign source refactors.
    const mutation = parseInt(digest.slice(10, 18), 16) % 30 === 0;
    const form = ["literal", "constant", "prefix", "local", "method", "parameter"][parseInt(digest.slice(18, 26), 16) % 6];
    rows.push({ id, method, request, template, mutation, form });
  }
}
assert(rows.length && new Set(rows.map(r => r.id)).size === rows.length);
const quote = JSON.stringify;
function register(r, after) {
  let method = r.method;
  if (r.mutation && after) {
    if (r.form !== "method") return "";
    method = method === "POST" ? "PUT" : "POST";
  }
  const pattern = method + " " + r.template;
  let arg = quote(pattern);
  let prefix = "";
  if (r.mutation || after) {
    switch (r.form) {
      case "constant":
        prefix = "const " + r.id + " = " + arg + "\n";
        arg = r.id;
        break;
      case "prefix":
        arg = quote(method + " /" + r.id) + " + " + quote(r.template.slice(r.id.length + 1));
        break;
      case "local":
        prefix = r.id + " := " + arg + "\n";
        arg = r.id;
        break;
      case "parameter":
        arg = quote(pattern.replaceAll("{p", "{item"));
        break;
    }
  }
  return prefix + "mux.HandleFunc(" + arg + ", respond)\n";
}

const driver = `package main
import (
 "encoding/json"
 "net/http"
 "net/http/httptest"
 "os"
)
func respond(w http.ResponseWriter, r *http.Request) { w.WriteHeader(204) }
func main() {
 mux := http.NewServeMux()
 setup(mux)
 server := httptest.NewServer(mux)
 defer server.Close()
 var probes []struct { Method, Request string }
 if err:=json.NewDecoder(os.Stdin).Decode(&probes);err!=nil{panic(err)}
 client := server.Client()
 codes := []int{}
 for _, probe := range probes {
  req,err:=http.NewRequest(probe.Method,server.URL+probe.Request,nil)
  if err!=nil{panic(err)}
  res,err:=client.Do(req)
  if err!=nil{panic(err)}
  res.Body.Close()
  codes=append(codes,res.StatusCode)
 }
 json.NewEncoder(os.Stdout).Encode(codes)
}
`;
const dir = mkdtempSync(join(tmpdir(), "tessera-mux-"));
const env = { ...process.env, GOENV: "off", GOFLAGS: "", GOWORK: "off", GOPROXY: "off", GOTOOLCHAIN: "local",
  GIT_CONFIG_GLOBAL: "/dev/null", GIT_CONFIG_NOSYSTEM: "1" };
for (const name of Object.keys(env)) {
  if (/^GIT_(DIR|WORK_TREE|COMMON_DIR|INDEX_FILE|OBJECT_DIRECTORY|ALTERNATE_OBJECT_DIRECTORIES|CONFIG_COUNT)$/.test(name)) delete env[name];
}
const git = (...args) => execFileSync("git", ["-c", "core.hooksPath=/dev/null", "-c", "user.name=probe",
  "-c", "user.email=probe@example.invalid", ...args], { cwd: dir, env, encoding: "utf8" }).trim();
function exercise(after) {
  const setup = rows.map(r => register(r, after)).join("");
  writeFileSync(join(dir, "routes.go"), 'package main\nimport "net/http"\nfunc setup(mux *http.ServeMux) {\n' + setup + "}\n");
  git("add", ".");
  git("commit", "-qm", after ? "candidate" : "baseline", "--allow-empty");
  const codes = JSON.parse(execFileSync("go", ["run", "."], {
    cwd: dir, env, input: JSON.stringify(rows.map(({ method, request }) => ({ method, request }))), timeout: 120000,
  }));
  assert.equal(codes.length, rows.length);
  return codes;
}
try {
  git("init", "-q");
  writeFileSync(join(dir, "go.mod"), "module example.org/routes\n\ngo 1.22\n");
  writeFileSync(join(dir, "main.go"), driver);
  const before = exercise(false);
  const after = exercise(true);
  assert(before.every(code => code === 204));
  assert(after.every(code => [204, 404, 405].includes(code)));
  const head = git("rev-parse", "HEAD");
  const alerted = new Set();
  let pages = 0;
  await localProject(binary, dir, head).local(async ({ call, base }) => {
    let offset = 0;
    for (;;) {
      const result = await call("review", { freeze: true, expected_base: base, limit: 20, offset });
      assert.equal(result.head_commit, head);
      assert.equal(result.coverage.route_check, "compared");
      const end = offset + (result.findings?.length ?? 0);
      assert.equal(end, result.next_offset ?? result.total_findings);
      for (const finding of result.findings || []) {
        if (finding.rule !== "REGISTRATION_MISSING") continue;
        const id = finding.operation.match(/^\w+ \/(r[\da-f]+)\//)?.[1];
        assert(id, finding.operation);
        alerted.add(id);
      }
      pages++;
      if (result.next_offset == null) break;
      assert(result.next_offset > offset);
      offset = result.next_offset;
    }
  });
  const table = () => ({ tp: 0, fp: 0, fn: 0, tn: 0 });
  const total = table(), groups = {};
  rows.forEach(({ id, form }, i) => {
    const alert = alerted.has(id), failed = after[i] !== before[i];
    const cell = failed ? (alert ? "tp" : "fn") : (alert ? "fp" : "tn");
    total[cell]++;
    (groups[form] ??= table())[cell]++;
  });
  assert.equal(total.tp + total.fp, alerted.size);
  console.log(JSON.stringify({ source: doc ? hash(doc) : "generated", operations: rows.length + excluded, excluded,
    exercised: rows.length, pages, total, groups }, null, 2));
  if (!doc) {
    assert(total.tp + total.fn > 0 && total.tn + total.fp > 0);
    assert.equal(total.fp + total.fn, 0, "Unexpected route alerts or missed failures on generated cases");
  }
} finally {
  rmSync(dir, { recursive: true, force: true });
}
