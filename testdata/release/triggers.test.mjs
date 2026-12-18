// The public project contributes enum members as data. This fixture checks
// strict reads at two specific paths, without executing any downloaded code.
import assert from "node:assert/strict";
import { once } from "node:events";
import { createHash } from "node:crypto";
import { appendFileSync, readFileSync } from "node:fs";
import { createServer } from "node:http";
import test from "node:test";

const accepted = JSON.parse(process.env.READER_ENUM);
const status = process.env.TRIGGER_STATUS;
const build = process.env.READER_BUILD;
const producer = process.env.PRODUCER_BUILD;
const now = "2025-01-01T10:00:00Z";
// Measure the fixture used in this run, independently of the signer.
const digest = createHash("sha256").update(readFileSync(new URL(import.meta.url))).digest("hex");
register(status, producer);
for (const serving of JSON.parse(process.env.SERVING_BUILDS || "[]")) {
  register("failing", serving, " served by " + serving);
}

function register(status, serving, suffix = "") {
  const trigger = {
    id: 1, kind: "asset_watcher", classpath: "example", created_date: now, queue: null, team_name: null,
    status, triggerer_hostname: null, consecutive_failures: 1, first_failed_at: now, last_failed_at: now,
    last_error: null, last_event_at: null, dag_id: null, task_instance: null, callback: null,
    asset_watchers: [{ asset_id: 17, asset_name: "sample", asset_uri: "s3://sample", scheduled_dag_ids: [], watcher_name: "watch" }],
    ...(status === "finished" && { finished_at: now }),
  };
  const asset = {
    id: 17, name: "sample", uri: "s3://sample", group: "demo", created_at: now, updated_at: now,
    scheduled_dags: [], producing_tasks: [], consuming_tasks: [], aliases: [],
    watchers: [{ name: "watch", trigger_id: 1, created_date: now, status }],
  };
  for (const [route, row, read] of [
    ["triggers", trigger, result => result.triggers[0].status],
    ["assets", asset, result => result.assets[0].watchers[0].status],
  ]) {
    test("reads " + route + " status " + status + " [" + build + "] from " + producer + suffix + " fixture=sha256:" + digest, async t => {
      const path = "/api/v2/" + route;
      const server = createServer((req, res) => {
        if (req.method !== "GET" || req.url !== path) return res.writeHead(404).end();
        res.writeHead(200, { "content-type": "application/json" });
        res.end(JSON.stringify({ [route]: [row], total_entries: 1 }));
      }).listen(0, "127.0.0.1");
      t.after(() => server.close());
      await once(server, "listening");
      const res = await fetch("http://127.0.0.1:" + server.address().port + path);
      assert.equal(res.status, 200);
      const body = await res.json();
      const decoded = read(body);
      assert.equal(decoded, status);
      const supported = accepted.includes(decoded);
      if (process.env.TESSERA_FIXTURE_LOG) {
        appendFileSync(process.env.TESSERA_FIXTURE_LOG, JSON.stringify({
          route, serving,
          http: res.status, decoded, supported, body,
        }) + "\n");
      }
      assert(supported, "Unsupported " + route + " status " + decoded);
    });
  }
}
