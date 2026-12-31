import type { ReactNode } from "react";
import { EmptyState as AstryxEmptyState } from "@astryxdesign/core/EmptyState";

/**
 * An empty region: what is missing, why, and the one thing to do about it.
 * Astryx EmptyState; `compact` for a pane or a plate, the full size for a
 * page with nothing on it.
 */
export function EmptyState({
  title,
  body,
  action,
  icon,
  compact = false,
  headingLevel = 3,
  className,
}: {
  title: string;
  body?: string;
  action?: ReactNode;
  icon?: ReactNode;
  compact?: boolean;
  headingLevel?: 1 | 2 | 3 | 4 | 5 | 6;
  className?: string;
}): ReactNode {
  return (
    <div className={`empty-state ${className ?? ""}`} data-tour="empty">
      <AstryxEmptyState
        title={title}
        description={body}
        actions={action}
        icon={icon}
        isCompact={compact}
        headingLevel={headingLevel}
      />
    </div>
  );
}
