// Check prerequisites before creating a disposable project or a registry.
import { accessSync, constants, statSync } from "node:fs";
import { resolve } from "node:path";

export function usage(text, valid) {
  const help = process.argv.slice(2).some(arg => arg === "--help" || arg === "-h");
  if (help || !valid) {
    if (help) console.log(text);
    else console.error(text);
    process.exit(help ? 0 : 2);
  }
}

export function demoBinary(required, file = "bin/tessera") {
  const binary = resolve(file);
  if (required) {
    try {
      accessSync(binary, constants.X_OK);
      if (statSync(binary).isFile()) return binary;
    } catch {
      // Give the same next step for a missing build or a non-executable file.
    }
    console.error("Cannot run " + file + ". Run make build from the Tessera checkout first.");
    process.exit(1);
  }
  return binary;
}
