import { useState, type FormEvent } from "react";
import { useMutation, useQuery, useQueryClient } from "@tanstack/react-query";
import { api, type NodeKind, type Service, type ServiceTier } from "@/lib/api";
import { Modal } from "./Modal";
import { useToast } from "./Toast";
import { cn, extractErrorMessage, nodeKindColor } from "@/lib/utils";

interface Props {
  open: boolean;
  onClose: () => void;
  onCreated?: (svc: Service) => void;
}

const NODE_KINDS: Array<{ id: NodeKind; label: string; hint: string }> = [
  { id: "service", label: "Service", hint: "API, worker, BFF" },
  { id: "database", label: "Database", hint: "Postgres, Redis, Mongo" },
  { id: "queue", label: "Queue", hint: "Kafka, RabbitMQ, SQS" },
  { id: "external", label: "External", hint: "Stripe, OpenAI, SaaS" },
];

export function RegisterServiceModal({ open, onClose, onCreated }: Props) {
  const qc = useQueryClient();
  const toast = useToast();
  const { data: teamsData } = useQuery({
    queryKey: ["teams"],
    queryFn: api.listTeams,
    enabled: open,
  });
  const teams = teamsData?.teams ?? [];

  const [name, setName] = useState("");
  const [displayName, setDisplayName] = useState("");
  const [kind, setKind] = useState<NodeKind>("service");
  const [language, setLanguage] = useState("");
  const [ownerTeamId, setOwnerTeamId] = useState("");
  const [tier, setTier] = useState<ServiceTier>("standard");
  const [repoUrl, setRepoUrl] = useState("");
  const [otelName, setOtelName] = useState("");
  const [description, setDescription] = useState("");
  const [tagsRaw, setTagsRaw] = useState("");
  const [validationError, setValidationError] = useState("");

  const createMut = useMutation({
    mutationFn: api.createService,
    onSuccess: (svc) => {
      qc.invalidateQueries({ queryKey: ["services"] });
      qc.invalidateQueries({ queryKey: ["topology"] });
      qc.invalidateQueries({ queryKey: ["stats"] });
      toast.success("Node registered", `${svc.name} is now tracked in the topology.`);
      setName("");
      setDisplayName("");
      setKind("service");
      setLanguage("");
      setOwnerTeamId("");
      setRepoUrl("");
      setOtelName("");
      setDescription("");
      setTagsRaw("");
      setValidationError("");
      onClose();
      onCreated?.(svc);
    },
    onError: (err) => {
      const msg = extractErrorMessage(err);
      setValidationError(msg);
      toast.error("Failed to register service", msg);
    },
  });

  const handleSubmit = (e: FormEvent) => {
    e.preventDefault();
    const trimmed = name.trim();
    if (!trimmed) {
      setValidationError("Name is required (e.g. orders-service or postgres-orders).");
      return;
    }
    setValidationError("");
    const tags = tagsRaw
      .split(",")
      .map((s) => s.trim())
      .filter(Boolean);

    createMut.mutate({
      name: trimmed,
      display_name: displayName.trim() || undefined,
      kind,
      language: language.trim() || undefined,
      owner_team_id: ownerTeamId || undefined,
      tier,
      repo_url: repoUrl.trim() || undefined,
      otel_service_name: otelName.trim() || trimmed,
      description: description.trim() || undefined,
      tags: tags.length > 0 ? tags : undefined,
    });
  };

  return (
    <Modal
      open={open}
      onClose={onClose}
      title="Register Service or Dependency"
      subtitle="Add a service, database, queue, or external API to Tessera. Teams are completely optional."
      size="md"
    >
      <form onSubmit={handleSubmit} className="space-y-3.5">
        {validationError && (
          <div className="rounded-lg border border-red/30 bg-red-dim px-3 py-2 text-xs text-red">
            {validationError}
          </div>
        )}

        {/* Node Kind Selector */}
        <div>
          <label className="mb-1.5 block text-[11px] font-medium uppercase tracking-wider text-t3">
            Node Kind
          </label>
          <div className="grid grid-cols-2 gap-2 sm:grid-cols-4">
            {NODE_KINDS.map((k) => {
              const active = kind === k.id;
              const col = nodeKindColor(k.id);
              return (
                <button
                  key={k.id}
                  type="button"
                  onClick={() => setKind(k.id)}
                  className={cn(
                    "flex flex-col items-start rounded-lg border px-2.5 py-2 text-left transition-colors",
                    active
                      ? "bg-bg-surface text-t1"
                      : "border-line bg-bg text-t3 hover:border-line-strong hover:text-t2",
                  )}
                  style={active ? { borderColor: `${col}80` } : undefined}
                >
                  <span className="flex items-center gap-1.5 font-mono text-[11px] font-semibold">
                    <span className="h-2 w-2 rounded-full" style={{ backgroundColor: col }} />
                    {k.label}
                  </span>
                  <span className="mt-0.5 text-[10px] text-t3">{k.hint}</span>
                </button>
              );
            })}
          </div>
        </div>

        <div className="grid gap-3 sm:grid-cols-2">
          <div>
            <label className="mb-1 block text-[11px] font-medium uppercase tracking-wider text-t3">
              Name *
            </label>
            <input
              type="text"
              value={name}
              onChange={(e) => setName(e.target.value)}
              placeholder={
                kind === "database"
                  ? "postgres-orders"
                  : kind === "queue"
                    ? "kafka-events"
                    : kind === "external"
                      ? "stripe-api"
                      : "orders-service"
              }
              className="w-full rounded-md border border-line bg-bg px-3 py-2 font-mono text-xs text-t1 placeholder:text-t3 focus:border-accent"
              required
            />
          </div>
          <div>
            <label className="mb-1 block text-[11px] font-medium uppercase tracking-wider text-t3">
              Language / Tech (Optional)
            </label>
            <input
              type="text"
              value={language}
              onChange={(e) => setLanguage(e.target.value)}
              placeholder={
                kind === "database"
                  ? "postgres, redis, sqlite"
                  : kind === "queue"
                    ? "kafka, rabbitmq, sqs"
                    : kind === "external"
                      ? "stripe, openai, github"
                      : "go, typescript, python"
              }
              className="w-full rounded-md border border-line bg-bg px-3 py-2 font-mono text-xs text-t1 placeholder:text-t3 focus:border-accent"
            />
          </div>
        </div>

        <div className="grid gap-3 sm:grid-cols-2">
          <div>
            <label className="mb-1 block text-[11px] font-medium uppercase tracking-wider text-t3">
              Owner Team (Optional)
            </label>
            <select
              value={ownerTeamId}
              onChange={(e) => setOwnerTeamId(e.target.value)}
              className="w-full rounded-md border border-line bg-bg px-3 py-2 text-xs text-t1 focus:border-accent"
            >
              <option value="">No team (optional — infer later)</option>
              {teams.map((t) => (
                <option key={t.id} value={t.id}>
                  {t.name}
                </option>
              ))}
            </select>
          </div>
          <div>
            <label className="mb-1 block text-[11px] font-medium uppercase tracking-wider text-t3">
              Criticality Tier
            </label>
            <select
              value={tier}
              onChange={(e) => setTier(e.target.value as ServiceTier)}
              className="w-full rounded-md border border-line bg-bg px-3 py-2 font-mono text-xs text-t1 focus:border-accent"
            >
              <option value="critical">critical</option>
              <option value="standard">standard</option>
              <option value="internal">internal</option>
            </select>
          </div>
        </div>

        <div className="grid gap-3 sm:grid-cols-2">
          <div>
            <label className="mb-1 block text-[11px] font-medium uppercase tracking-wider text-t3">
              Display Name
            </label>
            <input
              type="text"
              value={displayName}
              onChange={(e) => setDisplayName(e.target.value)}
              placeholder="Orders API"
              className="w-full rounded-md border border-line bg-bg px-3 py-2 text-xs text-t1 placeholder:text-t3 focus:border-accent"
            />
          </div>
          <div>
            <label className="mb-1 block text-[11px] font-medium uppercase tracking-wider text-t3">
              OTel service.name
            </label>
            <input
              type="text"
              value={otelName}
              onChange={(e) => setOtelName(e.target.value)}
              placeholder={name || "orders-service"}
              className="w-full rounded-md border border-line bg-bg px-3 py-2 font-mono text-xs text-t1 placeholder:text-t3 focus:border-accent"
            />
          </div>
        </div>

        <div>
          <label className="mb-1 block text-[11px] font-medium uppercase tracking-wider text-t3">
            Repository URL
          </label>
          <input
            type="url"
            value={repoUrl}
            onChange={(e) => setRepoUrl(e.target.value)}
            placeholder="https://github.com/org/orders-service"
            className="w-full rounded-md border border-line bg-bg px-3 py-2 font-mono text-xs text-t1 placeholder:text-t3 focus:border-accent"
          />
        </div>

        <div>
          <label className="mb-1 block text-[11px] font-medium uppercase tracking-wider text-t3">
            Description
          </label>
          <textarea
            rows={2}
            value={description}
            onChange={(e) => setDescription(e.target.value)}
            placeholder="Handles checkout order orchestration and fulfillment state..."
            className="w-full rounded-md border border-line bg-bg px-3 py-2 text-xs text-t1 placeholder:text-t3 focus:border-accent"
          />
        </div>

        <div>
          <label className="mb-1 block text-[11px] font-medium uppercase tracking-wider text-t3">
            Tags (comma-separated)
          </label>
          <input
            type="text"
            value={tagsRaw}
            onChange={(e) => setTagsRaw(e.target.value)}
            placeholder="checkout, tier-1, pci"
            className="w-full rounded-md border border-line bg-bg px-3 py-2 font-mono text-xs text-t1 placeholder:text-t3 focus:border-accent"
          />
        </div>

        <div className="flex items-center justify-end gap-2 border-t border-line pt-3">
          <button
            type="button"
            onClick={onClose}
            className="rounded-md border border-line px-3.5 py-1.5 text-xs font-medium text-t2 transition-colors hover:bg-bg-hover hover:text-t1"
          >
            Cancel
          </button>
          <button
            type="submit"
            disabled={createMut.isPending}
            className="rounded-md bg-accent px-4 py-1.5 text-xs font-semibold text-bg transition-opacity hover:opacity-90 disabled:opacity-50"
          >
            {createMut.isPending ? "Registering..." : "Register"}
          </button>
        </div>
      </form>
    </Modal>
  );
}
