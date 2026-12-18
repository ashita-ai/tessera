import type { AffectedService, ChangeSet, MigrationStep } from "./api";
import { reviewPath } from "./reviewSearch.ts";

export function migrationTarget(step: MigrationStep) {
  const target = step.field_path || step.path;
  return [step.interface_name, step.operation, target !== step.operation && target].filter(Boolean).join(" · ");
}

// A dependency on a service may cover multiple operations. Keep that
// uncertainty visible even when a plan also contains precise matches.
export function migrationEvidence(consumer: AffectedService) {
  const steps = consumer.migration_steps ?? [];
  const possible = steps.some((step) => step.needs_usage_check);
  const guidance = possible
    ? `Before approving, check whether ${consumer.service_name} calls each operation marked “Possible use”. Follow those steps only for operations it uses.`
    : undefined;
  const label = (step: MigrationStep) => {
    if (step.needs_usage_check) return "Possible use";
    return possible ? "Matched operation" : undefined;
  };
  return { guidance, label };
}

// Keep copied plans scoped to this consumer. Exclude raw specs, reviewer notes
// and any query parameters on the current page.
export function formatMigrationPlan(change: Pick<ChangeSet, "id" | "service_name">, consumer: AffectedService, origin: string) {
  const owner = consumer.owner_team_name ? ` (${consumer.owner_team_name})` : "";
  const evidence = migrationEvidence(consumer);
  const steps = (consumer.migration_steps ?? []).map((step, index) => {
    const label = evidence.label(step);
    return [
      `${index + 1}. ${label ? `[${label}] ` : ""}${migrationTarget(step)}`,
      ...(step.call_site ? [`Call site · ${step.call_site}`] : []),
      step.message,
      step.action,
    ].join("\n");
  });
  const review = new URL(reviewPath(change.id, consumer.service_id), origin);
  return [
    `Migration plan for ${consumer.service_name}${owner}`,
    `Changes to ${change.service_name}`,
    "",
    ...(evidence.guidance ? [evidence.guidance, ""] : []),
    steps.join("\n\n"),
    "",
    `Review in Tessera at ${review.href}`,
  ].join("\n");
}
