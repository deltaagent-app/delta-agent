import type { ReactNode } from "react";
import type { TaskStatus } from "../lib/api";
import { statusHint, statusLabel } from "../lib/format";

export function StatusPill({
  status,
  className,
}: {
  status: TaskStatus | string;
  className?: string;
}): ReactNode {
  return (
    <span className={`status-pill ${className ?? ""}`} data-status={status} title={statusHint(status)}>
      <span className="status-pill__dot" aria-hidden="true" />
      <span className="status-pill__label">{statusLabel(status)}</span>
    </span>
  );
}
