import { PlainButton } from "../lib/astryx";
import { useEffect, useId, useState, type ReactNode } from "react";
import { t } from "../i18n";
import { UNGROUPED_KEY, type SkillGroup } from "../lib/skillGroups";
import { Icon } from "./Icon";

type HeadingTag = "h2" | "h3" | "h4" | "div";

/**
 * Skills listed under collapsible group headings. The caller renders each
 * group's body (library rows or picker checkboxes); this component owns the
 * headings, the disclosure state and the ARIA.
 *
 * While a search narrows the list every group with a match opens, whatever
 * was collapsed before. Toggling during the search only lasts until it is
 * cleared, which brings back the collapsed set the caller keeps.
 */
export function SkillGroups<T>({
  groups,
  collapsed,
  onToggle,
  searching = false,
  heading = "div",
  variant,
  selectedCount,
  headingActions,
  children,
}: {
  groups: SkillGroup<T>[];
  collapsed: ReadonlySet<string>;
  onToggle: (key: string) => void;
  searching?: boolean;
  heading?: HeadingTag;
  variant: "library" | "picker";
  /** How many of a group's skills are picked, shown on the heading. */
  selectedCount?: (group: SkillGroup<T>) => number;
  /**
   * Controls shown beside a group's heading, outside the disclosure button
   * (the library's GitHub source actions). Null renders nothing.
   */
  headingActions?: (group: SkillGroup<T>) => ReactNode;
  children: (group: SkillGroup<T>) => ReactNode;
}): ReactNode {
  const baseId = useId();
  const [searchCollapsed, setSearchCollapsed] = useState<ReadonlySet<string>>(() => new Set());
  useEffect(() => {
    if (!searching) setSearchCollapsed(new Set());
  }, [searching]);

  const isCollapsed = (key: string) => (searching ? searchCollapsed : collapsed).has(key);
  const toggle = (key: string) => {
    if (!searching) {
      onToggle(key);
      return;
    }
    setSearchCollapsed((current) => {
      const next = new Set(current);
      if (next.has(key)) next.delete(key);
      else next.add(key);
      return next;
    });
  };

  const Heading = heading;
  return (
    <div className={`skill-groups skill-groups--${variant}`}>
      {groups.map((group, index) => {
        const open = !isCollapsed(group.key);
        const bodyId = `${baseId}-group-${index}`;
        const picked = selectedCount?.(group) ?? 0;
        const actions = headingActions?.(group) ?? null;
        return (
          <section
            className="skill-group"
            key={group.key}
            data-open={open}
            data-ungrouped={group.key === UNGROUPED_KEY}
          >
            <div className="skill-group__head" data-actions={actions ? true : undefined}>
              <Heading className="skill-group__heading">
                <PlainButton
                  className="skill-group__toggle"
                  aria-expanded={open}
                  aria-controls={bodyId}
                  aria-label={
                    picked > 0
                      ? t("skillGroups.toggle.labelPicked", { group: group.label, count: group.items.length, picked })
                      : t("skillGroups.toggle.label", { group: group.label, count: group.items.length })
                  }
                  onClick={() => toggle(group.key)}
                >
                  <Icon name="chevron-right" size={12} className="skill-group__chevron" />
                  <span className="skill-group__title">{group.label}</span>
                  <span className="skill-group__count tabular">{group.items.length}</span>
                  {picked > 0 ? (
                    <span className="skill-group__picked tabular">{t("skillGroups.picked", { count: picked })}</span>
                  ) : null}
                </PlainButton>
              </Heading>
              {actions ? <div className="skill-group__actions">{actions}</div> : null}
            </div>
            <div className="skill-group__body" id={bodyId} hidden={!open}>
              {open ? children(group) : null}
            </div>
          </section>
        );
      })}
    </div>
  );
}
