import type { ReactNode } from "react";
import { Button } from "@astryxdesign/core/Button";
import {
  listMemories,
  listRubrics,
  listSkills,
  type KeptSettings,
  type PausedReason,
} from "../lib/api";
import { t } from "../i18n";
import { useApi } from "../hooks/useApi";
import { formatList, formatTokenCount } from "../lib/format";
import { CopyButton } from "./CopyButton";
import { Icon } from "./Icon";
import { Instructions } from "./Instructions";

/** One line of what an agent gave; nothing when there is no value. */
export function KeptFact({ label, children }: { label: string; children?: ReactNode }): ReactNode {
  if (!children) return null;
  return (
    <div className="kept-facts__row">
      <dt>{label}</dt>
      <dd>{children}</dd>
    </div>
  );
}

/**
 * What an archived agent gave besides its platform, model, account, checkout
 * and permissions: its role, instructions, skills, memories, rubric and
 * context settings, by name.
 */
export function KeptFacts({ kept }: { kept: KeptSettings }): ReactNode {
  // Archived ones are named too: a run leaves them out only while they are.
  const skills = useApi((signal) => listSkills(true, undefined, signal), []);
  const memories = useApi((signal) => listMemories({ include_archived: true }, signal), []);
  const rubrics = useApi((signal) => listRubrics(true, undefined, signal), []);
  const skillNames = kept.skill_ids.flatMap((id) => skills.data?.skills.find((skill) => skill.id === id)?.name ?? []);
  const keptMemories = kept.memory_ids.flatMap(
    (id) => memories.data?.memories.find((memory) => memory.id === id)?.content ?? [],
  );
  const rubric = rubrics.data?.rubrics.find((item) => item.id === kept.rubric_id);
  const instructions = kept.instructions?.trim();
  return (
    <>
      <KeptFact label={t("keptSettings.role")}>{kept.role}</KeptFact>
      {instructions ? (
        <KeptFact label={t("keptSettings.instructions")}>
          <details className="kept-facts__more">
            <summary>{t("keptSettings.instructions.read")}</summary>
            <Instructions text={instructions} />
            <CopyButton value={instructions} label={t("keptSettings.instructions.copy")} withText />
          </details>
        </KeptFact>
      ) : null}
      <KeptFact label={t("keptSettings.skills")}>{skillNames.length ? formatList(skillNames) : null}</KeptFact>
      {keptMemories.length ? (
        <KeptFact label={t("keptSettings.memories")}>
          <details className="kept-facts__more">
            <summary>{t("keptSettings.memories.read", { count: keptMemories.length })}</summary>
            <ul className="kept-facts__list">
              {keptMemories.map((content, index) => (
                <li key={index}>{content}</li>
              ))}
            </ul>
          </details>
        </KeptFact>
      ) : null}
      <KeptFact label={t("keptSettings.rubric")}>
        {rubric ? t("keptSettings.rubric.value", { name: rubric.name, count: rubric.criteria.length }) : null}
      </KeptFact>
      <KeptFact label={t("keptSettings.core")}>{kept.platform_core ? t("keptSettings.core.on") : null}</KeptFact>
      <KeptFact label={t("keptSettings.window")}>
        {kept.autocompact_tokens
          ? t("keptSettings.window.value", { tokens: formatTokenCount(kept.autocompact_tokens) })
          : null}
      </KeptFact>
    </>
  );
}

/**
 * What a schedule, trigger or queued task keeps of a named agent that is
 * archived now, in its edit form. It can be read and removed, not changed:
 * the form's own fields win over it.
 */
export function KeptSettingsSection({
  kept,
  subject,
  removed,
  onRemovedChange,
  disabled,
}: {
  kept: KeptSettings;
  subject: "schedule" | "trigger" | "task";
  /** Taken off when the form is saved. */
  removed: boolean;
  onRemovedChange: (removed: boolean) => void;
  disabled?: boolean;
}): ReactNode {
  return (
    <section className="form-section kept-settings" data-removed={removed}>
      <div className="form-section__head">
        <h3 className="form-section__title">{t("keptSettings.title", { name: kept.name })}</h3>
        <span className="form-section__hint">{t("keptSettings.hint", { subject })}</span>
      </div>
      {removed ? null : (
        <dl className="kept-facts">
          <KeptFacts kept={kept} />
        </dl>
      )}
      <div className="kept-settings__foot">
        <p className="form-hint" role="status">
          {removed ? t("keptSettings.removed") : t("keptSettings.remove.hint")}
        </p>
        {/* One button, so the focus stays where it was pressed. */}
        <Button
          label={removed ? t("keptSettings.undo") : t("keptSettings.remove")}
          variant="ghost"
          size="sm"
          icon={<Icon name={removed ? "retry" : "trash"} size={12} />}
          isDisabled={disabled}
          onClick={() => onRemovedChange(!removed)}
        />
      </div>
    </section>
  );
}

/** Why the upgrade that archived the named agents switched this off. */
export function PausedReasonNotice({
  reason,
  subject,
  className = "",
}: {
  reason: PausedReason;
  subject: "schedule" | "trigger";
  className?: string;
}): ReactNode {
  return (
    <div className={`callout callout--warning ${className}`} role="status">
      <Icon name="warning" size={14} />
      <div className="callout__body">
        <p className="callout__title">{t("pausedReason.title")}</p>
        <p className="callout__text">{t("pausedReason.text", { reason, subject })}</p>
      </div>
    </div>
  );
}
