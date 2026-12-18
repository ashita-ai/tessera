// Loopback only. Each replay uses a new private temporary directory.
import assert from "node:assert/strict";
import { spawn, spawnSync } from "node:child_process";
import { once } from "node:events";
import { writeFileSync } from "node:fs";
import { join } from "node:path";
import { createInterface } from "node:readline";

export function releaseFixture(binary, temp) {
  const env = { HOME: temp, TMPDIR: temp, PATH: process.env.PATH };
  const save = (name, data) => writeFileSync(join(temp, name), data, { mode: 0o600 });
  const keys = {};
  const services = {};
  let base;
  async function serve(bootstrap, action) {
    const child = spawn(binary, ["serve", "--db", "sqlite://" + join(temp, "demo.db"),
      "--addr", "127.0.0.1:0", "--otlp-grpc", "off"], {
      stdio: ["ignore", "pipe", "inherit"], env: { ...env, AUTH_DISABLED: String(bootstrap) },
      cwd: temp, timeout: 180000,
    });
    const closed = once(child, "close");
    try {
      const lines = createInterface({ input: child.stdout });
      const [line] = await Promise.race([
        once(lines, "line"),
        closed.then(() => { throw Error("Demo server did not start"); }),
      ]);
      const [, url] = line.match(/^Open (http:\/\/127\.0\.0\.1:\d+\/)\s/) ?? [];
      assert(url);
      base = url;
      return await action();
    } finally {
      child.kill("SIGINT");
      await closed;
    }
  }

  async function request(role, path, body, status = 200) {
    const api = path === "mcp" || path === "v1/traces" ? path : "api/v1/" + path;
    const response = await fetch(base + api, {
      method: body ? "POST" : "GET",
      signal: AbortSignal.timeout(10000), redirect: "error",
      headers: { "Content-Type": "application/json", ...(role && { "X-API-Key": keys[role] }) },
      body: body && JSON.stringify(body),
    });
    assert.equal(response.status, status, path + " returned " + response.status);
    return response.json();
  }

  async function mcp(role, name, args) {
    const { result } = await request(role, "mcp", { jsonrpc: "2.0", id: 1, method: "tools/call",
      params: { name: "tessera_" + name, arguments: args } });
    assert(!result.isError, "Unexpected tool error from " + name);
    assert.deepEqual(result.structuredContent, JSON.parse(result.content[0].text));
    return result.structuredContent;
  }

  function cli(role, args, status = 0, file, format = "json", cwd = temp) {
    const run = spawnSync(binary, [...args, "-f", format], {
      cwd, encoding: "utf8", timeout: 15000, maxBuffer: 8 << 20,
      env: { ...env, TESSERA_URL: role ? base : "http://127.0.0.1:1", TESSERA_API_KEY: keys[role] ?? "" },
    });
    if (run.error) throw run.error;
    assert.equal(run.status, status, args.slice(0, 2).join(" ") + " returned " + run.status + " " + run.stderr);
    if (file) save(file, run.stdout);
    return JSON.parse(run.stdout || run.stderr);
  }

  async function team(name, bootstrap = false) {
    const auth = bootstrap ? null : "admin";
    const { id } = await request(auth, "teams", { name }, 201);
    keys[name] = (await request(auth, "api-keys", { name: "demo", team_id: id, scopes: [bootstrap ? "admin" : "write"] }, 201)).token;
    assert(keys[name]);
    if (!bootstrap) {
      services[name] = (await request(name, "services", { name, owner_team_id: id, otel_service_name: name }, 201)).id;
    }
  }

  async function run(action) {
    await serve(true, () => team("admin", true));
    return serve(false, action);
  }
  return { env, save, services, request, cli, mcp, team, run,
    connection: role => ({ url: base, env: { ...env, TESSERA_API_KEY: keys[role] } }) };
}
