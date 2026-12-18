// Compare three rollout advisories with database behavior and returned IDs.
// The queries and data below are the only SQL used by either database.
import assert from "node:assert/strict";
import { execFileSync } from "node:child_process";
import { existsSync, mkdirSync, mkdtempSync, rmSync, writeFileSync } from "node:fs";
import { tmpdir } from "node:os";
import { join, resolve } from "node:path";
import { demoBinary, usage } from "./lib/demo.mjs";
import { localProject } from "./lib/public-project.mjs";

const flags = new Set(process.argv.slice(2));
usage(`node --experimental-sqlite scripts/migration-demo.mjs [--postgres] [--keep] [--json]
  --postgres  Use a disposable PostgreSQL cluster instead of in-memory SQLite.
              Put initdb, pg_ctl and psql on PATH and run as a non-root user.
  --keep      Keep the Git checkout for inspection after the run.
  --json      Print the review and observed rows as JSON.
Run make build first. See docs/guides/migrations.md.`,
  [...flags].every(flag => ["--postgres", "--keep", "--json"].includes(flag)));
const binary = demoBinary(true);
const seed = `CREATE TABLE parcels (id INTEGER PRIMARY KEY, state TEXT NOT NULL, express INTEGER NOT NULL);
INSERT INTO parcels (id, state, express) VALUES
  (41, 'waiting', 1), (42, 'shipped', 1), (43, 'held', 0), (44, 'waiting', 0);`;
const add = "ALTER TABLE parcels ADD COLUMN lane TEXT;";
const backfill = `UPDATE parcels SET
    lane = CASE WHEN express = 1 THEN 'rush' ELSE 'regular' END,
    state = CASE WHEN state = 'waiting' THEN 'queued' ELSE state END;`;
const original = "SELECT id, state FROM parcels ORDER BY id;";
const candidate = "SELECT id, state, lane FROM parcels ORDER BY id;";
const control = "SELECT id FROM parcels ORDER BY id;";
const positional = "INSERT INTO parcels VALUES (45, 'waiting', 0);";
const named = "INSERT INTO parcels (id, state, express) VALUES (46, 'waiting', 0);";

const work = mkdtempSync(resolve(tmpdir(), "tessera-parcels-"));
const env = { PATH: process.env.PATH, LC_ALL: "C", HOME: work, GIT_CONFIG_NOSYSTEM: "1" };
const run = (name, args, input) => execFileSync(name, args, {
  cwd: work, env, input, stdio: "pipe", timeout: 30000, encoding: "utf8",
}).trim();

async function review() {
  const git = (...args) => run("git", ["-c", "user.name=Exercise", "-c", "user.email=demo@example.org", ...args]);
  git("init", "-q", "-b", "main");
  mkdirSync(join(work, "readers"));
  mkdirSync(join(work, "migrations"));
  const query = "readers/queue.sql", migration = "migrations/lanes.sql";
  const save = (file, sql) => writeFileSync(join(work, file), sql + "\n");
  save("schema.sql", seed);
  save("readers/create.sql", positional);
  save(query, original + "\n" + control);
  git("add", ".");
  git("commit", "-qm", "List waiting parcels");
  save(migration, add + "\n" + backfill);
  save(query, candidate + "\n" + control);
  git("add", ".");
  git("commit", "-qm", "Assign delivery lanes");

  const project = localProject(binary, work, git("rev-parse", "HEAD"));
  let summary;
  await project.local(async ({ first, call }) => {
    assert.equal(first.gate, "pass");
    assert.equal(first.status, "needs_review");
    const rules = first.review.findings.map(f => f.rule).sort();
    assert.deepEqual(rules, ["SQL_BACKFILL_REWRITE", "SQL_NEW_COLUMN_USE", "SQL_POSITIONAL_INSERT"]);
    const repair = await call("repair");
    assert.equal(repair.tasks.length, 3);
    for (const task of repair.tasks) {
      assert.equal(task.rollout, "staged");
      assert.equal(task.caller, task.rule === "SQL_POSITIONAL_INSERT" ? "readers/create.sql:1" : query + ":1");
    }
    const preflight = await call("preflight", { locations: [
      { file: migration, line: 4 }, { file: migration, line: 1 }, { file: query, line: 2 },
    ] });
    assert.deepEqual(preflight.locations.map(l => l.matched_total), [1, 2, 0]);
    summary = { gate: first.gate, status: first.status, rules, rollout: repair.tasks[0].rollout };
  });
  return summary;
}

async function database() {
  if (!flags.has("--postgres")) {
    const { DatabaseSync } = await import("node:sqlite");
    const db = new DatabaseSync(":memory:");
    return {
      name: "SQLite",
      exec: sql => db.exec(sql),
      rows: sql => db.prepare(sql).all().map(row => Object.values(row).map(String)),
      close: () => db.close(),
    };
  }
  // Use a new, private directory and a Unix socket. Never read a DSN or
  // inherit PGHOST, PGSERVICE or user startup commands.
  const data = mkdtempSync(resolve(tmpdir(), "pg-"));
  const ctl = (...args) => run("pg_ctl", ["-D", data, "-w", ...args]);
  function close() {
    if (existsSync(join(data, "postmaster.pid"))) ctl("stop", "-m", "fast");
    rmSync(data, { recursive: true, force: true });
  }
  try {
    run("initdb", ["-D", data, "-A", "trust", "-U", "demo", "-E", "UTF8", "--locale=C"]);
    const psql = sql => run("psql", ["-X", "-h", data, "-U", "demo", "-d", "postgres", "-qAt",
      "-v", "ON_ERROR_STOP=1", "-v", "VERBOSITY=verbose"], sql);
    ctl("-o", "-c listen_addresses='' -c unix_socket_directories=.", "-l", join(data, "server.log"), "start");
    assert.equal(psql("SHOW listen_addresses;"), "");
    return {
      name: "PostgreSQL",
      exec: psql,
      rows: sql => psql(sql).split("\n").map(line => line.split("|")),
      close,
    };
  } catch (error) {
    close();
    console.error("Use a non-root account with initdb, pg_ctl, psql and a short temporary directory.");
    throw error;
  }
}

function verifyInsert(db, id, expanded) {
  const check = expanded ? ", lane IS NULL AS missing_lane" : "";
  const [row] = db.rows("SELECT state, express" + check + " FROM parcels WHERE id = " + id);
  assert.deepEqual(row.slice(0, 2), ["waiting", "0"]);
  if (expanded) assert(["1", "t"].includes(row[2]));
  db.exec("DELETE FROM parcels WHERE id = " + id);
}

function visible(rows, ...states) {
  return rows.filter(([, state]) => states.includes(state)).map(([id]) => id);
}

function exercise(db) {
  const rows = [];
  for (const [phase, sql] of [["Original", seed], ["Added column", add], ["Rewritten", backfill]]) {
    db.exec(sql);
    assert.deepEqual(db.rows(control).flat(), ["41", "42", "43", "44"]);
    const old = visible(db.rows(original), "waiting");
    assert.deepEqual(old, phase === "Rewritten" ? [] : ["41", "44"]);
    if (phase === "Original") {
      db.exec(positional);
      verifyInsert(db, 45, false);
      assert.throws(() => db.rows(candidate), /no such column: lane|42703:.*column "lane" does not exist/);
      rows.push({ phase, old, bridge: "missing column", next: "missing column" });
      continue;
    }
    if (phase === "Added column") {
      if (db.name === "SQLite") {
        assert.throws(() => db.exec(positional), /has 4 columns but 3 values were supplied/);
      } else {
        db.exec(positional);
        verifyInsert(db, 45, true);
      }
      db.exec(named);
      verifyInsert(db, 46, true);
    }
    const actual = db.rows(candidate);
    const bridge = visible(actual, "waiting", "queued");
    const next = visible(actual, "queued");
    assert.deepEqual(bridge, ["41", "44"]);
    assert.deepEqual(next, phase === "Rewritten" ? ["41", "44"] : []);
    if (phase === "Rewritten") {
      assert.deepEqual(actual, [
        ["41", "queued", "rush"], ["42", "shipped", "rush"],
        ["43", "held", "regular"], ["44", "queued", "regular"],
      ]);
    }
    rows.push({ phase, old, bridge, next });
  }
  // An old writer can race the backfill even after column names are explicit.
  db.exec(named);
  const late = db.rows(candidate);
  const bridge = visible(late, "waiting", "queued");
  const next = visible(late, "queued");
  assert.deepEqual(bridge, ["41", "44", "46"]);
  assert.deepEqual(next, ["41", "44"]);
  db.exec("UPDATE parcels SET lane = CASE WHEN express = 1 THEN 'rush' ELSE 'regular' END, " +
    "state = 'queued' WHERE state = 'waiting' AND lane IS NULL;");
  const repaired = db.rows(candidate);
  assert.deepEqual(repaired.at(-1), ["46", "queued", "regular"]);
  assert.deepEqual(visible(repaired, "queued"), bridge);
  return { rows, late_write: { bridge, next, after_catch_up: visible(repaired, "queued") } };
}

try {
  const result = await review();
  const db = await database();
  let observed;
  try {
    observed = exercise(db);
  } finally {
    db.close();
  }
  const insert = db.name === "SQLite" ? "rejected" : "accepted with NULL lane";
  if (flags.has("--json")) {
    console.log(JSON.stringify({ ...result, database: db.name, ...observed, positional_insert_after_add: insert }));
  } else {
    console.log("Review", result.gate, "·", result.status, "·", result.rollout, "rollout");
    console.log(result.rules.join(" + ") + "\n");
    console.log(db.name.padEnd(16) + "Original          Bridge            Final");
    const cell = ids => (Array.isArray(ids) ? "[" + ids.join(", ") + "]" : ids).padEnd(18);
    for (const row of observed.rows) console.log((row.phase.padEnd(16) + cell(row.old) + cell(row.bridge) + cell(row.next)).trimEnd());
    console.log("Control query returned all four IDs at every step.");
    console.log("After ADD COLUMN, the positional insert was " + insert + ".");
    console.log("The named insert worked and stored a NULL lane.");
    console.log("Late write 46 was visible to the bridge. The final reader saw it only after a catch-up update.");
  }
} finally {
  if (flags.has("--keep")) console.error("Kept Git example:", work);
  else rmSync(work, { recursive: true, force: true });
}
