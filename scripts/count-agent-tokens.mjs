// Optional experiment. Install the pinned dependencies in a temporary
// directory as described in docs/contributing.md. Read JSONL on stdin.
import assert from "node:assert/strict";
import { createInterface } from "node:readline";
import { getEncoding } from "js-tiktoken";
import { parse, stringify } from "yaml";
import { decode, encode } from "@toon-format/toon";

const encodings = ["o200k_base", "cl100k_base"].map(name => [name, getEncoding(name)]);
const totals = new Map();
for await (const line of createInterface({ input: process.stdin })) {
  const { tool, raw } = JSON.parse(line);
  const value = JSON.parse(raw);
  const yaml = stringify(value, { lineWidth: 0 });
  const toon = encode(value);
  assert.deepStrictEqual(parse(yaml), value);
  assert.deepStrictEqual(decode(toon), value);
  for (const [name, tokenizer] of encodings) {
    const count = text => tokenizer.encode(text, [], []).length;
    const counts = { json: count(raw), yaml: count(yaml), toon: count(toon) };
    for (const group of [tool, "all"]) {
      const key = name + "/" + group;
      if (!totals.has(key)) totals.set(key, { encoding: name, tool: group, calls: 0, json: 0, yaml: 0, toon: 0, toonWins: 0 });
      const row = totals.get(key);
      row.calls++;
      for (const [format, n] of Object.entries(counts)) row[format] += n;
      if (counts.toon < counts.json) row.toonWins++;
    }
  }
}
assert(totals.size > 0, "Expected output from check-agent-projects.mjs --jsonl");
console.table([...totals.values()]);
