// Read Git blobs at exact revisions. No checkout or project build.
import assert from "node:assert/strict";
import { execFileSync, spawn } from "node:child_process";
import { once } from "node:events";
import { resolve } from "node:path";
import { createInterface } from "node:readline";

const samples = process.env.TESSERA_AGENT_SAMPLES_DIR;
const env = { ...process.env, GIT_TERMINAL_PROMPT: "0", GIT_OPTIONAL_LOCKS: "0", GIT_LFS_SKIP_SMUDGE: "1" };
for (const key of Object.keys(env)) {
  if (/^GIT_(DIR|WORK_TREE|COMMON_DIR|INDEX_FILE|OBJECT_DIRECTORY|ALTERNATE_OBJECT_DIRECTORIES|CONFIG_COUNT)$/.test(key)) delete env[key];
}

function gitAt(dir) {
  return (...args) => execFileSync("git", ["-c", "core.hooksPath=/dev/null", "-C", dir, ...args],
    { env, encoding: "utf8", maxBuffer: 8 << 20 });
}

export function publicProject(binary, work, repo, head, observe = () => {}) {
  console.error("Checking", repo, head);
  const dir = resolve(samples || work, repo.split("/")[1]);
  const git = gitAt(dir);
  if (!samples) {
    execFileSync("git", ["init", "-q", dir], { env });
    git("fetch", "-q", "--no-tags", "--depth=2", "https://github.com/" + repo + ".git", head);
  }
  return localProject(binary, dir, head, observe);
}

export function localProject(binary, dir, head, observe = () => {}) {
  const git = gitAt(dir);
  const base = git("rev-parse", head + "^1").trim();
  async function local(check, connection) {
    const args = ["mcp", "--local", dir, "--base", base, "--head", head];
    if (connection) args.push("--server", connection.url);
    const child = spawn(binary, args,
      { env: connection?.env ?? env, stdio: ["pipe", "pipe", "inherit"] });
    const closed = once(child, "close");
    const reader = createInterface({ input: child.stdout })[Symbol.asyncIterator]();
    const timeout = setTimeout(() => child.kill(), 900_000);
    let id = 0;
    const send = msg => child.stdin.write(JSON.stringify({ jsonrpc: "2.0", ...msg }) + "\n");
    async function request(method, params) {
      send({ method, params, id: ++id });
      const line = await reader.next();
      assert(!line.done, "Server closed during " + method);
      const response = JSON.parse(line.value);
      assert.equal(response.id, id);
      assert(!response.error, "RPC failed during " + method);
      return response.result;
    }
    async function call(tool, args = {}) {
      const answer = await request("tools/call", { name: "tessera_" + tool, arguments: args });
      assert(!answer.isError, tool + " failed");
      const raw = answer.content[0].text;
      assert.deepEqual(JSON.parse(raw), answer.structuredContent);
      observe(tool, raw);
      return answer.structuredContent;
    }
    try {
      await request("initialize", { protocolVersion: "2025-11-25", capabilities: {}, clientInfo: { name: "replay", version: "1" } });
      send({ method: "notifications/initialized" });
      const first = await call("preflight", { expected_base: base });
      assert.equal(first.base_commit, base);
      assert.equal(first.head_commit, head);
      const line = (location, rev = head) => {
        const [file, number] = location.split(":");
        assert(rev === head || rev === base);
        assert.match(file, /^[A-Za-z0-9._/-]+$/);
        return git("show", rev + ":" + file).split("\n")[Number(number) - 1];
      };
      const impact = location => {
        const [file, number] = location.split(":");
        return call("impact", { file, line: Number(number), limit: 20 });
      };
      await check({ first, call, line, impact, base, head });
    } finally {
      child.stdin.end();
      const [code] = await closed;
      clearTimeout(timeout);
      assert.equal(code, 0);
    }
  }
  return { base, head, git, local, dir };
}
