import { useEffect, useRef, type ReactNode } from "react";
import type { RequestedSkill, SkillMatch } from "../lib/skills";
import { skillOriginLabel } from "../lib/skills";
import { t } from "../i18n";
import { Icon } from "./Icon";

/** The option element id for a match, shared with aria-activedescendant. */
export function skillOptionId(listId: string, index: number): string {
  return `${listId}-opt-${index}`;
}

/** A name with the characters the query matched drawn as marks. */
function HighlightedName({ name, hits }: { name: string; hits: number[] }): ReactNode {
  if (!hits.length) return name;
  const marked = new Set(hits);
  const parts: ReactNode[] = [];
  let run = "";
  let runMarked = false;
  const flush = (key: number) => {
    if (!run) return;
    parts.push(runMarked ? <mark key={key}>{run}</mark> : run);
    run = "";
  };
  for (let i = 0; i < name.length; i++) {
    const isMarked = marked.has(i);
    if (isMarked !== runMarked) {
      flush(i);
      runMarked = isMarked;
    }
    run += name[i];
  }
  flush(name.length);
  return parts;
}

/**
 * The slash menu: what /name can reach in this conversation, ranked by the
 * query. The textarea keeps focus and drives it (arrows, Enter or Tab,
 * Escape); this component only draws the list and takes clicks.
 */
export function SkillMenu({
  listId,
  query,
  matches,
  active,
  loading,
  failed,
  agentLabel,
  onPick,
  onHover,
}: {
  listId: string;
  query: string;
  matches: SkillMatch[];
  active: number;
  loading: boolean;
  failed: boolean;
  /** The task's agent, for the "read by file" note. */
  agentLabel: string;
  onPick: (match: SkillMatch) => void;
  onHover: (index: number) => void;
}): ReactNode {
  const listRef = useRef<HTMLDivElement | null>(null);

  useEffect(() => {
    const option = listRef.current?.querySelector<HTMLElement>(`#${CSS.escape(skillOptionId(listId, active))}`);
    option?.scrollIntoView({ block: "nearest" });
  }, [active, listId]);

  const empty = loading
    ? t("skillMenu.empty.loading")
    : failed
      ? t("skillMenu.empty.failed")
      : query
        ? t("skillMenu.empty.noMatch", { query })
        : t("skillMenu.empty.none");

  return (
    <div className="skill-menu" data-own-escape>
      <div className="skill-menu__head">
        <span>{t("skillMenu.title")}</span>
        <span className="skill-menu__keys" aria-hidden="true">
          {t("skillMenu.keys")}
        </span>
      </div>
      <div className="skill-menu__list" id={listId} role="listbox" aria-label={t("skillMenu.title")} ref={listRef}>
        {matches.length ? (
          matches.map((match, index) => {
            const { skill } = match;
            return (
              <div
                key={`${skill.source}:${skill.name}`}
                id={skillOptionId(listId, index)}
                role="option"
                aria-selected={index === active}
                className="skill-option"
                data-active={index === active}
                onMouseEnter={() => onHover(index)}
                // Keep focus (and the caret) in the textarea.
                onMouseDown={(event) => event.preventDefault()}
                onClick={() => onPick(match)}
                title={skill.path ?? skill.location}
              >
                <span className="skill-option__name">
                  /<HighlightedName name={skill.name} hits={match.hits} />
                </span>
                <span className="skill-option__origin">
                  {skillOriginLabel(skill)}
                  {skill.native ? null : (
                    <span className="skill-option__file" title={t("skillMenu.byFile.title", { agent: agentLabel })}>
                      {" "}
                      · {t("skillMenu.byFile")}
                    </span>
                  )}
                </span>
                {skill.description ? (
                  <span className="skill-option__description">{skill.description}</span>
                ) : null}
              </div>
            );
          })
        ) : (
          <p className="skill-menu__empty">{empty}</p>
        )}
      </div>
    </div>
  );
}

/** Requested skills under a sent message. */
export function SkillRefChips({
  skills,
  className,
}: {
  skills: RequestedSkill[];
  className?: string;
}): ReactNode {
  if (!skills.length) return null;
  return (
    <ul className={`skill-refs ${className ?? ""}`.trim()} aria-label={t("skillMenu.refs.label")}>
      {skills.map((skill) => (
        <li key={skill.token} className="skill-ref" title={`${skill.label} → ${skill.file}`}>
          <Icon name="sparkles" size={12} />
          <span className="skill-ref__name">/{skill.name}</span>
          <span className="skill-ref__label">{skill.label}</span>
        </li>
      ))}
    </ul>
  );
}
