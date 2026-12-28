import type { ReactNode } from "react";
import { t, type MessageKey } from "../i18n";

/** Each capability's chip label and its tooltip, in matrix order. */
const CAPABILITIES: Record<string, { label: MessageKey; title: MessageKey }> = {
  resume: { label: "capabilityBadges.resume.label", title: "capabilityBadges.resume.title" },
  approvals: { label: "capabilityBadges.approvals.label", title: "capabilityBadges.approvals.title" },
  structured_tools: {
    label: "capabilityBadges.structuredTools.label",
    title: "capabilityBadges.structuredTools.title",
  },
  thinking: { label: "capabilityBadges.thinking.label", title: "capabilityBadges.thinking.title" },
  usage: { label: "capabilityBadges.usage.label", title: "capabilityBadges.usage.title" },
  model: { label: "capabilityBadges.model.label", title: "capabilityBadges.model.title" },
  effort: { label: "capabilityBadges.effort.label", title: "capabilityBadges.effort.title" },
};

/** Matrix order: the columns the Settings capability matrix draws. */
export const KNOWN_CAPABILITIES = Object.keys(CAPABILITIES);

export function capabilityLabel(capability: string): string {
  const known = Object.hasOwn(CAPABILITIES, capability) ? CAPABILITIES[capability] : undefined;
  return known ? t(known.label) : capability.replace(/_/g, " ");
}

export function capabilityTitle(capability: string): string {
  const known = Object.hasOwn(CAPABILITIES, capability) ? CAPABILITIES[capability] : undefined;
  return known ? t(known.title) : capabilityLabel(capability);
}

/**
 * Capability chips, ordered by the Phase 2 matrix rather than server order so
 * the same set always reads the same way.
 */
export function CapabilityBadges({
  capabilities,
  emptyLabel,
  className,
}: {
  capabilities: string[];
  emptyLabel?: string;
  className?: string;
}): ReactNode {
  const known = KNOWN_CAPABILITIES;
  const ordered = Array.from(
    new Set([
      ...known.filter((capability) => capabilities.includes(capability)),
      ...capabilities.filter((capability) => !known.includes(capability)),
    ]),
  );

  if (!ordered.length) {
    return emptyLabel ? (
      <span className={`capability-badges ${className ?? ""}`.trim()}>
        <span className="capability-badge capability-badge--none">{emptyLabel}</span>
      </span>
    ) : null;
  }

  return (
    <span className={`capability-badges ${className ?? ""}`.trim()}>
      {ordered.map((capability) => (
        <span
          className="capability-badge"
          key={capability}
          title={Object.hasOwn(CAPABILITIES, capability) ? capabilityTitle(capability) : capability}
        >
          {capabilityLabel(capability)}
        </span>
      ))}
    </span>
  );
}
