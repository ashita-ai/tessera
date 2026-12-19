import { useState } from "react";
import { useMutation, useQuery, useQueryClient } from "@tanstack/react-query";
import { api, type Team } from "@/lib/api";
import { StatusBadge } from "@/components/shared/Badges";
import { EmptyState, LoadError, Skeleton } from "@/components/shared/EmptyState";
import { APIKeyFormModal, TeamFormModal, WebhookFormModal } from "@/components/teams/TeamModals";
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
