import { useState, type FormEvent } from "react";
import { useMutation, useQueryClient } from "@tanstack/react-query";
import { api, type NodeKind, type ServiceTier } from "@/lib/api";
import { Modal } from "@/components/shared/Modal";
import { useToast } from "@/components/shared/Toast";
import { extractErrorMessage, normalizeNodeKind } from "@/lib/utils";

export function EditServiceModal({
  onClose,
  service,
  teams,
}: {
  onClose: () => void;
  service: {
    id: string;
    name: string;
    display_name?: string;
    description?: string;
    owner_team_id?: string;
    kind?: NodeKind;
    language?: string;
    repo_url?: string;
    otel_service_name: string;
    tier: ServiceTier;
    tags?: string[];
  };
  teams: Array<{ id: string; name: string }>;
}) {
  const qc = useQueryClient();
  const toast = useToast();
  const [displayName, setDisplayName] = useState(service.display_name || "");
  const [description, setDescription] = useState(service.description || "");
  const [kind, setKind] = useState<NodeKind>(normalizeNodeKind(service.kind));
  const [language, setLanguage] = useState(service.language || "");
  const [ownerTeamId, setOwnerTeamId] = useState(service.owner_team_id || "");
  const [tier, setTier] = useState<ServiceTier>(service.tier);
  const [repoUrl, setRepoUrl] = useState(service.repo_url || "");
  const [otelName, setOtelName] = useState(service.otel_service_name);
  const [tagsRaw, setTagsRaw] = useState((service.tags ?? []).join(", "));

  const mut = useMutation({
    mutationFn: (body: Parameters<typeof api.updateService>[1]) =>
      api.updateService(service.id, body),
    onSuccess: () => {
      qc.invalidateQueries({ queryKey: ["service", service.id] });
      qc.invalidateQueries({ queryKey: ["services"] });
      qc.invalidateQueries({ queryKey: ["topology"] });
      toast.success("Service updated");
      onClose();
    },
    onError: (err) => toast.error("Update failed", extractErrorMessage(err)),
  });

  const handleSubmit = (e: FormEvent) => {
    e.preventDefault();
    mut.mutate({
      display_name: displayName.trim(),
      description: description.trim(),
      kind,
      language: language.trim() || undefined,
      owner_team_id: ownerTeamId || "",
      tier,
      repo_url: repoUrl.trim(),
      otel_service_name: otelName.trim() || service.name,
      tags: tagsRaw
        .split(",")
        .map((s) => s.trim())
        .filter(Boolean),
    });
  };

  return (
    <Modal open onClose={onClose} title={`Edit ${service.name}`} size="md">
      <form onSubmit={handleSubmit} className="space-y-3">
        <div className="grid gap-3 sm:grid-cols-2">
          <div>
            <label className="mb-1 block text-[11px] font-medium uppercase tracking-wider text-t3">
              Node Kind
            </label>
            <select
              value={kind}
              onChange={(e) => setKind(e.target.value as NodeKind)}
              className="w-full rounded-md border border-line bg-bg px-3 py-1.5 font-mono text-xs text-t1"
            >
              <option value="service">service</option>
              <option value="database">database</option>
              <option value="queue">queue</option>
              <option value="external">external</option>
            </select>
          </div>
          <div>
            <label className="mb-1 block text-[11px] font-medium uppercase tracking-wider text-t3">
              Language / Tech
            </label>
            <input
              type="text"
              value={language}
              onChange={(e) => setLanguage(e.target.value)}
              placeholder="go, typescript, postgres, kafka"
              className="w-full rounded-md border border-line bg-bg px-3 py-1.5 font-mono text-xs text-t1"
            />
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
              className="w-full rounded-md border border-line bg-bg px-3 py-1.5 text-xs text-t1"
            />
          </div>
          <div>
            <label className="mb-1 block text-[11px] font-medium uppercase tracking-wider text-t3">
              Owner Team (Optional)
            </label>
            <select
              value={ownerTeamId}
              onChange={(e) => setOwnerTeamId(e.target.value)}
              className="w-full rounded-md border border-line bg-bg px-3 py-1.5 text-xs text-t1"
            >
              <option value="">No team (unassigned)</option>
              {teams.map((t) => (
                <option key={t.id} value={t.id}>
                  {t.name}
                </option>
              ))}
            </select>
          </div>
        </div>
        <div className="grid gap-3 sm:grid-cols-2">
          <div>
            <label className="mb-1 block text-[11px] font-medium uppercase tracking-wider text-t3">
              Tier
            </label>
            <select
              value={tier}
              onChange={(e) => setTier(e.target.value as ServiceTier)}
              className="w-full rounded-md border border-line bg-bg px-3 py-1.5 font-mono text-xs text-t1"
            >
              <option value="critical">critical</option>
              <option value="standard">standard</option>
              <option value="internal">internal</option>
            </select>
          </div>
          <div>
            <label className="mb-1 block text-[11px] font-medium uppercase tracking-wider text-t3">
              OTel service.name
            </label>
            <input
              type="text"
              value={otelName}
              onChange={(e) => setOtelName(e.target.value)}
              className="w-full rounded-md border border-line bg-bg px-3 py-1.5 font-mono text-xs text-t1"
            />
          </div>
        </div>
        <div>
          <label className="mb-1 block text-[11px] font-medium uppercase tracking-wider text-t3">
            Repo URL
          </label>
          <input
            type="text"
            value={repoUrl}
            onChange={(e) => setRepoUrl(e.target.value)}
            className="w-full rounded-md border border-line bg-bg px-3 py-1.5 font-mono text-xs text-t1"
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
            className="w-full rounded-md border border-line bg-bg px-3 py-1.5 text-xs text-t1"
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
            className="w-full rounded-md border border-line bg-bg px-3 py-1.5 font-mono text-xs text-t1"
          />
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
            {mut.isPending ? "Saving..." : "Save Changes"}
          </button>
        </div>
      </form>
    </Modal>
  );
}
