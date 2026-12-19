import { useEffect, useState, type FormEvent } from "react";
import { useMutation, useQueryClient } from "@tanstack/react-query";
import { api, type Team } from "@/lib/api";
import { Modal } from "@/components/shared/Modal";
import { useToast } from "@/components/shared/Toast";
import { extractErrorMessage } from "@/lib/utils";

const WEBHOOK_EVENTS = [
  "changeset.created",
  "changeset.resolved",
  "contract.force_published",
  "contract.published",
];

/* ── Team Create / Edit Modal ──────────────────────────────────────── */
export function TeamFormModal({
  open,
  onClose,
  initial,
}: {
  open: boolean;
  onClose: () => void;
  initial: Team | null;
}) {
  const qc = useQueryClient();
  const toast = useToast();
  const [name, setName] = useState(initial?.name || "");
  const [slackChannel, setSlackChannel] = useState(initial?.slack_channel || "");
  const [slackWebhook, setSlackWebhook] = useState("");
  const [removeWebhook, setRemoveWebhook] = useState(false);

  useEffect(() => {
    if (open) {
      setName(initial?.name || "");
      setSlackChannel(initial?.slack_channel || "");
      setSlackWebhook("");
      setRemoveWebhook(false);
    }
  }, [open, initial]);

  const mut = useMutation({
    mutationFn: () =>
      initial
        ? api.updateTeam(initial.id, {
            name: name.trim(),
            slack_channel: slackChannel.trim(),
            slack_webhook_url: removeWebhook ? "" : slackWebhook.trim() || undefined,
          })
        : api.createTeam({
            name: name.trim(),
            slack_channel: slackChannel.trim() || undefined,
            slack_webhook_url: slackWebhook.trim() || undefined,
          }),
    onSuccess: (t) => {
      qc.invalidateQueries({ queryKey: ["teams"] });
      toast.success(initial ? "Team updated" : "Team created", t.name);
      onClose();
    },
    onError: (err) => toast.error("Team save failed", extractErrorMessage(err)),
  });

  const handleSubmit = (e: FormEvent) => {
    e.preventDefault();
    if (!name.trim()) return;
    mut.mutate();
  };

  return (
    <Modal
      open={open}
      onClose={onClose}
      title={initial ? `Edit Team — ${initial.name}` : "Create Team"}
      size="sm"
    >
      <form onSubmit={handleSubmit} className="space-y-3.5">
        <div>
          <label className="mb-1 block text-[11px] font-medium uppercase tracking-wider text-t3">
            Team Name *
          </label>
          <input
            type="text"
            value={name}
            onChange={(e) => setName(e.target.value)}
            placeholder="Payments Platform"
            className="w-full rounded-md border border-line bg-bg px-3 py-2 text-xs text-t1"
            required
          />
        </div>
        <div>
          <label className="mb-1 block text-[11px] font-medium uppercase tracking-wider text-t3">
            Slack Channel
          </label>
          <input
            type="text"
            value={slackChannel}
            onChange={(e) => setSlackChannel(e.target.value)}
            placeholder="#team-payments"
            className="w-full rounded-md border border-line bg-bg px-3 py-2 font-mono text-xs text-t1"
          />
        </div>
        <div>
          <label className="mb-1 block text-[11px] font-medium uppercase tracking-wider text-t3">
            Slack Incoming Webhook URL
          </label>
          <input
            type="url"
            aria-label="Slack incoming webhook URL"
            autoComplete="off"
            disabled={removeWebhook}
            value={slackWebhook}
            onChange={(e) => setSlackWebhook(e.target.value)}
            placeholder={initial?.has_slack_webhook ? "Leave blank to keep the current webhook" : "https://hooks.slack.com/services/..."}
            className="w-full rounded-md border border-line bg-bg px-3 py-2 font-mono text-xs text-t1"
          />
          {initial?.has_slack_webhook && (
            <label className="mt-2 flex items-center gap-2 text-xs text-t2">
              <input type="checkbox" checked={removeWebhook} onChange={(e) => setRemoveWebhook(e.target.checked)} />
              Remove the existing Slack webhook
            </label>
          )}
        </div>
        <div className="flex justify-end gap-2 border-t border-line pt-3">
          <button
            type="button"
            onClick={onClose}
            className="rounded-md border border-line px-3 py-1.5 text-xs text-t2 hover:bg-bg-hover"
          >
            Cancel
          </button>
          <button
            type="submit"
            disabled={mut.isPending}
            className="rounded-md bg-accent px-4 py-1.5 text-xs font-semibold text-bg disabled:opacity-50"
          >
            {mut.isPending ? "Saving..." : initial ? "Save Team" : "Create Team"}
          </button>
        </div>
      </form>
    </Modal>
  );
}

/* ── Add Webhook Modal ─────────────────────────────────────────────── */
export function WebhookFormModal({
  open,
  onClose,
  teams,
}: {
  open: boolean;
  onClose: () => void;
  teams: Team[];
}) {
  const qc = useQueryClient();
  const toast = useToast();
  const [kind, setKind] = useState<"webhook" | "slack">("webhook");
  const [teamId, setTeamId] = useState("");
  const [url, setUrl] = useState("");
  const [secret, setSecret] = useState("");
  const [events, setEvents] = useState<string[]>(["changeset.created", "changeset.resolved"]);

  const toggleEvent = (ev: string) => {
    setEvents((prev) => (prev.includes(ev) ? prev.filter((x) => x !== ev) : [...prev, ev]));
  };

  const mut = useMutation({
    mutationFn: api.createWebhook,
    onSuccess: () => {
      qc.invalidateQueries({ queryKey: ["webhooks"] });
      toast.success("Webhook configured");
      setUrl("");
      setSecret("");
      onClose();
    },
    onError: (err) => toast.error("Failed to create webhook", extractErrorMessage(err)),
  });

  const handleSubmit = (e: FormEvent) => {
    e.preventDefault();
    if (!url.trim()) return;
    mut.mutate({
      kind,
      team_id: teamId || undefined,
      url: url.trim(),
      secret: secret.trim() || undefined,
      events,
      enabled: true,
    });
  };

  return (
    <Modal open={open} onClose={onClose} title="Add Webhook / Slack Integration" size="md">
      <form onSubmit={handleSubmit} className="space-y-3.5">
        <div className="grid gap-3 sm:grid-cols-2">
          <div>
            <label className="mb-1 block text-[11px] font-medium uppercase tracking-wider text-t3">
              Kind
            </label>
            <select
              value={kind}
              onChange={(e) => setKind(e.target.value as "webhook" | "slack")}
              className="w-full rounded-md border border-line bg-bg px-3 py-2 font-mono text-xs text-t1"
            >
              <option value="webhook">HMAC-Signed HTTP Webhook</option>
              <option value="slack">Slack Block Kit Webhook</option>
            </select>
          </div>
          <div>
            <label className="mb-1 block text-[11px] font-medium uppercase tracking-wider text-t3">
              Team Scope
            </label>
            <select
              value={teamId}
              onChange={(e) => setTeamId(e.target.value)}
              className="w-full rounded-md border border-line bg-bg px-3 py-2 text-xs text-t1"
            >
              <option value="">Global (all teams)</option>
              {teams.map((t) => (
                <option key={t.id} value={t.id}>
                  {t.name}
                </option>
              ))}
            </select>
          </div>
        </div>

        <div>
          <label className="mb-1 block text-[11px] font-medium uppercase tracking-wider text-t3">
            Destination URL *
          </label>
          <input
            type="url"
            value={url}
            onChange={(e) => setUrl(e.target.value)}
            placeholder={
              kind === "slack"
                ? "https://hooks.slack.com/services/T00/B00/XXX"
                : "https://internal.company.dev/webhooks/tessera"
            }
            className="w-full rounded-md border border-line bg-bg px-3 py-2 font-mono text-xs text-t1"
            required
          />
        </div>

        {kind === "webhook" && (
          <div>
            <label className="mb-1 block text-[11px] font-medium uppercase tracking-wider text-t3">
              HMAC Signing Secret (optional)
            </label>
            <input
              type="text"
              value={secret}
              onChange={(e) => setSecret(e.target.value)}
              placeholder="whsec_..."
              className="w-full rounded-md border border-line bg-bg px-3 py-2 font-mono text-xs text-t1"
            />
          </div>
        )}

        <div>
          <label className="mb-1.5 block text-[11px] font-medium uppercase tracking-wider text-t3">
            Subscribed Events
          </label>
          <div className="grid grid-cols-2 gap-1.5">
            {WEBHOOK_EVENTS.map((ev) => (
              <label
                key={ev}
                className="flex items-center gap-2 rounded border border-line bg-bg px-2.5 py-1.5 font-mono text-[11px] text-t2"
              >
                <input
                  type="checkbox"
                  checked={events.includes(ev)}
                  onChange={() => toggleEvent(ev)}
                />
                {ev}
              </label>
            ))}
          </div>
        </div>

        <div className="flex justify-end gap-2 border-t border-line pt-3">
          <button
            type="button"
            onClick={onClose}
            className="rounded-md border border-line px-3 py-1.5 text-xs text-t2 hover:bg-bg-hover"
          >
            Cancel
          </button>
          <button
            type="submit"
            disabled={mut.isPending}
            className="rounded-md bg-accent px-4 py-1.5 text-xs font-semibold text-bg disabled:opacity-50"
          >
            {mut.isPending ? "Saving..." : "Add Webhook"}
          </button>
        </div>
      </form>
    </Modal>
  );
}

/* ── Create API Key Modal ──────────────────────────────────────────── */
export function APIKeyFormModal({
  open,
  onClose,
  teams,
  onCreated,
}: {
  open: boolean;
  onClose: () => void;
  teams: Team[];
  onCreated: (name: string, token: string) => void;
}) {
  const qc = useQueryClient();
  const toast = useToast();
  const [name, setName] = useState("");
  const [teamId, setTeamId] = useState("");
  const [scopes, setScopes] = useState<string[]>(["read", "write"]);
  const [agentName, setAgentName] = useState("");
  const [agentFramework, setAgentFramework] = useState("");

  const effectiveTeam = teamId || teams[0]?.id || "";

  const toggleScope = (sc: string) => {
    setScopes((prev) => (prev.includes(sc) ? prev.filter((x) => x !== sc) : [...prev, sc]));
  };

  const mut = useMutation({
    mutationFn: api.createAPIKey,
    onSuccess: (res) => {
      qc.invalidateQueries({ queryKey: ["api-keys"] });
      onCreated(res.api_key.name, res.token);
      toast.success("API key issued");
      setName("");
      setAgentName("");
      setAgentFramework("");
      onClose();
    },
    onError: (err) => toast.error("Failed to create API key", extractErrorMessage(err)),
  });

  const handleSubmit = (e: FormEvent) => {
    e.preventDefault();
    if (!name.trim() || !effectiveTeam) return;
    mut.mutate({
      name: name.trim(),
      team_id: effectiveTeam,
      scopes: scopes.length ? scopes : ["read"],
      agent_name: agentName.trim() || undefined,
      agent_framework: agentFramework.trim() || undefined,
    });
  };

  return (
    <Modal
      open={open}
      onClose={onClose}
      title="Create API Key"
      subtitle="Issue a scoped token for CI pipelines, CLI, or MCP AI coding agents."
      size="md"
    >
      <form onSubmit={handleSubmit} className="space-y-3.5">
        <div className="grid gap-3 sm:grid-cols-2">
          <div>
            <label className="mb-1 block text-[11px] font-medium uppercase tracking-wider text-t3">
              Key Name *
            </label>
            <input
              type="text"
              value={name}
              onChange={(e) => setName(e.target.value)}
              placeholder="github-actions-orders"
              className="w-full rounded-md border border-line bg-bg px-3 py-2 font-mono text-xs text-t1"
              required
            />
          </div>
          <div>
            <label className="mb-1 block text-[11px] font-medium uppercase tracking-wider text-t3">
              Team *
            </label>
            <select
              value={effectiveTeam}
              onChange={(e) => setTeamId(e.target.value)}
              className="w-full rounded-md border border-line bg-bg px-3 py-2 text-xs text-t1"
              required
            >
              {teams.map((t) => (
                <option key={t.id} value={t.id}>
                  {t.name}
                </option>
              ))}
            </select>
          </div>
        </div>

        <div>
          <label className="mb-1.5 block text-[11px] font-medium uppercase tracking-wider text-t3">
            Scopes
          </label>
          <div className="flex gap-2">
            {(["read", "write", "admin"] as const).map((sc) => (
              <label
                key={sc}
                className="flex items-center gap-2 rounded border border-line bg-bg px-3 py-1.5 font-mono text-xs text-t2"
              >
                <input
                  type="checkbox"
                  checked={scopes.includes(sc)}
                  onChange={() => toggleScope(sc)}
                />
                {sc}
              </label>
            ))}
          </div>
        </div>

        <div className="grid gap-3 sm:grid-cols-2">
          <div>
            <label className="mb-1 block text-[11px] font-medium uppercase tracking-wider text-t3">
              AI Agent Name (optional)
            </label>
            <input
              type="text"
              value={agentName}
              onChange={(e) => setAgentName(e.target.value)}
              placeholder="claude-code-bot"
              className="w-full rounded-md border border-line bg-bg px-3 py-2 font-mono text-xs text-t1"
            />
          </div>
          <div>
            <label className="mb-1 block text-[11px] font-medium uppercase tracking-wider text-t3">
              Agent Framework (optional)
            </label>
            <input
              type="text"
              value={agentFramework}
              onChange={(e) => setAgentFramework(e.target.value)}
              placeholder="mcp / langgraph"
              className="w-full rounded-md border border-line bg-bg px-3 py-2 font-mono text-xs text-t1"
            />
          </div>
        </div>

        <div className="flex justify-end gap-2 border-t border-line pt-3">
          <button
            type="button"
            onClick={onClose}
            className="rounded-md border border-line px-3 py-1.5 text-xs text-t2 hover:bg-bg-hover"
          >
            Cancel
          </button>
          <button
            type="submit"
            disabled={mut.isPending}
            className="rounded-md bg-accent px-4 py-1.5 text-xs font-semibold text-bg disabled:opacity-50"
          >
            {mut.isPending ? "Generating..." : "Generate API Key"}
          </button>
        </div>
      </form>
    </Modal>
  );
}
