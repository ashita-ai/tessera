// Open an aggregate snapshot from a disposable stdio client, offline.
import assert from "node:assert/strict";
import { execFileSync } from "node:child_process";
import { mkdtempSync, rmSync, writeFileSync } from "node:fs";
import { tmpdir } from "node:os";
import { join, resolve } from "node:path";
import { pathToFileURL } from "node:url";
import { chromium } from "playwright-core";

const home = mkdtempSync(join(tmpdir(), "tessera-usage-"));
const cli = (args, input) => execFileSync(resolve(process.env.TESSERA_BIN || "bin/tessera"), args, {
  cwd: home, encoding: "utf8", input,
  env: { PATH: process.env.PATH, SystemRoot: process.env.SystemRoot, HOME: home, USERPROFILE: home, APPDATA: home, XDG_CONFIG_HOME: home },
});

let browser;
try {
  const file = join(home, "report.html");
  const input = Array.from({ length: 13 }, (_, i) => JSON.stringify({
    jsonrpc: "2.0", id: i + 1, method: "tools/call",
    params: { name: "tessera_service_map", arguments: {} },
  })).join("\n") + "\n";
  const calls = cli(["mcp", "--db", "sqlite://:memory:", "--record-usage"], input);
  const report = JSON.parse(cli(["usage", "--recent", "1", "-f", "json"]));
  assert.equal(report.total.calls, 13);
  assert.equal(report.total.errors, 0);
  const id = report.recent[0].id;
  assert(calls.includes(id));
  cli(["usage", "rate", id, "useful"]);
  const html = cli(["usage", "-f", "html"]);
  assert(!html.includes(id));
  writeFileSync(file, html);
  browser = await chromium.launch({ channel: "chrome" });
  for (const width of [1440, 768, 390, 320]) {
    const page = await browser.newPage({ viewport: { width, height: 850 }, offline: true });
    const errors = [];
    page.setDefaultTimeout(5000);
    page.on("pageerror", e => errors.push(e.message));
    page.on("request", r => { if (r.url() !== pathToFileURL(file).href) errors.push(r.url()); });
    await page.goto(pathToFileURL(file).href);
    assert.equal(await page.locator("section:visible summary b").textContent(), "service_map");
    for (const group of ["client", "scope", "day", "tool"]) {
      await page.locator('label[for="' + group + '"]').click();
      const row = page.locator("section." + group + " summary");
      await row.click();
      assert.equal(await page.locator("section:visible").count(), 1);
      assert.match(await page.locator("section:visible details").innerText(), /useful\s+1/);
      assert(await row.locator(".progress-label").evaluate(el => {
        const range = document.createRange();
        range.selectNodeContents(el.firstChild);
        return range.getClientRects().length === 1 && el.firstChild.textContent === "13";
      }));
      assert(await page.evaluate(() => document.documentElement.scrollWidth <= innerWidth));
    }
    assert.deepEqual(errors, []);
    await page.close();
  }
  console.log("Verified aggregate usage exports, group selectors, ratings and count widths offline.");
} finally {
  await browser?.close();
  rmSync(home, { recursive: true, force: true });
}
