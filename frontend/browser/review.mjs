import assert from "node:assert/strict";
import { execFileSync } from "node:child_process";
import { mkdirSync, rmSync, writeFileSync } from "node:fs";
import { join } from "node:path";

// A developer deletes the contract and its caller together. The running
// map still gets live traffic while the review reads the base commit.
export function prepareReview(cwd) {
  const git = (...args) => execFileSync("git", [
    "-c", "user.name=Test", "-c", "user.email=test@example.invalid",
    "-c", "commit.gpgsign=false", "-c", "core.hooksPath=.disabled", ...args,
  ], { cwd, timeout: 15000 });
  const handler = join(cwd, "services/catalog/routes.ts");
  const restore = () => {
    mkdirSync(join(cwd, "services/app"), { recursive: true });
    mkdirSync(join(cwd, "services/catalog"), { recursive: true });
    writeFileSync(join(cwd, "services/app/client.ts"), "fetch('/books/42')\n");
    writeFileSync(handler, "router.get('/books/:id', read)\nrouter.get('/ready', ready)\n");
    writeFileSync(join(cwd, "services/catalog/deploy.yaml"), `apiVersion: apps/v1
kind: Deployment
metadata: {name: catalog, namespace: shop}
spec:
  template:
    spec:
      containers:
      - name: server
        readinessProbe:
          httpGet: {path: /ready, port: 8080}
`);
    writeFileSync(join(cwd, "services/catalog/openapi.yaml"), `openapi: 3.0.3
info: {title: Catalog, version: "1.0.0"}
paths:
  /books/{id}:
    get: {}
`);
  };
  git("init", "-q", "-b", "fixture");
  restore();
  git("add", "compose.yaml", "services");
  git("commit", "-qm", "baseline");
  return async page => {
    rmSync(join(cwd, "services"), { recursive: true });
    const open = page.getByRole("button", { name: "Review changes", exact: true });
    await open.click();
    const dialog = page.getByRole("dialog", { name: "Review changes" });
    await dialog.getByText(/services\/app\/client\.ts:1/).first().waitFor();
    assert.match(await dialog.innerText(), /GET \/books\/\{id\}/);
    assert.equal(await dialog.evaluate(el => el.scrollWidth - el.clientWidth), 0);
    restore();
    await dialog.getByRole("button", { name: "Check again" }).click();
    await dialog.getByText(/No tracked contract changes/).first().waitFor();
    assert.doesNotMatch(await dialog.innerText(), /client\.ts:1/);
    // The contract can stay the same while the source registration goes away.
    writeFileSync(handler, "");
    await dialog.getByRole("button", { name: "Check HTTP routes" }).click();
    await dialog.getByRole("heading", { name: /2 possible route removals/ }).waitFor();
    assert.equal(await dialog.getByText(/2 possible route removals/).count(), 1);
    assert.match(await dialog.innerText(), /No tracked contract changes/);
    assert.match(await dialog.innerText(), /routes\.ts:1/);
    assert.match(await dialog.innerText(), /client\.ts:1/);
    assert.match(await dialog.innerText(), /readinessProbe · shop\/Deployment\/catalog · services\/catalog\/deploy\.yaml:10/);
    restore();
    await dialog.getByRole("button", { name: "Check again" }).click();
    await dialog.getByText(/No missing HTTP route registrations/).waitFor();
    await page.keyboard.press("Escape");
    await open.and(page.locator(":focus")).waitFor();
    assert.equal(git("status", "--porcelain").toString(), "");
    console.log("Reviewed a deleted contract, found its original caller and checked the restored files");
  };
}
