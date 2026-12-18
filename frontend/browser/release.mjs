// Check the self-contained page independently of the server-side replay.
import assert from "node:assert/strict";
import { chromium } from "playwright-core";

const browser = await chromium.launch({ channel: "chrome" });
try {
  for (const width of [1440, 900, 768, 390, 320]) {
    const page = await browser.newPage({ viewport: { width, height: 850 }, offline: true });
    const errors = [];
    page.setDefaultTimeout(5000);
    page.on("pageerror", e => errors.push(e.message));
    page.on("request", req => { if (!req.url().startsWith("file:")) errors.push(req.url()); });
    await page.goto(new URL("../../docs/release.html", import.meta.url).href);
    const text = id => page.locator("#" + id).textContent();
    const noOverflow = async () =>
      assert.ok(await page.evaluate(() => document.documentElement.scrollWidth <= innerWidth), "Overflow at " + width);
    const data = JSON.parse(await text("capture"));
    assert.equal(await text("operation"), "GET /books/{id}");
    const steps = page.locator(".steps button");
    const pairs = page.locator(".matrix button");
    for (const [index, [verdict, evidence, outcome]] of [
      ["Pass", /safe_to_ship = true/, /1 observed call/],
      ["Hold", /affected = checkout/, /verify_signed_check/],
      ["Failed", /JUnit report contains a failed/, /Unknown book property format/],
      ["Approved", /unmet = 0/, /403/],
      ["Hold", /RELEASE_REJECTED/, /old Checkout commit/],
      ["Pass", /current = true/, /Compare policies/],
    ].entries()) {
      assert.equal(await steps.nth(index).getAttribute("aria-pressed"), "true");
      assert.equal(await text("verdict"), verdict);
      assert.match(await text("evidence"), evidence);
      assert.match(await text("outcome"), outcome);
      assert.match(await text("pair"), index < 3 || index === 4 ? /Old Checkout/ : /New Checkout/);
      await noOverflow();
      if (index === 4) {
        const readers = page.locator("#readers button");
        await page.locator("#next").click();
        assert.equal(await text("verdict"), "Pass");
        assert.match(await text("evidence"), /current = true/);
        await readers.first().click();
        assert.equal(await text("verdict"), "Hold");
        await readers.last().click();
        assert.equal(await text("verdict"), "Pass");
        assert.match(await text("pair"), /New Checkout/);
        await noOverflow();
      }
      await page.locator("#next").click();
    }
    assert.match(await text("evidence"), /verified = true[\s\S]*current = false/);
    assert.match(await text("outcome"), /new_consumer.*indexer/);
    assert.equal(await text("verdict"), "Hold");
    await noOverflow();
    await page.locator("#next").click();
    const decisions = page.locator("#decisions button");
    for (const [index, [verdict, evidence]] of [
      ["Hold", /outstanding = 1/],
      ["Pass", /current = true/],
      ["Hold", /ROLLOUT_REJECTED/],
    ].entries()) {
      assert.equal(await decisions.nth(index + 1).getAttribute("aria-pressed"), "true");
      assert.equal(await text("verdict"), verdict);
      assert.match(await text("evidence"), evidence);
      await noOverflow();
      await page.locator("#next").click();
    }
    assert.equal(await text("verdict"), "Pass");
    await steps.last().click();
    const policies = page.locator("#policies button");
    for (const [i, reason] of ["current = true", "CALLER_EVIDENCE_CHANGED", "CALLER_CONDITIONS_MISSING"].entries()) {
      await policies.nth(i).click();
      assert.equal(await policies.nth(i).getAttribute("aria-pressed"), "true");
      assert.equal(await text("verdict"), i ? "Hold" : "Pass");
      assert.ok((await text("evidence")).includes(reason));
      assert.match(await text("label"), /2 declared · 1 protected/);
      await noOverflow();
    }
    await page.locator("#next").click();
    await decisions.nth(2).click();
    assert.equal(await text("verdict"), "Pass");
    await decisions.last().click();
    assert.equal(await text("verdict"), "Hold");
    await decisions.first().click();
    assert.match(await text("heading"), /new consumer/);
    await steps.last().click();
    assert.match(await text("heading"), /second reader/);
    await policies.nth(1).click();
    assert.equal(await text("verdict"), "Hold");
    for (const [index, pair] of data.matrix.entries()) {
      const button = pairs.nth(index);
      await button.click();
      assert.equal(await button.textContent(), pair.passed ? "Pass" : "Fail");
      assert.equal(await button.getAttribute("aria-pressed"), "true");
      assert.equal(await text("status"), "HTTP 200");
      assert.deepEqual(JSON.parse(await text("payload")), pair.body);
      assert.equal(await text("decoded"), pair.error ?? JSON.stringify(pair.decoded));
      assert.equal(await text("verdict"), "Hold");
      await noOverflow();
    }
    for (const summary of await page.locator("summary").all()) await summary.click();
    assert.deepEqual(JSON.parse(await text("raw")), data);
    await noOverflow();
    assert.deepEqual(errors, []);
    await page.close();
    console.log("Verified release walkthrough and HTTP responses at " + width + "px.");
  }
} finally {
  await browser.close();
}
