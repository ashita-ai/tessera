interface ProtoBundle {
  tessera_protobuf: 1;
  root: string;
  source: string;
  imports: Record<string, string>;
}

// Only recognize the versioned envelope. Plain .proto files and unknown
// formats remain readable and can still be edited as their original text.
export function parseProtoBundle(spec: string): ProtoBundle | null {
  if (!spec?.trimStart().startsWith("{") || !spec.includes("tessera_protobuf")) return null;
  try {
    const value = JSON.parse(spec);
    if (value.tessera_protobuf !== 1 || Object.keys(value).length !== 4 ||
        typeof value.source !== "string" || typeof value.root !== "string" ||
        !value.root.endsWith(".proto") || !value.imports ||
        typeof value.imports !== "object" || Array.isArray(value.imports)) return null;

    const names = new Set([value.root.toLowerCase()]);
    for (const [path, source] of Object.entries(value.imports)) {
      const name = path.toLowerCase();
      if (!path.endsWith(".proto") || names.has(name) || typeof source !== "string") return null;
      names.add(name);
    }
    return names.size > 1 ? value : null;
  } catch {
    return null;
  }
}

export function editProtoFile(bundle: ProtoBundle, path: string, text: string): string {
  if (path !== bundle.root && !Object.hasOwn(bundle.imports, path)) {
    throw new Error("Unknown Protobuf file");
  }
  const updated = path === bundle.root
    ? { ...bundle, source: text }
    : { ...bundle, imports: { ...bundle.imports, [path]: text } };
  // Keep the Go encoder's escaping and existing key order so undoing an
  // edit to a published bundle restores its byte-for-byte original.
  return JSON.stringify(updated).replace(/[<>&\u2028\u2029]/g,
    (char) => "\\u" + char.charCodeAt(0).toString(16).padStart(4, "0"));
}
