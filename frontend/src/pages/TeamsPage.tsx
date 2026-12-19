import { useEffect, useState, type FormEvent } from "react";
import { useMutation, useQuery, useQueryClient } from "@tanstack/react-query";
import { api, type Team } from "@/lib/api";
import { StatusBadge } from "@/components/shared/Badges";
import { EmptyState, LoadError, Skeleton } from "@/components/shared/EmptyState";
import { Modal } from "@/components/shared/Modal";
import { useToast } from "@/components/shared/Toast";
import {
  CheckIcon,
  CopyIcon,
  EditIcon,
  KeyIcon,
  PlusIcon,
  TeamIcon,
  TrashIcon,
  WebhookIcon,
} from "@/components/shared/Icons";
import { cn, extractErrorMessage, formatDate, getTeamColor } from "@/lib/utils";

const WEBHOOK_EVENTS = [
  "changeset.created",
  "changeset.resolved",
  "contract.force_published",
  "contract.published",
];

export function TeamsPage() {
  const qc = useQueryClient();
  const toast = useToast();

  const [teamModalOpen, setTeamModalOpen] = useState(false);
  const [editingTeam, setEditingTeam] = useState<Team | null>(null);
  const [webhookModalOpen, setWebhookModalOpen] = useState(false);
  const [keyModalOpen, setKeyModalOpen] = useState(false);
  const [createdToken, setCreatedToken] = useState<{ name: string; token: string } | null>(null);
  const [copiedToken, setCopiedToken] = useState(false);

  const { data: teamsData, isLoading: teamsLoading, error: teamsError, refetch: refetchTeams } = useQuery({
    queryKey: ["teams"],
    queryFn: api.listTeams,
  });

  const { data: webhooksData, isLoading: webhooksLoading, error: webhooksError, refetch: refetchWebhooks } = useQuery({
    queryKey: ["webhooks"],
    queryFn: () => api.listWebhooks(),
  });

  const { data: keysData, isLoading: keysLoading, error: keysError, refetch: refetchKeys } = useQuery({
    queryKey: ["api-keys"],
    queryFn: () => api.listAPIKeys(),
  });

  const teams = teamsData?.teams ?? [];
  const webhooks = webhooksData?.webhooks ?? [];
  const apiKeys = keysData?.api_keys ?? [];

  const teamNameById = new Map(teams.map((t) => [t.id, t.name]));

  const deleteWebhookMut = useMutation({
    mutationFn: api.deleteWebhook,
    onSuccess: () => {
      qc.invalidateQueries({ queryKey: ["webhooks"] });
      toast.success("Webhook deleted");
    },
    onError: (err) => toast.error("Failed to delete webhook", extractErrorMessage(err)),
  });

  const revokeKeyMut = useMutation({
    mutationFn: api.revokeAPIKey,
    onSuccess: () => {
      qc.invalidateQueries({ queryKey: ["api-keys"] });
      toast.info("API key revoked");
    },
    onError: (err) => toast.error("Failed to revoke key", extractErrorMessage(err)),
  });

  const copyToken = async () => {
    if (!createdToken) return;
    try {
      await navigator.clipboard.writeText(createdToken.token);
      setCopiedToken(true);
      window.setTimeout(() => setCopiedToken(false), 2000);
    } catch {
      toast.error("Copy failed", "Select and copy the token manually.");
    }
  };

  return (
    <div className="space-y-6 animate-enter">
      <div>
        <h1 className="text-lg font-semibold text-t1">Teams, Webhooks &amp; API Keys</h1>
        <p className="text-xs text-t3">
          Manage service ownership, Slack &amp; HMAC-signed webhook notifications, and scoped CI / AI-agent API tokens.
        </p>
      </div>

      {/* One-time API token banner */}
      {createdToken && (
        <div className="rounded-xl border border-accent/40 bg-accent-dim p-4">
          <div className="flex flex-wrap items-center justify-between gap-2">
            <div>
              <p className="text-xs font-semibold text-accent">
                API Key Created — {createdToken.name}
              </p>
              <p className="text-[11px] text-t2">
                Copy this token now. For security, Tessera will not show it again.
              </p>
            </div>
            <button
              type="button"
              onClick={() => setCreatedToken(null)}
              className="font-mono text-[11px] text-t2 hover:text-t1"
            >
              Dismiss
            </button>
          </div>
          <div className="mt-2.5 flex items-center gap-2 rounded-lg border border-accent/30 bg-bg px-3 py-2">
            <code className="flex-1 break-all font-mono text-xs text-t1">{createdToken.token}</code>
            <button
              type="button"
              onClick={copyToken}
              className="inline-flex shrink-0 items-center gap-1.5 rounded-md bg-accent px-2.5 py-1 text-xs font-semibold text-bg"
            >
              {copiedToken ? <CheckIcon className="h-3.5 w-3.5" /> : <CopyIcon className="h-3.5 w-3.5" />}
              <span>{copiedToken ? "Copied" : "Copy"}</span>
            </button>
          </div>
        </div>
      )}

      {/* SECTION 1: Teams */}
      <section className="rounded-xl border border-line bg-bg-raised">
        <div className="flex items-center justify-between border-b border-line px-5 py-3.5">
          <div className="flex items-center gap-2">
            <TeamIcon className="h-4 w-4 text-accent" />
            <h2 className="text-xs font-semibold uppercase tracking-wider text-t1">
              Teams ({teams.length})
            </h2>
          </div>
          <button
            type="button"
            onClick={() => {
              setEditingTeam(null);
              setTeamModalOpen(true);
            }}
            className="inline-flex items-center gap-1.5 rounded-md bg-accent px-3 py-1.5 text-xs font-semibold text-bg transition-opacity hover:opacity-90"
          >
            <PlusIcon className="h-3.5 w-3.5" />
            <span>Create Team</span>
          </button>
        </div>

        <div className="p-4">
          {teamsLoading ? (
            <Skeleton className="h-24 w-full rounded-lg" />
          ) : teamsError ? (
            <LoadError resource="teams" error={teamsError} retry={refetchTeams} />
          ) : teams.length === 0 ? (
            <EmptyState
              title="No teams yet"
              description="Create your first team to assign service ownership and route Slack alerts."
            />
          ) : (
            <div className="grid gap-3 sm:grid-cols-2 lg:grid-cols-3">
              {teams.map((t) => (
                <div
                  key={t.id}
                  className="flex flex-col justify-between rounded-lg border border-line bg-bg p-3.5 transition-colors hover:border-line-strong"
                >
                  <div className="flex items-start justify-between gap-2">
                    <div className="flex min-w-0 items-center gap-2">
                      <span
                        className="h-2.5 w-2.5 shrink-0 rounded-full"
                        style={{ backgroundColor: getTeamColor(t.id) }}
                      />
                      <div className="min-w-0">
                        <p className="truncate text-sm font-semibold text-t1">{t.name}</p>
                        <p className="font-mono text-[10.5px] text-t3">@{t.slug}</p>
                      </div>
                    </div>
                    <button
                      type="button"
                      onClick={() => {
                        setEditingTeam(t);
                        setTeamModalOpen(true);
                      }}
                      className="rounded p-1 text-t3 hover:bg-bg-hover hover:text-t1"
                      title="Edit team"
                    >
                      <EditIcon className="h-3.5 w-3.5" />
                    </button>
                  </div>

                  <div className="mt-3 flex flex-wrap items-center gap-2 border-t border-line/70 pt-2.5 font-mono text-[10.5px]">
                    {t.slack_channel ? (
                      <span className="rounded bg-bg-surface px-2 py-0.5 text-accent">
                        {t.slack_channel}
                      </span>
                    ) : (
                      <span className="text-t3">no slack channel</span>
                    )}
                    {t.has_slack_webhook && (
                      <span className="rounded border border-green/30 bg-green/10 px-1.5 py-0.5 text-[10px] text-green">
                        slack webhook
                      </span>
                    )}
                  </div>
                </div>
              ))}
            </div>
          )}
        </div>
      </section>

      {/* SECTION 2: Webhooks & Slack Integrations */}
      <section className="rounded-xl border border-line bg-bg-raised">
        <div className="flex items-center justify-between border-b border-line px-5 py-3.5">
          <div className="flex items-center gap-2">
            <WebhookIcon className="h-4 w-4 text-accent" />
            <h2 className="text-xs font-semibold uppercase tracking-wider text-t1">
              Webhooks &amp; Slack Integrations ({webhooks.length})
            </h2>
          </div>
          <button
            type="button"
            onClick={() => setWebhookModalOpen(true)}
            className="inline-flex items-center gap-1.5 rounded-md border border-line-strong bg-bg px-3 py-1.5 text-xs font-medium text-t1 transition-colors hover:bg-bg-hover"
          >
            <PlusIcon className="h-3.5 w-3.5" />
            <span>Add Webhook</span>
          </button>
        </div>

        <div className="p-4">
          {webhooksLoading ? (
            <Skeleton className="h-24 w-full rounded-lg" />
          ) : webhooksError ? (
            <LoadError resource="webhooks" error={webhooksError} retry={refetchWebhooks} />
          ) : webhooks.length === 0 ? (
            <EmptyState
              title="No outbound webhooks configured"
              description="Deliver HMAC-signed webhooks or Slack Block Kit alerts when breaking ChangeSets or drift alerts trigger."
            />
          ) : (
            <div className="divide-y divide-line/70">
              {webhooks.map((wh) => (
                <div
                  key={wh.id}
                  className="flex flex-wrap items-center justify-between gap-4 py-3 first:pt-0 last:pb-0"
                >
                  <div className="min-w-0 space-y-1">
                    <div className="flex flex-wrap items-center gap-2">
                      <span
                        className={cn(
                          "rounded border px-1.5 py-0.5 font-mono text-[10px] uppercase",
                          wh.kind === "slack"
                            ? "border-purple-400/30 bg-purple-400/10 text-purple-300"
                            : "border-accent/30 bg-accent-dim text-accent",
                        )}
                      >
                        {wh.kind || "webhook"}
                      </span>
                      <span className="truncate font-mono text-xs text-t1">{wh.url}</span>
                      <span className="rounded bg-bg-surface px-1.5 py-0.5 font-mono text-[10px] text-t3">
                        {wh.team_id ? teamNameById.get(wh.team_id) || wh.team_id.slice(0, 8) : "global"}
                      </span>
                    </div>
                    <div className="flex flex-wrap items-center gap-1.5">
                      {(wh.events ?? []).map((ev) => (
                        <span
                          key={ev}
                          className="rounded border border-line bg-bg px-1.5 py-0.5 font-mono text-[10px] text-t2"
                        >
                          {ev}
                        </span>
                      ))}
                    </div>
                  </div>
                  <button
                    type="button"
                    onClick={() => deleteWebhookMut.mutate(wh.id)}
                    className="rounded p-1.5 text-t3 hover:bg-red-dim hover:text-red"
                    title="Delete webhook"
                  >
                    <TrashIcon className="h-3.5 w-3.5" />
                  </button>
                </div>
              ))}
            </div>
          )}
        </div>
      </section>

      {/* SECTION 3: API Keys */}
      <section className="rounded-xl border border-line bg-bg-raised">
        <div className="flex items-center justify-between border-b border-line px-5 py-3.5">
          <div className="flex items-center gap-2">
            <KeyIcon className="h-4 w-4 text-accent" />
            <h2 className="text-xs font-semibold uppercase tracking-wider text-t1">
              API Keys ({apiKeys.length})
            </h2>
          </div>
          <button
            type="button"
            onClick={() => setKeyModalOpen(true)}
            className="inline-flex items-center gap-1.5 rounded-md border border-line-strong bg-bg px-3 py-1.5 text-xs font-medium text-t1 transition-colors hover:bg-bg-hover"
          >
            <PlusIcon className="h-3.5 w-3.5" />
            <span>Create API Key</span>
          </button>
        </div>

        <div className="overflow-x-auto">
          {keysLoading ? (
            <div className="p-4">
              <Skeleton className="h-24 w-full rounded-lg" />
            </div>
          ) : keysError ? (
            <LoadError resource="API keys" error={keysError} retry={refetchKeys} />
          ) : apiKeys.length === 0 ? (
            <div className="p-4">
              <EmptyState
                title="No API keys issued"
                description="Create scoped API keys for GitHub Actions, CLI publishing, or MCP AI coding agents."
              />
            </div>
          ) : (
            <table className="w-full text-left">
              <thead>
                <tr className="border-b border-line bg-bg/50 font-mono text-[10px] uppercase tracking-wider text-t3">
                  <th className="px-4 py-2.5 font-medium">Name / Prefix</th>
                  <th className="px-4 py-2.5 font-medium">Team</th>
                  <th className="px-4 py-2.5 font-medium">Scopes</th>
                  <th className="px-4 py-2.5 font-medium">Agent Identity</th>
                  <th className="px-4 py-2.5 font-medium">Status</th>
                  <th className="px-4 py-2.5 font-medium text-right">Action</th>
                </tr>
              </thead>
              <tbody className="divide-y divide-line/60 text-xs">
                {apiKeys.map((k) => {
                  const revoked = Boolean(k.revoked_at);
                  return (
                    <tr key={k.id} className="hover:bg-bg-hover/40">
                      <td className="px-4 py-3">
                        <p className="font-medium text-t1">{k.name}</p>
                        <p className="font-mono text-[10.5px] text-t3">{k.key_prefix}••••••••</p>
                      </td>
                      <td className="px-4 py-3 text-t2">
                        {teamNameById.get(k.team_id) || k.team_id.slice(0, 8)}
                      </td>
                      <td className="px-4 py-3">
                        <div className="flex flex-wrap gap-1">
                          {(k.scopes ?? []).map((sc) => (
                            <span
                              key={sc}
                              className="rounded border border-line bg-bg px-1.5 py-0.5 font-mono text-[10px] text-t2"
                            >
                              {sc}
                            </span>
                          ))}
                        </div>
                      </td>
                      <td className="px-4 py-3 font-mono text-[11px] text-t2">
                        {k.agent_name ? (
                          <span className="rounded bg-accent-dim px-1.5 py-0.5 text-accent">
                            {k.agent_name}
                            {k.agent_framework ? ` (${k.agent_framework})` : ""}
                          </span>
                        ) : (
                          <span className="text-t3">CI / human</span>
                        )}
                      </td>
                      <td className="px-4 py-3">
                        {revoked ? (
                          <StatusBadge status="revoked" />
                        ) : (
                          <div className="space-y-0.5">
                            <StatusBadge status="active" />
                            <p className="font-mono text-[10px] text-t3">
                              {k.last_used_at ? `used ${formatDate(k.last_used_at)}` : `created ${formatDate(k.created_at)}`}
                            </p>
                          </div>
                        )}
                      </td>
                      <td className="px-4 py-3 text-right">
                        {!revoked && (
                          <button
                            type="button"
                            onClick={() => revokeKeyMut.mutate(k.id)}
                            className="rounded border border-red/30 bg-red-dim px-2.5 py-1 font-mono text-[10.5px] text-red hover:bg-red/20"
                          >
                            Revoke
                          </button>
                        )}
                      </td>
                    </tr>
                  );
                })}
              </tbody>
            </table>
          )}
        </div>
      </section>

      {/* Modals */}
      <TeamFormModal
        open={teamModalOpen}
        onClose={() => {
          setTeamModalOpen(false);
          setEditingTeam(null);
        }}
        initial={editingTeam}
      />

      <WebhookFormModal
        open={webhookModalOpen}
        onClose={() => setWebhookModalOpen(false)}
        teams={teams}
      />

      <APIKeyFormModal
        open={keyModalOpen}
        onClose={() => setKeyModalOpen(false)}
        teams={teams}
        onCreated={(name, token) => setCreatedToken({ name, token })}
      />
    </div>
  );
}

/* ── Team Create / Edit Modal ──────────────────────────────────────── */
function TeamFormModal({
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
function WebhookFormModal({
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
function APIKeyFormModal({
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
