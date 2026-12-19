// Exercise the embedded app against isolated in-memory reviews. Run from the
// project root after building the UI and binary with make all.
import assert from "node:assert/strict";
import { spawn } from "node:child_process";
import { once } from "node:events";
import { resolve } from "node:path";
import { createInterface } from "node:readline";
import { chromium } from "playwright-core";

async function confirmPublication(browser, width) {
  const child = spawn(resolve(process.env.TESSERA_BIN || "bin/tessera"), ["demo", "--addr", "127.0.0.1:0"], {
    timeout: 120000, stdio: ["ignore", "pipe", "inherit"],
  });
  const closed = once(child, "close");
  let page;
  try {
    const lines = createInterface({ input: child.stdout });
    const [line] = await Promise.race([
      once(lines, "line"),
      closed.then(() => { throw new Error("Demo did not start"); }),
    ]);
    const [, url] = line.match(/^Open (http:\/\/127\.0\.0\.1:\d+\/)\s/) ?? [];
    assert(url);
    const api = async (path, body) => {
      const response = await fetch(url + "api/v1/" + path, {
        signal: AbortSignal.timeout(15000),
        ...(body && { method: "POST", body: JSON.stringify(body), headers: { "Content-Type": "application/json" } }),
      });
      assert.equal(response.status, 200, path);
      return response.json();
    };
    const [draft] = (await api("changesets?status=pending")).changesets;
    const path = "changesets/" + draft.id;
    const consumer = draft.affected_services[0].service_id;
    page = await browser.newPage({ viewport: { width, height: 820 } });
    page.setDefaultTimeout(20000);
    const errors = [];
    page.on("pageerror", e => errors.push(e.message));
    const button = name => page.getByRole("button", { name, exact: true });
    const fits = async () => assert(await page.evaluate(() =>
      document.documentElement.scrollWidth <= innerWidth &&
      [...document.querySelectorAll('[role="dialog"]')].every(d => d.scrollWidth <= d.clientWidth + 1)),
    "Unexpected horizontal scroll at " + width);
    await page.goto(url + path);
    const makeReady = async () => {
      await button("Ready").click();
      await button("Review publication").waitFor();
      await fits();
      const pending = await api(path);
      assert.equal(pending.changeset.status, "pending");
      assert.equal(pending.acknowledgments[0].response, "ready");
      assert.equal(pending.next_action.kind, "finalize");
      assert.equal(await button("Approve").count(), 0);
      await button("Review publication").click();
      await page.getByRole("dialog").getByText(/billing-svc/).waitFor();
      await fits();
      return pending;
    };
    const first = await makeReady();
    const block = () => api(path + "/acknowledge", {
      response: "blocked", consumer_service_id: consumer,
      expected_acknowledgment_id: first.acknowledgments[0].id,
    });
    if (width === 390) {
      // A reviewer can change a response while the confirmation is open.
      // Focus refresh must not update what the producer agreed to publish.
      await block();
      await page.evaluate(() => document.dispatchEvent(new Event("visibilitychange")));
      await page.getByRole("dialog").getByText(/This review changed/).waitFor();
      assert(await button("Confirm publication").isDisabled());
      await button("Cancel").click();
    } else {
      // Change the response after the click but before the write reaches the server.
      await page.route("**/finalize", async route => {
        await block();
        await route.continue();
      }, { times: 1 });
      const result = page.waitForResponse(r => r.url().endsWith("/finalize"));
      await button("Confirm publication").click();
      assert.equal((await result).status(), 409);
    }
    await page.getByText("Saved response · blocked", { exact: true }).waitFor();
    assert.equal((await api(path)).changeset.status, "pending");
    await button("I’ve reviewed the response").click();
    const second = await makeReady();
    assert.notEqual(first.next_action.finalization_token, second.next_action.finalization_token);
    await button("Confirm publication").click();
    const show = page.getByRole("button", { name: /Release evidence.*Publication/ });
    await show.click();
    await page.getByRole("heading", { name: /Producer confirmed publication/ }).waitFor();
    await fits();
    const receipt = (await api(path + "/release")).document;
    assert.equal(receipt.finalization_token, second.next_action.finalization_token);
    assert.equal(receipt.obligations[0].response, "ready");
    assert.equal(receipt.obligations[0].satisfied, true);
    assert.deepEqual(errors, []);
    console.log("Verified readiness, withdrawal, confirmation and receipt at " + width + "px");
  } finally {
    await page?.close();
    child.kill("SIGINT");
    await closed;
  }
}

const browser = await chromium.launch({ channel: "chrome" });
try {
  for (const width of [1440, 390, 320]) await confirmPublication(browser, width);
} finally {
  await browser.close();
}
