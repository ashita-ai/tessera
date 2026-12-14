// Check the UI embedded in the actual download. Each viewport has its own
// fresh session, so a cached graph cannot make the first render pass.
import assert from "node:assert/strict";
import { chromium } from "playwright-core";

export async function checkExplore(url, sendCall, checkReview) {
  const browser = await chromium.launch({ channel: "chrome" });
  const errors = [];
  try {
    const pages = await Promise.all([1440, 390].map(async (width) => {
      const page = await browser.newPage({ viewport: { width, height: 900 } });
      page.setDefaultTimeout(20000);
      page.on("pageerror", (error) => errors.push(error.message));
      page.on("response", (response) => {
        if (response.status() >= 400) errors.push(response.status() + " " + response.url());
      });
      await page.goto(url);
      const report = page.getByRole("button", { name: "View scan report" });
      await report.click();
      const dialog = page.getByRole("dialog", { name: "Initial scan report" });
      await dialog.getByRole("button", { name: "Nodes (2)" }).click();
      await dialog.getByLabel("Search scan results").fill("catalog");
      await dialog.getByRole("button", { name: "Nodes (1)" }).waitFor();
      // Escape in the search field clears the filter before dismissing
      // the dialog. Keep focus in the field so a second Escape closes it.
      await page.keyboard.press("Escape");
      await dialog.getByRole("button", { name: "Nodes (2)" }).waitFor();
      const search = dialog.getByLabel("Search scan results");
      await search.and(page.locator(":focus")).waitFor();
      assert.equal(await search.inputValue(), "");
      await page.keyboard.press("Escape");
      await dialog.waitFor({ state: "hidden" });
      await report.and(page.locator(":focus")).waitFor();
      await page.getByText("Connect local traces", { exact: true }).click();
      await page.getByText("0 server requests · 0 calls between nodes").waitFor();
      return page;
    }));

    await sendCall();
    if (checkReview) await checkReview(pages[1]);
    for (const page of pages) {
      await page.getByText("1 server request · 1 call between nodes").waitFor();
      await page.getByRole("link", { name: /Server Requests\s+1/i }).waitFor();
      if (checkReview) {
        await page.getByRole("link", { name: /Follow app → catalog/ }).click();
        const filter = page.getByRole("searchbox", { name: /Search dependencies and consumers/ });
        await filter.waitFor();
        assert.equal(await filter.inputValue(), "GET /books/{id}");
        await page.getByText("Call site · services/app/client.ts:1").waitFor();
        await page.getByRole("button", { name: "Clear search" }).click();
        assert.equal(await filter.inputValue(), "");
        await filter.and(page.locator(":focus")).waitFor();
        await page.getByRole("link", { name: "Find operation GET /books/{id} on catalog" }).first().click();
        const callers = page.getByRole("region", { name: "Operation callers" });
        await callers.getByText("services/app/client.ts:1", { exact: true }).waitFor();
        await page.getByText("services/catalog/routes.ts:1", { exact: true }).first().waitFor();
        await callers.getByRole("link", { name: "Inspect static dependency from app to catalog" }).click();
        await page.getByText("Showing the selected dependency.").waitFor();
        await page.getByText("Call site · services/app/client.ts:1").waitFor();
        assert.equal(await page.getByText("Operation unknown", { exact: true }).count(), 0);
        await page.getByRole("button", { name: "Show all links" }).click();
        await filter.waitFor();
      }
      assert.equal(await page.evaluate(() => document.documentElement.scrollWidth - innerWidth), 0);
      console.log("Explore report, search and live traffic passed at", page.viewportSize().width, "px");
    }
    assert.deepEqual(errors, []);
  } finally {
    await browser.close();
  }
}
