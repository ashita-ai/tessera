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

        // Cross the API map in both directions in the packaged UI. Run the
        // two lookups sequentially since local reviews share a session lock.
        await page.goto(new URL("?view=api", url).href);
        await page.getByRole("link", { name: "services/catalog/routes.ts:1", exact: true }).click();
        const trace = page.getByRole("region", { name: "Trace code" });
        await trace.getByRole("heading", { name: "GET /books/{id}" }).waitFor();
        await trace.getByRole("link", { name: "services/app/client.ts:1" }).click();
        const input = trace.getByRole("textbox", { name: "Project file or file:line" });
        await trace.getByRole("link", { name: "Method 5" }).waitFor();
        await input.and(page.locator('input[value="services/app/client.ts:1"]')).waitFor();
        await trace.getByRole("link", { name: "services/app/Refresh.vue:3" }).click();
        await input.and(page.locator('input[value="services/app/Refresh.vue:3"]')).waitFor();
        await trace.getByText(/Field usage at these calls is unknown/).waitFor();
        await trace.getByRole("heading", { name: "GET /books/{id}" }).waitFor();
        await trace.getByText(/Possible read of title/).waitFor();
        await trace.getByRole("link", { name: "services/app/page.ts:3" }).waitFor();
        await trace.getByText(/More possible reads/).click();
        await trace.getByRole("link", { name: "Line 5", exact: true }).click();
        await trace.getByText(/Line 5 · 1 operation/).waitFor();
        await trace.getByText(/Possible read of author/).first().waitFor();
        await trace.getByRole("link", { name: "services/app/client.ts:1" }).click();
        await input.and(page.locator('input[value="services/app/client.ts:1"]')).waitFor();
        // Reviewing repository edits from a trace must preserve the location
        // and restore keyboard focus without reopening the map.
        const review = page.getByRole("button", { name: "Review changes", exact: true });
        const traced = page.url();
        await review.click();
        const comparison = page.getByRole("dialog", { name: "Review changes" });
        await comparison.getByText(/No tracked contract changes/).first().waitFor();
        await page.keyboard.press("Escape");
        await review.and(page.locator(":focus")).waitFor();
        assert.equal(page.url(), traced);
        assert.equal(await input.inputValue(), "services/app/client.ts:1");
        await trace.getByRole("link", { name: "Method 5" }).click();
        await trace.getByRole("heading", { name: "GET /books/{id}" }).waitFor();
        await input.and(page.locator('input[value="services/catalog/openapi.yaml:5"]')).waitFor();
        await input.fill("services/catalog/openapi.yaml:2");
        await trace.getByRole("button", { name: "Trace impact" }).click();
        await trace.getByText(/No direct operation/).waitFor();
        assert.equal(await trace.getByRole("article").count(), 0);

        const field = trace.getByRole("region", { name: "Response field check" });
        const submit = trace.getByRole("button", { name: "Trace impact" });
        await input.fill("services/catalog/main.py:6");
        await submit.click();
        await field.getByText(/percent is missing from the documented response fields/).waitFor();
        assert.match(await field.innerText(), /allows extra keys/);
        await input.fill("services/catalog/main.py:7");
        await submit.click();
        await field.getByText(/status is named in a success response/).waitFor();
        assert.doesNotMatch(await field.innerText(), /percent/);
        await input.fill("services/catalog/main.py:8");
        await submit.click();
        await trace.getByText(/Line 8 · 1 operation/).waitFor();
        assert.equal(await field.count(), 0);
      }
      assert.equal(await page.evaluate(() => document.documentElement.scrollWidth - innerWidth), 0);
      console.log("Explore report, search and live traffic passed at", page.viewportSize().width, "px");
    }
    assert.deepEqual(errors, []);
  } finally {
    await browser.close();
  }
}
