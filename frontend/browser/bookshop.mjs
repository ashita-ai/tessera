// Exercise the same self-contained file that readers can open offline.
import assert from "node:assert/strict";
import { chromium } from "playwright-core";

const browser = await chromium.launch({ channel: "chrome" });
try {
  for (const width of [1440, 390, 320]) {
    const page = await browser.newPage({ viewport: { width, height: 850 }, offline: true });
    page.setDefaultTimeout(5000);
    const errors = [];
    page.on("pageerror", err => errors.push(err.message));
    page.on("request", req => { if (!req.url().startsWith("file:")) errors.push(req.url()); });
    await page.goto(new URL("../../docs/bookshop.html", import.meta.url).href);
    const text = id => page.locator("#" + id).textContent();
    const noOverflow = async () =>
      assert.ok(await page.evaluate(() => document.documentElement.scrollWidth <= innerWidth), "Overflow at " + width);
    const data = JSON.parse(await text("captures"));
    const next = page.locator("#next");
    const freeze = page.getByRole("switch");
    for (const name of ["original", "rename", "source", "array", "optional", "both"]) {
      const capture = data[name];
      assert.equal(await page.locator('.step[aria-pressed="true"]').getAttribute("data-case"), name);
      assert.deepEqual(JSON.parse(await text("payload")), capture.book);
      assert.equal(await text("bookTitle"), capture.storefront);
      assert.equal(await text("gate"), capture.preflight.gate === "pass" ? "Gate passes" : "Gate blocks");
      assert.equal(await text("control"), "GET /authors · unchanged");
      assert.equal(JSON.parse(await text("watchRaw")).target.signal, capture.watch.target.signal);
      assert.ok((await text("commands")).includes("--example " + name));
      assert.equal((await text("specSource")).includes("−"), name === "rename");
      assert.equal((await text("goSource")).includes("−"), name === "source" || name === "array" || name === "optional" || name === "rename");
      const empty = page.getByRole("checkbox", { name: "Use an empty title" });
      assert.equal(await empty.isVisible(), name === "optional");
      if (name === "array") {
        assert.equal(await text("bookTitle"), "TypeError");
        assert.match(await text("clientMessage"), /is an array/);
        assert.match(await text("evidenceContext"), /GO_RESPONSE_TYPE_CHANGED/);
        const [writer, caller] = JSON.parse(await text("raw")).preflight.findings[0].evidence;
        assert.deepEqual([writer.base_type, writer.target_type], ["string", "array"]);
        assert.equal(caller.possible_read.field, "title");
      }
      if (name === "optional") {
        await empty.check();
        assert.deepEqual(JSON.parse(await text("payload")), capture.empty.book);
        assert.equal(await text("bookTitle"), "TypeError");
        assert.ok((await text("commands")).includes("--empty"));
        assert.match(await text("evidenceContext"), /GO_RESPONSE_KEY_MADE_OPTIONAL/);
        await empty.uncheck();
        assert.equal(await text("bookTitle"), "THE GLASS SEA");
      }
      await noOverflow();
      await freeze.check();
      assert.equal(await text("gate"), capture.freeze.gate === "pass" ? "Freeze passes" : "Freeze blocks");
      assert.equal(await text("bookTitle"), capture.storefront);
      await freeze.uncheck();
      await next.click();
    }
    for (const reader of ["old", "new", "fallback"]) {
      await page.locator('input[name="reader"][value="' + reader + '"]').check();
      for (const server of ["original", "rename", "both"]) {
        const expected = data.rollout[server][reader];
        assert.equal(await text("test-" + server), expected === "THE GLASS SEA" ? "Pass" : expected);
      }
      assert.equal(await page.locator("#reader-first").isVisible(), reader === "new");
      if (reader === "new") {
        assert.equal(await text("test-original"), "TypeError");
        assert.equal(await text("reader-rule"), "GO_RESPONSE_READER_FIRST");
        assert.match(await text("reader-evidence"), /client.ts:4.*main.go:20.*TypeError/);
        assert.match(await text("reader-commands"), /--example reader[\s\S]*--base/);
      }
      await noOverflow();
    }
    assert.equal(await text("score"), "3 of 3 responses render correctly");
    for (const [edit, expected, gate, current, rollback] of [
      ["rename", 2, "Block", "TypeError", "Pass"],
      ["source", 1, "Block", "TypeError", "Pass"],
      ["both", 0, "Pass", "Pass", "Pass"],
      ["reader", 1, "Pass", "Pass", "TypeError"],
    ]) {
      await page.locator('input[name="edit"][value="' + edit + '"]').check();
      const plan = JSON.parse(await text("repairRaw"));
      assert.equal(plan.total_findings, expected);
      assert.equal(await text("repairGate"), gate);
      assert.equal(await text("repairClient"), current);
      assert.equal(await text("repairRollback"), rollback);
      if (edit === "source") assert.match(await text("repairDelta"), /1 resolved · 1 remaining/);
      if (edit === "reader") assert.equal(plan.tasks[0].rule, "GO_RESPONSE_READER_FIRST");
      await noOverflow();
    }
    await page.getByRole("button", { name: /Change code only/ }).click();
    for (const summary of await page.locator("summary").all()) await summary.click();
    await noOverflow();
    assert.equal(await page.locator("details[open]").count(), 4);
    await page.getByRole("button", { name: "Reset" }).click();
    assert.equal(await text("score"), "2 of 3 responses render correctly");
    assert.equal(await text("repairCount"), "2 findings");
    assert.equal(await text("bookTitle"), "THE GLASS SEA");
    assert.equal(await page.locator("details[open]").count(), 0);
    await page.goto(new URL("../../docs/bookshop.html?case=array", import.meta.url).href);
    assert.match(await text("evidenceContext"), /GO_RESPONSE_TYPE_CHANGED/);
    await page.goto(new URL("../../docs/bookshop.html?case=constructor", import.meta.url).href);
    assert.equal(await text("bookTitle"), "THE GLASS SEA");
    assert.deepEqual(errors, []);
    await page.close();
    console.log("Verified offline bookshop walkthrough and rollout test at " + width + "px.");
  }
} finally {
  await browser.close();
}
