import type { ReactNode } from "react";
import { agentLabel } from "../lib/format";

export function AgentBadge({
  kind,
  label,
  className,
}: {
  kind: string;
  label?: string;
  className?: string;
}): ReactNode {
  const text = label ?? agentLabel(kind);
  const marks: Record<string, string> = { claude: "C", codex: "X", opencode: "O", agy: "A" };
  const mark = marks[kind] ?? (kind.charAt(0) || "?").toUpperCase();
  return (
    <span className={`agent-badge ${className ?? ""}`} data-agent={kind} title={text}>
      <span className="agent-badge__mark" aria-hidden="true">
        {mark}
      </span>
      <span className="agent-badge__label">{text}</span>
    </span>
  );
}
