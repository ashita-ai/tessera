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
    // Publish a compatible edit after the breaking review was opened.
    const raw = baseline.raw_spec.replace("1.0.0", "1.0.1") + "\nx-release: stable\n";
    await api("services/" + old.service_id + "/publish", { interfaces: [{
      interface_name: change.interface_name, protocol: change.protocol, raw_spec: raw, preserve_guarantees: true,
    }] });

    browser = await chromium.launch({ channel: "chrome" });
    const page = await browser.newPage({ viewport: { width: 390, height: 844 } });
    page.setDefaultTimeout(15000);
    const errors = [];
    page.on("pageerror", error => errors.push(error.message));
    await page.goto(url + "changesets/" + old.id);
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
    const acknowledged = page.waitForResponse(r => r.url().endsWith("/acknowledge") && r.request().method() === "POST");
    await button("Approve").first().click();
    assert.equal((await acknowledged).status(), 200);
    assert.equal((await pending()).length, 0);
    assert.equal((await active()).raw_spec, next.changes[0].raw_spec);
    assert.deepEqual(errors, []);
    console.log("Resolved an overlapping edit, replaced the pending review and approved it on mobile");
  } finally {
    child.kill();
    await browser?.close();
    await closed;
  }
}
