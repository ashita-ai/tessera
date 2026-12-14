import { useState, type FormEvent } from "react";
import { session } from "@/lib/api";

export function ConnectPage() {
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState("");

  async function connect(event: FormEvent<HTMLFormElement>) {
    event.preventDefault();
    if (busy) return;
    const form = event.currentTarget;
    const key = String(new FormData(form).get("key") ?? "");
    setBusy(true);
    setError("");
    form.reset();
    try {
      await session.connect(key);
    } catch (err) {
      setError(err instanceof Error ? err.message : "Could not connect. Try again.");
      setBusy(false);
    }
  }

  return (
    <main className="grid min-h-dvh place-items-center bg-bg p-4">
      <form className="w-full max-w-sm space-y-5 rounded-xl border border-line bg-bg-raised p-6" onSubmit={connect}>
        <img src="/images/logo.png" className="h-8 w-auto" alt="Tessera" />
        <div className="space-y-1">
          <h1 className="text-lg font-semibold text-t1">Connect to Tessera</h1>
          <p className="break-all font-mono text-xs text-t2">{window.location.host}</p>
        </div>
        <div className="space-y-2">
          <label className="block text-sm font-medium text-t1" htmlFor="api-key">Team API key</label>
          <input
            id="api-key"
            name="key"
            type="password"
            autoComplete="off"
            autoFocus
            required
            disabled={busy}
            aria-describedby="key-help"
            className="w-full rounded-md border border-line bg-bg px-3 py-2 text-sm text-t1 focus:border-accent"
          />
          <p id="key-help" className="text-xs leading-relaxed text-t2">
            Ask your team administrator for a key. Tessera forgets it when you reload this page or sign out.
          </p>
          {error && <p role="alert" className="text-xs text-red">{error}</p>}
        </div>
        <button
          className="w-full rounded-md bg-accent px-3 py-2 text-sm font-semibold text-bg disabled:opacity-50"
          disabled={busy}
          type="submit"
        >
          {busy ? "Connecting…" : "Connect"}
        </button>
      </form>
    </main>
  );
}
