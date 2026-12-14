import type { AffectedService, ChangeSet, MigrationStep } from "./api";

export function migrationTarget(step: MigrationStep) {
  const target = step.field_path || step.path;
  return [step.interface_name, step.operation, target !== step.operation && target].filter(Boolean).join(" · ");
}

// Keep copied plans scoped to this consumer. Exclude raw specs, reviewer notes
// and any query parameters on the current page.
export function formatMigrationPlan(change: ChangeSet, consumer: AffectedService, origin: string) {
  const owner = consumer.owner_team_name ? ` (${consumer.owner_team_name})` : "";
  const steps = (consumer.migration_steps ?? []).map((step, index) =>
    [`${index + 1}. ${migrationTarget(step)}`, step.message, step.action].join("\n"),
  );
  const review = new URL(`/changesets/${encodeURIComponent(change.id)}`, origin);
  return [
    `Migration plan for ${consumer.service_name}${owner}`,
    `Changes to ${change.service_name}`,
    "",
    steps.join("\n\n"),
    "",
    `Review in Tessera at ${review.href}`,
  ].join("\n");
}
