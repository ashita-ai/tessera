// Exercise the same links that an agent passes to a human owner. Run after
// make all. Only the isolated in-memory demo receives writes.
import assert from "node:assert/strict";
import { spawn } from "node:child_process";
import { once } from "node:events";
import { resolve } from "node:path";
import { createInterface } from "node:readline";
import { chromium } from "playwright-core";

async function review(browser, width) {
  const child = spawn(resolve(process.env.TESSERA_BIN || "bin/tessera"), ["demo", "--addr", "127.0.0.1:0"], {
    timeout: 120000, stdio: ["ignore", "pipe", "inherit"],
  });
  const closed = once(child, "close");
  let page;
  try {
    const [line] = await Promise.race([
      once(createInterface({ input: child.stdout }), "line"),
      closed.then(() => { throw Error("Demo did not start"); }),
    ]);
    const [, url] = line.match(/^Open (http:\/\/127\.0\.0\.1:\d+\/)\s/) ?? [];
    assert(url);
    const api = async (path, body, status = 200) => {
      const r = await fetch(url + "api/v1/" + path, {
        signal: AbortSignal.timeout(15000),
        ...(body && { method: "POST", body: JSON.stringify(body), headers: { "Content-Type": "application/json" } }),
      });
      assert.equal(r.status, status, path);
      return r.json();
    };
    const [draft] = (await api("changesets?status=pending")).changesets;
    const path = "changesets/" + draft.id;
    const billing = draft.affected_services.find(s => s.blocking).service_id;
    const second = (await api("services")).services.find(s => s.name === "checkout-svc").id;
    const assignment = await api(path + "/consumers/" + billing);
    const link = assignment.next_action.path;
    assert.equal(link, "/" + path + "?consumer_id=" + billing);
    page = await browser.newPage({ viewport: { width, height: 820 } });
    page.setDefaultTimeout(25000);
    const errors = [], requests = [];
    page.on("pageerror", e => errors.push(e.message));
    page.on("request", r => requests.push(new URL(r.url()).pathname));
    const button = name => page.getByRole("button", { name, exact: true });
    const check = async () => {
      assert.equal(await page.getByRole("button", { name: /withdraw|force publish|review publication/i }).count(), 0);
      assert(await page.evaluate(() => document.documentElement.scrollWidth <= innerWidth), "overflow at " + width);
    };
    await page.goto(url + "services/" + billing);
    const serviceLink = page.getByRole("link", { name: /Review impact from/ }).first();
    assert.equal(await serviceLink.getAttribute("href"), link);
    await serviceLink.click();
    await button("Ready").waitFor();
    await check();
    assert(!requests.includes("/api/v1/" + path));
    const notes = page.getByRole("textbox", { name: "Notes for billing-svc" });
    await notes.fill("billing reviewed");
    // A teammate blocks in the interval between reading and writing.
    await api(path + "/acknowledge", { consumer_service_id: billing, response: "blocked", notes: "hold for currency", expected_acknowledgment_id: "none" });
    await button("Ready").click();
    await button("Keep my draft").waitFor();
    assert.equal(await notes.inputValue(), "billing reviewed");
    await page.getByText("hold for currency", { exact: true }).waitFor();
    await button("Keep my draft").click();
    await button("Ready").click();
    await page.getByText("Saved response · ready", { exact: true }).waitFor();
    assert.equal((await api(path)).changeset.status, "pending");
    assert.equal(await button("Approve").count(), 0);
    await check();

    await page.goto(url + path + "?consumer_id=" + second);
    await page.getByText(/no assignment/).waitFor();
    assert.equal(await button("Block").count(), 0);
    await api("dependencies", {
      consumer_service_id: second, producer_service_id: draft.service_id, operation_key: "GET /orders/legacy-export",
    }, 201);
    await page.goto(new URL(link, url).href);
    await page.getByText(/proposal or its impact changed/).waitFor();
    assert.equal(await button("Ready").count(), 0);
    const replacement = (await api(path + "/refresh", { actor: "producer" }, 201)).changeset;
    await page.reload();
    await page.getByRole("link", { name: /replacement/ }).click();
    await button("Ready").waitFor();
    assert.equal(new URL(page.url()).searchParams.get("consumer_id"), billing);
    assert.equal(await notes.inputValue(), "");
    assert.equal(await button("Ready").count(), 1);
    await notes.fill("another draft");
    // Exercise a client-side switch between assignments for the same change.
    const switchTo = async id => page.evaluate(consumer => {
      history.pushState(null, "", "?consumer_id=" + consumer);
      dispatchEvent(new PopStateEvent("popstate"));
    }, id);
    await switchTo(second);
    const secondNotes = page.getByRole("textbox", { name: "Notes for checkout-svc" });
    await secondNotes.waitFor();
    assert.equal(await secondNotes.inputValue(), "");
    await button("Block").click();
    await page.getByText("Saved response · blocked", { exact: true }).waitFor();
    await switchTo(billing);
    await notes.waitFor();
    assert.equal(await notes.inputValue(), "another draft");
    const details = await api("changesets/" + replacement.id);
    assert.deepEqual(details.acknowledgments.map(a => a.consumer_service_id), [second]);
    await check();
    await page.goto(url + path + "?consumer_id=" + billing + "&consumer_id=" + second);
    await page.getByText(/one consumer ID/).waitFor();
    assert.equal(await button("Block").count(), 0);
    assert.deepEqual(errors, []);
    console.log("Verified consumer assignment, stale response, replacement and draft isolation at " + width + "px");
  } finally {
    child.kill("SIGINT");
    await page?.close();
    await closed;
  }
}

const browser = await chromium.launch({ channel: "chrome" });
try {
  for (const width of [1440, 390, 320]) await review(browser, width);
} finally {
  await browser.close();
}
