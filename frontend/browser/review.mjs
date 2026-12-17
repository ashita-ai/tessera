import assert from "node:assert/strict";
import { execFileSync } from "node:child_process";
import { mkdirSync, rmSync, writeFileSync } from "node:fs";
import { join } from "node:path";
import { chromium } from "playwright-core";

function fixtureGit(cwd) {
  return (...args) => execFileSync("git", [
    "-c", "user.name=Test", "-c", "user.email=test@example.invalid",
    "-c", "commit.gpgsign=false", "-c", "core.hooksPath=.disabled", ...args,
  ], { cwd, timeout: 15000, encoding: "utf8" }).trim();
}

// A developer deletes the contract and its caller together. The running
// map still gets live traffic while the review reads the base commit.
export function prepareReview(cwd) {
  const git = fixtureGit(cwd);
  const handler = join(cwd, "services/catalog/routes.ts");
  const codec = join(cwd, "services/catalog/codec.go");
  const writeCodec = key => writeFileSync(codec, `package catalog
type Label struct { Value string \`json:"${key}"\` }
func (v Label) MarshalJSON() ([]byte, error) { return encode(v.Value, "${key}") }
`);
  const restore = () => {
    mkdirSync(join(cwd, "services/app"), { recursive: true });
    mkdirSync(join(cwd, "services/catalog"), { recursive: true });
    writeFileSync(join(cwd, "services/app/client.ts"), `export async function book() { const r = await fetch('/books/42');
  return r.json();
}
`);
    writeFileSync(join(cwd, "services/app/Refresh.vue"), `<script setup>
import { book } from "./client";
await book();
</script>
`);
    writeFileSync(join(cwd, "services/app/page.ts"), `import { book } from "./client";
async function render() {
  const data = await book();
  const title = data.title;
  return show(title, data.author);
}
`);
    writeCodec("value");
    writeFileSync(handler, "router.get('/books/:id', read)\nrouter.get('/ready', ready)\nfunction read(req, res) { return res.json({}) }\n");
    writeFileSync(join(cwd, "services/catalog/deploy.yaml"), `apiVersion: apps/v1
kind: Deployment
metadata: {name: catalog, namespace: shop}
spec:
  template:
    spec:
      containers:
      - name: server
        readinessProbe:
          httpGet: {path: /ready, port: 8080}
`);
    writeFileSync(join(cwd, "services/catalog/openapi.yaml"), `openapi: 3.0.3
info: {title: Catalog, version: "1.0.0"}
paths:
  /books/{id}:
    get: {}
  /progress:
    get:
      responses:
        '200':
          description: Current progress
          content:
            application/json:
              schema:
                type: object
                properties:
                  status: {type: string}
                additionalProperties: true
`);
    writeFileSync(join(cwd, "services/catalog/main.py"), `from fastapi import FastAPI
app = FastAPI()
@app.get("/progress")
def progress():
    result = {}
    result["percent"] = 50
    result["status"] = "running"
    return result
`);
  };
  git("init", "-q", "-b", "fixture");
  restore();
  git("add", "compose.yaml", "services");
  git("commit", "-qm", "baseline");
  return async page => {
    rmSync(join(cwd, "services"), { recursive: true });
    const open = page.getByRole("button", { name: "Review changes", exact: true });
    await page.evaluate(() => Object.defineProperty(navigator, "clipboard", { configurable: true,
      value: { writeText: async (text) => { window.copiedBrief = text; } } }));
    await open.click();
    const dialog = page.getByRole("dialog", { name: "Review changes" });
    await dialog.getByText(/services\/app\/client\.ts:1/).first().waitFor();
    assert.match(await dialog.innerText(), /GET \/books\/\{id\}/);
    assert.equal(await dialog.evaluate(el => el.scrollWidth - el.clientWidth), 0);
    const focus = dialog.getByRole("region", { name: "Review brief" });
    await focus.getByText(/HTTP routes are unchecked/).waitFor();
    const copy = focus.getByRole("button", { name: "Copy brief for agent" });
    await copy.click();
    const confirmation = page.getByText("Review brief copied", { exact: true });
    await confirmation.waitFor();
    await copy.click();
    await confirmation.waitFor();
    assert.equal(await confirmation.count(), 1);
    const brief = JSON.parse(await page.evaluate(() => window.copiedBrief));
    assert.equal(brief.status, "breaking");
    assert.equal(brief.gate, "fail");
    assert.equal(brief.coverage.route_check, "not_requested");
    assert.equal(brief.findings[0].evidence[0].consumer, "app");
    assert.equal(brief.findings[0].evidence[0].call, "services/app/client.ts:1");
    restore();
    writeCodec("label");
    await dialog.getByRole("button", { name: "Check again" }).click();
    await dialog.getByText("MarshalJSON changed").waitFor();
    const gap = dialog.getByRole("region", { name: "Go JSON changes" });
    assert.match(await gap.innerText(), /Target · services\/catalog\/codec.go:3/);
    assert.match(await gap.innerText(), /value on Label.Value · Base services\/catalog\/codec.go:2/);
    assert.match(await gap.innerText(), /may still supply these keys/);
    assert.equal(await gap.evaluate(el => el.scrollWidth - el.clientWidth), 0);
    restore();
    await dialog.getByRole("button", { name: "Check again" }).click();
    await dialog.getByText(/No tracked contract changes/).first().waitFor();
    assert.doesNotMatch(await dialog.innerText(), /client\.ts:1/);
    // The contract can stay the same while the source registration goes away.
    writeFileSync(handler, "router.post('/search', read)\nfunction read(req, res) { return res.json({}) }\n");
    await dialog.getByRole("button", { name: "Check HTTP routes" }).click();
    await dialog.getByRole("heading", { name: /2 possible route removals/ }).waitFor();
    assert.doesNotMatch(await dialog.innerText(), /HTTP routes are unchecked/);
    assert.equal(await dialog.getByText(/2 possible route removals/).count(), 1);
    assert.match(await dialog.innerText(), /No tracked contract changes/);
    assert.match(await dialog.innerText(), /routes\.ts:1/);
    await dialog.getByText(/Possible move to/).first().waitFor();
    assert.match(await dialog.innerText(), /POST \/search/);
    assert.equal(await dialog.evaluate(el => el.scrollWidth - el.clientWidth), 0);
    assert.match(await dialog.innerText(), /client\.ts:1/);
    assert.match(await dialog.innerText(), /readinessProbe · shop\/Deployment\/catalog · services\/catalog\/deploy\.yaml:10/);
    restore();
    await dialog.getByRole("button", { name: "Check again" }).click();
    await dialog.getByText(/No missing HTTP route registrations/).waitFor();
    // An unrelated duplicate must block the comparison without hiding the
    // removed books operation. Restoring the file clears the advisory too.
    writeFileSync(join(cwd, "services/catalog/openapi.yaml"), `openapi: 3.0.3
info: {title: Catalog, version: "1.0.0"}
paths:
  /other:
    post: {}
  /duplicate:
    get: {}
  /duplicate:
    delete: {}
`);
    await dialog.getByRole("button", { name: "Check again" }).click();
    const partial = dialog.getByRole("heading", { name: "Possible changes outside the duplicate paths" });
    await partial.waitFor();
    await dialog.getByText("GET /books/{id}", { exact: true }).first().waitFor();
    assert.equal(await dialog.evaluate(el => el.scrollWidth - el.clientWidth), 0);
    writeFileSync(join(cwd, "services/catalog/openapi.yaml"), `openapi: 3.0.3
paths:
  /other:
    get:
      responses:
        "200":
          content:
            application/json:
              schema: {$ref: '#/components/schemas/Missing'}
`);
    await dialog.getByRole("button", { name: "Check again" }).click();
    await dialog.getByText(/Unresolved schema reference in the candidate on line 9/).waitFor();
    await partial.waitFor({ state: "hidden" });
    await dialog.getByRole("heading", { name: /Possible changes outside paths using this reference/ }).waitFor();
    assert.equal(await dialog.evaluate(el => el.scrollWidth - el.clientWidth), 0);
    restore();
    await dialog.getByRole("button", { name: "Check again" }).click();
    await dialog.getByText(/No tracked contract changes/).first().waitFor();
    await page.keyboard.press("Escape");
    await open.and(page.locator(":focus")).waitFor();
    assert.equal(git("status", "--porcelain"), "");
    console.log("Reviewed a deleted contract, found its original caller and checked the restored files");
  };
}

// Extend the disposable checkout from prepareReview. The selected base isn't
// the head's parent, and the selected head, checkout, index and disk all differ.
export function preparePinnedReview(cwd) {
  const git = fixtureGit(cwd);
  const reader = join(cwd, "services/catalog/read.go");
  function write(key, service) {
    writeFileSync(join(cwd, "compose.yaml"), `services:
  catalog: {image: catalog}
  ${service}: {image: worker}
`);
    writeFileSync(join(cwd, "services/catalog/item.go"), `package catalog
type Item struct {
${key === "currency_code" ? "  // ISO code\n" : ""}  Currency string \`json:"${key}"\`
}
`);
  }
  function save(key, service) {
    write(key, service);
    git("add", "compose.yaml", "services");
    git("commit", "-qm", service);
    return git("rev-parse", "HEAD");
  }
  writeFileSync(reader, `package catalog
import "encoding/json"
func read(data []byte) {
  var item Item
  json.Unmarshal(data, &item)
  print(item.Currency)
}
`);
  const base = save("currency", "base-only");
  rmSync(reader);
  const temporaryRoute = join(cwd, "services/catalog/legacy.ts");
  writeFileSync(temporaryRoute, "router.get('/legacy', read)\n");
  const parent = save("parent_key", "parent-only");
  rmSync(temporaryRoute);
  const head = save("currency_code", "release-only");
  save("tip_key", "tip-only");
  write("staged_key", "staged-only");
  git("add", "compose.yaml", "services");
  write("dirty_key", "dirty-only");
  const checkout = () => [git("rev-parse", "HEAD"), git("diff", "--cached"), git("diff"), git("status", "--porcelain")];
  const before = checkout();
  return {
    flags: ["--base", "HEAD~3", "--head", "HEAD~1"],
    async check(url) {
      const browser = await chromium.launch({ channel: "chrome" });
      try {
        const page = await browser.newPage({ viewport: { width: 320, height: 780 }, isMobile: true, hasTouch: true });
        page.setDefaultTimeout(15000);
        const errors = [];
        page.on("pageerror", error => errors.push(error.message));
        await page.goto(url);
        const summary = page.getByRole("region", { name: "Local preview" });
        await summary.getByText("Git snapshot", { exact: true }).waitFor();
        assert.match(await summary.innerText(), new RegExp(head.slice(0, 12)));
        assert.match(await summary.innerText(), new RegExp(base.slice(0, 12)));
        const graph = page.getByLabel(/^Dependency map/);
        await graph.getByRole("button", { name: /^release-only,/ }).waitFor();
        assert.equal(await graph.getByRole("button", { name: /^(base|parent|tip|staged|dirty)-only,/ }).count(), 0);
        assert.equal(await page.evaluate(() => document.documentElement.scrollWidth - innerWidth), 0);

        const open = summary.getByRole("button", { name: "Review changes" });
        const response = page.waitForResponse(url + "api/v1/explore/review");
        await open.click();
        const report = await (await response).json();
        assert.equal(report.base_commit, base);
        assert.equal(report.head_commit, head);
        assert.equal(report.brief.status, "needs_review");
        assert.equal(report.brief.gate, "pass");
        const dialog = page.getByRole("dialog", { name: "Review changes" });
        const wire = dialog.getByRole("region", { name: "Go JSON changes" });
        await wire.getByText("services/catalog/read.go:5", { exact: true }).waitFor();
        const text = await dialog.innerText();
        assert(text.includes(`Base ${base.slice(0, 12)} → Head ${head.slice(0, 12)}`));
        assert.doesNotMatch(text, /working tree|stage new files|no tracked contract changes|(?:parent|tip|staged|dirty)_key/i);
        assert.match(text, /"currency" → "currency_code"/);
        assert.match(text, /Base · services\/catalog\/item\.go:3/);
        assert.match(text, /Head · services\/catalog\/item\.go:4/);
        assert.match(text, /JSON decode · services\/catalog\/read\.go:5/);
        assert.match(text, /Field access · services\/catalog\/read\.go:6/);
        assert.equal(await dialog.evaluate(el => el.scrollWidth - el.clientWidth), 0);
        assert.equal(await wire.evaluate(el => el.scrollWidth - el.clientWidth), 0);
        assert.match(text, /Synthetic base payload/);
        assert.match(text, /"currency":"demo"/);
        await dialog.getByRole("button", { name: "Recent changes" }).click();
        const history = page.getByRole("dialog", { name: "Recent changes" });
        const list = history.getByRole("region", { name: "Recent changes" });
        await list.getByText(new RegExp(`${Number(git("rev-list", "--first-parent", "--count", head)) - 1} commits compared`)).waitFor();
        assert.doesNotMatch(await list.innerText(), /(?:tip|staged|dirty)_key/);
        const select = list.getByRole("button", { name: "Review " + parent.slice(0, 12) });
        await select.click();
        await wire.getByText("services/catalog/read.go:5", { exact: true }).waitFor();
        assert.match(await dialog.innerText(), /"currency" → "parent_key"/);
        assert.match(await dialog.innerText(), /map still shows/);
        const rerun = page.waitForResponse(url + "api/v1/explore/review?history=" + parent + "&routes=true");
        await dialog.getByRole("button", { name: "Check HTTP routes" }).click();
        const detail = await (await rerun).json();
        assert.equal(detail.head_commit, parent);
        assert.equal(detail.route_scan.commit, base);
        await dialog.getByRole("button", { name: "Back to history" }).click();
        await select.and(page.locator(":focus")).waitFor();
        assert.equal(await history.evaluate(el => el.scrollWidth - el.clientWidth), 0);
        await history.getByRole("button", { name: "Back to original review" }).click();
        await wire.getByText("services/catalog/read.go:5", { exact: true }).waitFor();
        assert.match(await dialog.innerText(), /"currency" → "currency_code"/);
        await page.keyboard.press("Escape");
        await open.and(page.locator(":focus")).waitFor();
        // A clean checkout can go straight to history without first running
        // an unrelated comparison of the working tree.
        const direct = summary.getByRole("button", { name: "Recent changes" });
        await direct.click();
        await list.waitFor();
        await list.getByText(/1 missing registration/).waitFor();
        const full = page.waitForResponse(url + "api/v1/explore/review?history=" + head + "&routes=true");
        await list.getByRole("button", { name: "Review " + head.slice(0, 12) }).click();
        const selected = await (await full).json();
        assert.equal(selected.base_commit, parent);
        assert.equal(selected.brief.coverage.missing_registrations, 1);
        assert.equal(selected.brief.gate, "pass");
        await dialog.getByRole("button", { name: "Back to history" }).click();
        await history.getByRole("button", { name: "Review selected range" }).click();
        await wire.getByText("services/catalog/read.go:5", { exact: true }).waitFor();
        await page.keyboard.press("Escape");
        await direct.and(page.locator(":focus")).waitFor();
        assert.deepEqual(errors, []);
        assert.deepEqual(checkout(), before);
        console.log("Compared pinned Go JSON changes with base references at 320 px and preserved the dirty checkout");
      } finally {
        await browser.close();
      }
    },
  };
}
