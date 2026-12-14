import assert from "node:assert/strict";
import test from "node:test";
import { contractDraft, toSubmission } from "../src/lib/contractDraft.ts";
import { editProtoFile, parseProtoBundle } from "../src/lib/protoBundle.ts";

const root = "shipping/v1/service.proto";
const bundle = {
  tessera_protobuf: 1,
  root,
  source: 'syntax = "proto3";\nimport "common/types.proto";\n// <Ship> & deliver\n',
  imports: {
    "common/labels.proto": 'syntax = "proto3";\nmessage Label { string name = 1; }\n',
    "common/types.proto": 'syntax = "proto3";\r\nimport "common/labels.proto";\r\nmessage Order { Label label = 1; }\r\n',
  },
};
const raw = JSON.stringify(bundle).replace("<Ship> &", String.raw`\u003cShip\u003e \u0026`);

test("reads the gRPC root, transitive imports and original line endings", () => {
  assert.deepEqual(parseProtoBundle(raw), bundle);
});

test("editing an imported file preserves root and siblings in a dry run or publish submission", () => {
  const draft = contractDraft({ protocol: "grpc", name: "shipping", active_contract: { raw_spec: raw } });
  const original = parseProtoBundle(draft.spec);
  const path = "common/labels.proto";
  const edited = original.imports[path] + "// updated ✓\n";
  draft.spec = editProtoFile(original, path, edited);
  assert.deepEqual(parseProtoBundle(toSubmission(draft).raw_spec), {
    ...bundle, imports: { ...bundle.imports, [path]: edited },
  });
  assert.deepEqual(original, bundle);
  assert.equal(editProtoFile(parseProtoBundle(draft.spec), path, original.imports[path]), raw);
});

test("root edits preserve the bundle and escape text like the Go encoder", () => {
  const edited = editProtoFile(bundle, root, "// <a>&b\u2028\u2029");
  assert(edited.includes(String.raw`\u003ca\u003e\u0026b\u2028\u2029`));
  assert.deepEqual(parseProtoBundle(edited).imports, bundle.imports);
  assert.throws(() => editProtoFile(bundle, "unknown.proto", "text"), /Unknown/);
});

test("single file specs and unrecognized envelopes fall back to verbatim text", () => {
  for (const spec of [
    bundle.source, "", "{", "null", JSON.stringify({ openapi: "3.1.0" }),
    ...[
      { tessera_protobuf: 2 }, { imports: {} }, { imports: [] },
      { imports: { "broken.proto": 23 } }, { imports: { [root.toUpperCase().replace(".PROTO", ".proto")]: "shadow" } },
      { root: null }, { source: null }, { extra: "unsupported" },
    ].map((changes) => JSON.stringify({ ...bundle, ...changes })),
  ]) assert.equal(parseProtoBundle(spec), null);
});
