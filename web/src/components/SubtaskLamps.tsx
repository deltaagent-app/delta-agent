import type { ReactNode } from "react";
import type { SubtaskSummary } from "../lib/api";
import { familyLamps, subtaskLampLit } from "../lib/subtasks";

/**
 * One small lamp per subtask, in delegation order: the family at a glance. A
 * family of more than eight shows eight, open ones chosen first.
 * Decorative; the text beside it says the same.
 */
export function SubtaskLamps({ subtasks }: { subtasks: SubtaskSummary[] }): ReactNode {
  return (
    <span className="subtask-lamps" aria-hidden="true">
      {familyLamps(subtasks).map((sub) => (
        <span
          key={sub.id}
          className="lamp subtask-lamps__lamp"
          data-status={sub.status}
          data-lit={subtaskLampLit(sub.status)}
          data-hollow={sub.status === "queued" || sub.status === "done"}
        />
      ))}
    </span>
  );
}
