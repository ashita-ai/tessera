import { useMemo, useRef, useState } from "react";
import type { Protocol } from "@/lib/api";
import { editProtoFile, parseProtoBundle } from "@/lib/protoBundle";
import { CopyIcon } from "@/components/shared/Icons";
import { useToast } from "@/components/shared/Toast";

interface Props {
  protocol: Protocol;
  spec: string;
  onEdit?: (spec: string) => void;
}

export function ContractSource({ protocol, spec, onEdit }: Props) {
  const toast = useToast();
  const source = useRef<HTMLPreElement>(null);
  const bundle = useMemo(() => protocol === "grpc" ? parseProtoBundle(spec) : null, [protocol, spec]);
  // null opens the root. An empty path selects the complete raw specification.
  const [selected, setSelected] = useState<string | null>(null);
  let path = "";
  let text = spec;
  if (bundle && selected !== "") {
    path = selected && Object.hasOwn(bundle.imports, selected) ? selected : bundle.root;
    text = path === bundle.root ? bundle.source : bundle.imports[path];
  }

  const copy = async () => {
    try {
      await navigator.clipboard.writeText(text);
      toast.success(!bundle ? "Specification copied" : path ? "Source file copied" : "Bundle JSON copied");
    } catch {
      if (source.current?.textContent === text) {
        source.current.focus();
        window.getSelection()?.selectAllChildren(source.current);
      }
      toast.error("Clipboard unavailable", "Copy the specification manually.");
    }
  };

  return (
    <div className="min-w-0 space-y-2">
      {!bundle && !onEdit && (
        <button type="button" onClick={copy} className="ml-auto flex items-center gap-1 py-1 text-xs text-accent hover:underline">
          <CopyIcon className="h-3 w-3" />
          Copy specification
        </button>
      )}
      {bundle && (
        <div className="space-y-1.5 text-xs text-t2">
          <div className="flex flex-wrap items-center justify-between gap-2">
            <span>{Object.keys(bundle.imports).length + 1} Protobuf files</span>
            <button type="button" onClick={copy} className="flex items-center gap-1 text-accent hover:underline">
              <CopyIcon className="h-3 w-3" />
              {path ? "Copy file" : "Copy bundle"}
            </button>
          </div>
          <select
            aria-label="Protobuf source file"
            value={path}
            onChange={(event) => setSelected(event.target.value)}
            className="block w-full min-w-0 rounded-md border border-line-strong bg-bg px-2 py-1.5 font-mono text-t1"
          >
            <option value={bundle.root}>Root · {bundle.root}</option>
            <optgroup label="Imports">
              {Object.keys(bundle.imports).sort().map((name) => (
                <option key={name} value={name}>{name}</option>
              ))}
            </optgroup>
            <option value="">Full bundle JSON</option>
          </select>
          {path.length > 32 && <p className="font-mono text-[11px] [overflow-wrap:anywhere]">{path}</p>}
          {onEdit && (
            <p>{path ? "Edits stay in this file. Checks and publication include the entire bundle."
              : "Edit the entire bundle here to add or remove imported files."}</p>
          )}
        </div>
      )}
      {onEdit ? (
        <textarea
          key={path}
          rows={10}
          value={text}
          aria-label={path ? `Contract specification for ${path}` : "Contract specification"}
          onChange={(event) => onEdit(bundle && path ? editProtoFile(bundle, path, event.target.value) : event.target.value)}
          placeholder="Paste OpenAPI YAML/JSON, Protobuf .proto, or GraphQL SDL here..."
          className="w-full rounded-lg border border-line bg-bg p-3 font-mono text-[11.5px] leading-relaxed text-t1 placeholder:text-t3 focus:border-accent"
          spellCheck={false}
        />
      ) : (
        <pre
          ref={source}
          key={path}
          tabIndex={0}
          aria-label={path || "Contract specification"}
          className="max-h-[420px] overflow-auto rounded-lg border border-line bg-bg p-3.5 font-mono text-[11.5px] leading-relaxed text-t2"
        >{text}</pre>
      )}
    </div>
  );
}
