// Called by scripts/release-demo.mjs while the signed publication is current.
import assert from "node:assert/strict";
import { chromium } from "playwright-core";

export async function checkReaderEvidence({ url, env }, review, oldReader, newReader) {
  const browser = await chromium.launch({ channel: "chrome" });
  try {
    for (const width of [1440, 390, 320]) {
      const page = await browser.newPage({ viewport: { width, height: 850 } });
      page.setDefaultTimeout(6000);
      const errors = [];
      page.on("pageerror", e => errors.push(e.message));
      await page.goto(url + "changesets/" + review);
      await page.getByLabel("Team API key").fill(env.TESSERA_API_KEY);
      await page.locator("button[type=submit]").click();
      const section = page.getByRole("region", { name: "Release evidence" });
      await section.getByRole("button", { name: /Inspect decision/ }).click();
      await section.getByText(/Signed check ·/).click();
      await section.getByText(newReader, { exact: true }).waitFor();
      await section.getByText("Compare deployed commits").click();
      // Go offline before any local inventory is provided.
      await page.context().setOffline(true);
      page.on("request", r => {
        if ([r.url(), r.postData() ?? ""].some(s => s.includes(oldReader))) errors.push("sent input");
      });
      const input = section.getByRole("textbox", { name: /commits, one per line/ });
      await input.fill(newReader.slice(0, 8));
      await section.getByText(/full lowercase Git hashes/).waitFor();
      await input.fill([oldReader, newReader].join("\n"));
      await section.getByText(/Missing from at least one/).waitFor();
      await section.getByText(oldReader, { exact: true }).waitFor();
      assert.ok(await page.evaluate(() => document.documentElement.scrollWidth <= innerWidth));
      await input.fill(newReader);
      await section.getByText(/Every signed check lists/).waitFor();
      assert.equal(await section.getByText(oldReader, { exact: true }).count(), 0);
      assert.deepEqual(errors, []);
      await page.close();
      console.log("Compared deployed commits against a signed publication at " + width + "px.");
    }
  } finally {
    await browser.close();
  }
}
