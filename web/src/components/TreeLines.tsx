import type { CSSProperties, ReactNode } from "react";
import type { TreeGuide } from "../lib/subtasks";

/**
 * The neutral lines that tie a subtask row to its parent, drawn in the row's
 * left gutter (styles in controls.css, "Delegation tree"). The row sets
 * `--depth` and `position: relative`; its list sets `--tree-x0`,
 * `--tree-indent` and `--tree-y`. Nothing is drawn for a row outside a family.
 */
export function TreeLines({
  guides,
  stem,
}: {
  guides: TreeGuide[];
  stem: boolean;
}): ReactNode {
  if (!guides.length && !stem) return null;
  return (
    <span className="tree-lines" aria-hidden="true">
      {guides.map((guide, level) => (
        <span
          key={level}
          className="tree-lines__guide"
          data-kind={guide}
          style={{ "--level": level } as CSSProperties}
        />
      ))}
      {stem ? <span className="tree-lines__stem" /> : null}
    </span>
  );
}
