// Run against a disposable seeded server from the packaged download.
import assert from "node:assert/strict";
import { spawn } from "node:child_process";
import { once } from "node:events";
import { createInterface } from "node:readline";
import { chromium } from "playwright-core";

export async function checkRebase(binary, cwd) {
  const child = spawn(binary, ["demo", "--addr", "127.0.0.1:0"], {
    cwd, stdio: ["ignore", "pipe", "inherit"], timeout: 90000,
  });
  const closed = once(child, "close");
  let browser;
  try {
    const lines = createInterface({ input: child.stdout });
    const [line] = await Promise.race([
      once(lines, "line"),
      closed.then(() => { throw new Error("Demo exited before printing its URL"); }),
    ]);
    const [, url] = line.match(/^Open (http:\/\/127\.0\.0\.1:\d+\/)\s/) ?? [];
    assert(url, "Expected a loopback demo");
    async function api(path, body) {
      const response = await fetch(url + "api/v1/" + path, {
        signal: AbortSignal.timeout(15000),
        ...(body && { method: "POST", body: JSON.stringify(body), headers: { "Content-Type": "application/json" } }),
      });
      assert.equal(response.status, body ? 201 : 200, path);
      return response.json();
    }
    const pending = async () => (await api("changesets?status=pending")).changesets ?? [];
    const [old] = await pending();
    const [change] = old.changes;
    const active = async () => (await api("interfaces/" + change.interface_id + "/contracts")).contracts[0];
    const baseline = await active();
    browser = await chromium.launch({ channel: "chrome" });
    const page = await browser.newPage({ viewport: { width: 390, height: 844 } });
    page.setDefaultTimeout(15000);
    const errors = [];
    page.on("pageerror", error => errors.push(error.message));
    await page.goto(url);
    const focus = page.getByRole("region", { name: "Pending review" });
    await focus.getByRole("heading", { name: /currency/ }).waitFor();
    assert.match(await focus.innerText(), /billing-svc · Payments/);
    assert.match(await focus.innerText(), /Test with a response that omits the field/);
    // Publish a compatible edit after the breaking review was opened.
    const raw = baseline.raw_spec.replace("1.0.0", "1.0.1") + "\nx-release: stable\n";
    await api("services/" + old.service_id + "/publish", { interfaces: [{
      interface_name: change.interface_name, protocol: change.protocol, raw_spec: raw, preserve_guarantees: true,
    }] });

    await page.reload();
    await focus.getByRole("heading", { name: /active contract/ }).waitFor();
    assert.doesNotMatch(await focus.innerText(), /billing-svc|Payments/);
    assert.match(await focus.innerText(), /Verify first/);
    await focus.getByRole("link", { name: "Review impact" }).click();
    await page.waitForURL(url + "changesets/" + old.id);
    const button = name => page.getByRole("button", { name, exact: true });
    await button("Preview rebase").click();
    const dialog = page.getByRole("dialog");
    await dialog.getByText("/info/version", { exact: true }).waitFor();
    const preview = button("Preview merged result");
    assert(await preview.isDisabled());
    await dialog.getByRole("radio", { name: /Use proposed/ }).check();
    await preview.click();
    await button("View merged specification").click();
    assert.match(await dialog.innerText(), /x-release: stable/);
    assert.equal(await dialog.evaluate(el => el.scrollWidth - el.clientWidth), 0);
    assert.equal((await pending())[0].id, old.id);
    await button("Replace review").click();
    await page.waitForURL(u => u.pathname.startsWith("/changesets/") && !u.pathname.endsWith(old.id));
    const [next] = await pending();
    assert.equal(page.url(), url + "changesets/" + next.id);
    assert.match(next.changes[0].raw_spec, /x-release: stable/);
    assert.match(next.changes[0].raw_spec, /2\.0\.0/);
    assert.equal((await active()).raw_spec, raw);
    await page.getByRole("link", { name: "Open previous review" }).click();
    await page.waitForURL(url + "changesets/" + old.id);
    const replacement = page.getByRole("link", { name: "Open replacement review" });
    await replacement.waitFor();
    assert.equal(await button("Approve").count(), 0);
    await replacement.click();
    await page.waitForURL(url + "changesets/" + next.id);
    // Let a second reviewer block the migration after the mobile approval
    // leaves the browser but before it reaches the actual server.
    const response = () => page.waitForResponse(r => r.url().endsWith("/acknowledge") && r.request().method() === "POST");
    const notes = page.getByRole("textbox", { name: /^Notes for / }).first();
    await notes.fill("Client updated");
    const consumer = await notes.getAttribute("aria-label");
    const name = consumer.slice("Notes for ".length);
    const link = page.getByRole("link", { name, exact: true }).first();
    await link.click();
    await page.getByRole("heading", { name, exact: true }).first().waitFor();
    await page.goBack();
    await notes.waitFor();
    assert.equal(await notes.inputValue(), "Client updated");
    let blocked;
    await page.route("**/acknowledge", async route => {
      const post = route.request();
      const input = post.postDataJSON();
      const other = await fetch(post.url(), {
        method: "POST", headers: { "Content-Type": "application/json" },
        body: JSON.stringify({ ...input, response: "blocked", notes: "Another caller still needs this field", actor: "other-reviewer" }),
        signal: AbortSignal.timeout(10000),
      });
      blocked = await other.json();
      await route.continue();
    }, { times: 1 });
    const stale = response();
    const approve = button("Approve").first();
    await approve.click();
    const rejected = await stale;
    assert.equal(rejected.status(), 409);
    assert.equal((await rejected.json()).code, "ACKNOWLEDGMENT_STALE");
    assert.equal(rejected.request().postDataJSON().expected_acknowledgment_id, "none");
    const keep = button("Keep my draft");
    await keep.waitFor();
    assert(await approve.isDisabled());
    assert.equal(await notes.inputValue(), "Client updated");
    await page.getByText("Another caller still needs this field", { exact: true }).first().waitFor();
    assert.equal((await active()).raw_spec, raw);
    await keep.click();
    await button("Discard draft").click();
    assert(await button("Block").first().isDisabled());
    assert.equal((await pending())[0].id, next.id);
    await notes.fill("Verified both clients");
    const acknowledged = response();
    await approve.click();
    const saved = await acknowledged;
    assert.equal(saved.status(), 200);
    assert(blocked.acknowledgment_id);
    assert.equal(saved.request().postDataJSON().expected_acknowledgment_id, blocked.acknowledgment_id);
    assert.notEqual((await saved.json()).acknowledgment_id, blocked.acknowledgment_id);
    assert.equal((await pending()).length, 0);
    assert.equal((await active()).raw_spec, next.changes[0].raw_spec);
    await page.getByText("Saved response · approved", { exact: true }).waitFor();
    assert.equal(await button("Approve").count(), 0);
    assert.equal(await page.getByRole("link", { name: "Open previous review" }).getAttribute("href"),
      "/changesets/" + old.id);
    console.log("Rebased the review, rejected a stale approval and preserved the mobile draft through reconciliation");
    await checkStaleDraft(page, url, api);
    assert.deepEqual(errors, []);
  } finally {
    child.kill();
    await browser?.close();
    await closed;
  }
}

// Two publishers change latency. The browser editor cannot see the other
// publisher's retention setting, but must preserve it when resolving latency.
async function checkStaleDraft(page, url, api) {
  const service = await api("services", { name: "catalog-drafts" });
  const path = "services/" + service.id;
  const publish = (latency, days) => api(path + "/publish", { interfaces: [{
    interface_name: "public", protocol: "graphql", raw_spec: "type Query { price: Int }",
    guarantees: { latency_p99_ms: latency, custom: { retention_days: days } },
  }] });
  const active = async () => (await api(path)).interfaces[0].active_contract;
  await publish(150, 30);
  await page.goto(url + path);
  await page.getByRole("button", { name: "Publish Contract", exact: true }).click();
  const dialog = page.getByRole("dialog");
  const button = name => dialog.getByRole("button", { name, exact: true });
  await dialog.getByLabel("P99 latency (ms)").fill("100");
  await button("Dry-Run Check").click();
  await button("Publish Contract").waitFor();
  await publish(125, 60);
  const latest = await active();
  await button("Publish Contract").click();
  await button("Recheck latest").click();
  const apply = button("Apply choices and recheck");
  await apply.waitFor();
  assert(await apply.isDisabled());
  await dialog.getByRole("radio", { name: /Use my draft.*100/ }).check();
  await apply.click();
  await button("Publish Contract").waitFor();
  assert.equal((await active()).id, latest.id);
  assert.equal(await dialog.evaluate(el => el.scrollWidth - el.clientWidth), 0);
  await button("Publish Contract").click();
  await dialog.waitFor({ state: "hidden" });
  assert.deepEqual((await active()).guarantees, { latency_p99_ms: 100, custom: { retention_days: 60 } });
  console.log("Resolved an overlapping latency change and kept a concurrent custom guarantee");

  // A checked status must disappear with its revision. Switching versions
  // once left both decisions in the DOM, including the old success state.
  await page.reload();
  await page.getByRole("button", { name: "Version History & Spec" }).click();
  const evidence = dialog.getByRole("region", { name: "Release evidence" });
  const inspect = async (message) => {
    await evidence.getByRole("button", { name: /Inspect decision/ }).click();
    await evidence.getByRole("button", { name: "Check current status" }).click();
    await evidence.getByText(message, { exact: false }).waitFor();
    assert.equal(await evidence.count(), 1);
  };
  await inspect("No holds found");
  await dialog.getByRole("button", { name: "v" + latest.version }).click();
  await inspect("A newer contract is active");
  assert.doesNotMatch(await evidence.innerText(), /No holds found/);
  assert.equal(await dialog.evaluate(el => el.scrollWidth - el.clientWidth), 0);
  console.log("Rechecked the current publication and caught a superseded contract in history");
}
