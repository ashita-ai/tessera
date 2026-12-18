// Run from the checkout after installing the frontend dependencies.
// The walkthrough should work without the registry, Git or network access.
import assert from "node:assert/strict";
import { chromium } from "playwright-core";

const browser = await chromium.launch({ channel: "chrome" });
try {
  for (const width of [1440, 801, 390, 320]) {
    const page = await browser.newPage({ viewport: { width, height: 800 }, offline: true });
    const errors = [];
    page.on("pageerror", e => errors.push(e.message));
    page.on("request", req => { if (!req.url().startsWith("file:")) errors.push(req.url()); });
    await page.goto(new URL("../../docs/last-page.html", import.meta.url).href);
    const loc = selector => page.locator(selector);
    const text = id => loc("#" + id).textContent();
    async function fits() {
      assert.deepEqual(errors, []);
      assert(await page.evaluate(() => document.documentElement.scrollWidth <= innerWidth), "Overflow at " + width);
    }

    assert.equal(await text("totals"), "2 of 5 exported");
    assert.match(await text("body"), /"cursor": "2"/);
    assert.match(await text("expression"), /page.next → undefined/);
    await loc("#swap").click();
    assert.equal(await text("result"), "Complete");
    await loc("[value=fixed]").focus();
    await page.keyboard.press("ArrowLeft");
    assert.equal(await text("result"), "Partial");
    await loc("#comparison summary").click();
    const samples = JSON.parse(await text("capture")).samples;
    for (const [i, expected] of [5, 5, 2, 5, 4, 5, 2, 5].entries()) {
      const button = loc("#matrix button").nth(i);
      await button.click();
      assert.equal(await button.getAttribute("aria-current"), "true");
      const sample = samples[await button.getAttribute("data-reader")][await button.getAttribute("data-pattern")];
      assert.equal(await text("totals"), expected + " of 5 exported");
      assert.equal(await loc("#orders .absent").count(), 5 - expected);
      assert.equal(await loc("#pages button").count(), sample.pages.length);
      for (const [index, row] of sample.pages.entries()) {
        await loc("#pages button").nth(index).click();
        assert.equal(await text("request"), "GET " + row.path);
        assert.deepEqual(JSON.parse(await text("body")), row.body);
        assert.match(await text("explain"), new RegExp(row.build === "candidate" ? "new server" : "old server"));
        await fits();
      }
    }

    await loc('#export a[href="#review"]').click();
    await loc("#review").waitFor();
    for (const [state, evidence] of [
      ["Local pass", /contracts_compared = 0/],
      ["Review required", /signed_operation_change/],
      ["Blocked", /Old → new\s+101, 102, 103, 104/],
      ["Ready", /HTTP 403[\s\S]*pending/],
      ["Blocked", /old reader = 4[\s\S]*409/],
      ["Published", /signature = rejected[\s\S]*409[\s\S]*published/],
      ["Gate passed", /Changed digest = rejected[\s\S]*current = true/],
    ]) {
      assert.equal(await text("verdict"), state);
      assert.match(await text("output"), evidence);
      await fits();
      await loc("#next").click();
    }
    await loc("#verify").waitFor();
    assert.match(await text("gateReason"), /scope_removed/);
    for (const [name, count, decision, live] of [
      ["tested", "4 of 4", "Verified", "Current"],
      ["edited", "4 of 4", "Rejected", "Stopped"],
      ["worker", "4 of 8", "Rejected", "Stopped"],
      ["rebuild", "0 of 4", "Rejected", "Stopped"],
      ["terms", "4 of 4", "Verified", "Stopped"],
    ]) {
      await loc('input[name="trial"][value="' + name + '"] + span').click();
      assert.equal(await text("planStatus"), count);
      assert.equal(await text("verifyStatus"), decision);
      assert.equal(await text("gateStatus"), live);
      assert.equal(await text("trialOutcome"), name === "tested" ? "Checks passed" : "Hold deployment");
      assert.equal(await loc("#verify .tag.hold").count(), name === "tested" ? 0 : name === "terms" ? 2 : name === "edited" ? 3 : 4);
      await fits();
    }
    await page.keyboard.press("ArrowUp");
    assert.equal(await text("planStatus"), "0 of 4");
    await loc('#verify a[href="#run"]').click();
    await loc("#run").waitFor();
    assert.match(await text("run"), /node scripts\/last-page\.mjs --check/);
    assert.match(await text("run"), /node scripts\/last-page\.mjs --evidence/);
    await loc("#run summary").click();
    await fits();
    await page.goBack();
    await loc("#verify").waitFor();
    assert.equal(await text("planStatus"), "0 of 4");
    await page.goBack();
    await loc("#review").waitFor();
    if (width <= 800) await loc("#stepPicker").selectOption({ index: 4 });
    else await loc("#steps button").nth(4).click();
    assert.equal(await text("verdict"), "Blocked");
    await loc("#previous").click();
    assert.equal(await text("verdict"), "Ready");
    await fits();
    await page.close();
    console.log("Verified eight exports, release decisions, five trials and offline navigation at " + width + "px.");
  }
} finally {
  await browser.close();
}
