import { useEffect, useState, type ReactNode } from "react";
import { apiProject, type KeptSettings, type Memory, type Rubric, type Skill } from "../lib/api";
import { useCollapsedGroups } from "../hooks/useCollapsedGroups";
import { oneLine } from "../lib/format";
import { t } from "../i18n";
import { memoryCategoryLabel } from "../lib/knowledge";
import { groupSkills, isFlat, skillGroupsStorageKey } from "../lib/skillGroups";
import { Icon } from "./Icon";
import { Skeleton } from "./Skeleton";
import { SkillGroups } from "./SkillGroups";
import { TextInput } from "../lib/astryx";
import { Selector } from "@astryxdesign/core/Selector";
import { CheckboxList, CheckboxListItem } from "@astryxdesign/core/CheckboxList";

interface ContextSelection {
  attachedSkillIds: string[];
  attachedMemoryIds: string[];
  autoMemoryIds: Set<string>;
  effectiveSkillIds: string[];
  effectiveMemoryIds: string[];
}

/** The context a task receives, before the server adds its built-in sections. */
export function taskContextSelection(
  kept: KeptSettings | undefined,
  repoPath: string,
  memories: Memory[],
  skillIds: string[],
  memoryIds: string[],
): ContextSelection {
  const attachedSkillIds = kept?.skill_ids ?? [];
  const attachedMemoryIds = kept?.memory_ids ?? [];
  const autoMemoryIds = new Set<string>(attachedMemoryIds);
  for (const memory of memories) {
    if (memory.archived) continue;
    if (memory.scope === "global" && (memory.pinned || memory.importance >= 4)) {
      autoMemoryIds.add(memory.id);
    } else if (repoPath && memory.scope === "repo" && memory.repo_path === repoPath) {
      autoMemoryIds.add(memory.id);
    }
  }
  return {
    attachedSkillIds,
    attachedMemoryIds,
    autoMemoryIds,
    effectiveSkillIds: [...new Set([...attachedSkillIds, ...skillIds])],
    effectiveMemoryIds: [...new Set([...autoMemoryIds, ...memoryIds])],
  };
}

export interface TaskContextPickersProps {
  skills: Skill[];
  memories: Memory[];
  rubrics: Rubric[];
  skillIds: string[];
  memoryIds: string[];
  rubricId: string;
  /** What the task keeps of a named agent that is archived now. */
  kept?: KeptSettings;
  repoPath?: string;
  skillsLoading?: boolean;
  memoriesLoading?: boolean;
  rubricsLoading?: boolean;
  disabled?: boolean;
  showKnowledge?: boolean;
  preview?: ReactNode;
  onSkillIdsChange: (ids: string[]) => void;
  onMemoryIdsChange: (ids: string[]) => void;
  onRubricIdChange: (id: string) => void;
}

/** Definition-of-done and knowledge picks shared by new and edited tasks. */
export function TaskContextPickers({
  skills,
  memories,
  rubrics,
  skillIds,
  memoryIds,
  rubricId,
  kept,
  repoPath = "",
  skillsLoading = false,
  memoriesLoading = false,
  rubricsLoading = false,
  disabled = false,
  showKnowledge = true,
  preview,
  onSkillIdsChange,
  onMemoryIdsChange,
  onRubricIdChange,
}: TaskContextPickersProps): ReactNode {
  const [skillQuery, setSkillQuery] = useState("");
  const [memoryQuery, setMemoryQuery] = useState("");

  useEffect(() => {
    setSkillQuery("");
    setMemoryQuery("");
  }, [kept?.agent_id]);

  const { attachedSkillIds, attachedMemoryIds, autoMemoryIds, effectiveSkillIds, effectiveMemoryIds } =
    taskContextSelection(kept, repoPath, memories, skillIds, memoryIds);
  const skillNeedle = skillQuery.trim().toLowerCase();
  const memoryNeedle = memoryQuery.trim().toLowerCase();
  const visibleSkills = skills.filter((skill) => {
    if (!skillNeedle) return true;
    return `${skill.name}\n${skill.description}\n${skill.tags.join(" ")}\n${skill.group}`
      .toLowerCase()
      .includes(skillNeedle);
  });
  const visibleSkillGroups = groupSkills(visibleSkills);
  const skillGroupState = useCollapsedGroups(skillGroupsStorageKey("picker", apiProject()));
  const visibleMemories = memories.filter((memory) => {
    if (!memoryNeedle) return true;
    return `${memory.content}\n${memory.when_to_use}\n${memory.category}\n${memory.tags.join(" ")}`
      .toLowerCase()
      .includes(memoryNeedle);
  });
  const missingRubric = Boolean(rubricId) && !rubrics.some((rubric) => rubric.id === rubricId);

  const rubricHint = kept?.rubric_id
    ? t("taskContextPickers.rubric.hintKept", { name: kept.name })
    : t("taskContextPickers.rubric.hint");
  const toggleSkill = (id: string, archived: boolean) => {
    if (archived && !skillIds.includes(id)) return;
    onSkillIdsChange(
      skillIds.includes(id) ? skillIds.filter((skillId) => skillId !== id) : [...skillIds, id],
    );
  };
  const renderSkillOption = (skill: Skill) => {
    const attached = attachedSkillIds.includes(skill.id);
    const selected = skillIds.includes(skill.id);
    return (
      <CheckboxListItem
        key={skill.id}
        value={skill.id}
        align="first-line"
        isChecked={attached || selected}
        isDisabled={attached || disabled || (skill.archived && !selected)}
        onCheck={() => toggleSkill(skill.id, skill.archived)}
        aria-label={skill.name}
        label={
          <span className="check-row__title">
            {skill.name}
            {attached ? <span className="tag-chip tag-chip--accent">{t("taskContextPickers.chip.kept")}</span> : null}
            {skill.archived ? <span className="tag-chip">{t("taskContextPickers.chip.archived")}</span> : null}
          </span>
        }
        description={
          skill.description ? <span className="check-row__meta">{skill.description}</span> : undefined
        }
      />
    );
  };
  const toggleMemory = (id: string, archived: boolean) => {
    if (archived && !memoryIds.includes(id)) return;
    onMemoryIdsChange(
      memoryIds.includes(id) ? memoryIds.filter((memoryId) => memoryId !== id) : [...memoryIds, id],
    );
  };

  return (
    <>
      {rubrics.length || (missingRubric && !rubricsLoading) ? (
        <Selector
          label={t("taskContextPickers.rubric.label")}
          description={rubricHint}
          value={rubricId}
          onChange={(value) => onRubricIdChange(value)}
          isDisabled={disabled}
          options={[
            { value: "", label: kept?.rubric_id ? t("taskContextPickers.rubric.keptDefault", { name: kept.name }) : t("taskContextPickers.rubric.none") },
            ...(missingRubric
              ? [{ value: rubricId, label: t("taskContextPickers.rubric.unavailable", { id: rubricId }) }]
              : []),
            ...rubrics.map((rubric) => ({
              value: rubric.id,
              label: t("taskContextPickers.rubric.option", {
                name: rubric.name,
                count: rubric.criteria.length,
                archived: rubric.archived ? "yes" : "no",
              }),
              disabled: rubric.archived && rubric.id !== rubricId,
            })),
          ]}
        />
      ) : (
        <div className="form-field">
          <span className="form-label">{t("taskContextPickers.rubric.label")}</span>
          <span className="form-hint">{rubricHint}</span>
          {rubricsLoading ? (
            <Skeleton width="100%" height={40} />
          ) : (
            <p className="form-hint form-hint--empty">
              {t("taskContextPickers.rubric.empty")}
            </p>
          )}
        </div>
      )}

      {showKnowledge ? (
        <fieldset className="form-field knowledge-fieldset">
          <legend className="form-label">
            {t("taskContextPickers.context.label")}{" "}
            <span className="form-optional">{t("taskContextPickers.context.optional")}</span>
          </legend>
          <p className="form-hint">
            {kept ? t("taskContextPickers.context.hintKept", { name: kept.name }) : t("taskContextPickers.context.hint")}
          </p>

          <div className="knowledge-grid">
            <div className="knowledge-column">
              <div className="knowledge-column__head">
                <span>{t("taskContextPickers.skills.title")}</span>
                <span className="knowledge-column__count">
                  {t("taskContextPickers.attached", { count: effectiveSkillIds.length })}
                </span>
              </div>
              <TextInput
                label={t("taskContextPickers.skills.search")}
                isLabelHidden
                size="sm"
                startIcon={<Icon name="search" size={13} />}
                hasClear
                value={skillQuery}
                onChange={(value) => setSkillQuery(value)}
                placeholder={t("taskContextPickers.skills.filter")}
                hasSpellCheck={false}
                isDisabled={disabled}
              />

              {skillsLoading && !skills.length ? (
                <Skeleton width="100%" height={92} />
              ) : visibleSkills.length ? (
                <div className="check-list" data-grouped={!isFlat(visibleSkillGroups)}>
                  {isFlat(visibleSkillGroups) ? (
                    <CheckboxList
                      label={t("taskContextPickers.skills.listAria")}
                      isLabelHidden
                      density="compact"
                      hasDividers
                    >
                      {visibleSkills.map(renderSkillOption)}
                    </CheckboxList>
                  ) : (
                    <SkillGroups
                      groups={visibleSkillGroups}
                      collapsed={skillGroupState.collapsed}
                      onToggle={skillGroupState.toggle}
                      searching={Boolean(skillNeedle)}
                      variant="picker"
                      selectedCount={(group) =>
                        group.items.filter(
                          (skill) =>
                            attachedSkillIds.includes(skill.id) || skillIds.includes(skill.id),
                        ).length
                      }
                    >
                      {(group) => (
                        <CheckboxList
                          label={t("taskContextPickers.skills.groupAria", { group: group.label })}
                          isLabelHidden
                          density="compact"
                          hasDividers
                        >
                          {group.items.map(renderSkillOption)}
                        </CheckboxList>
                      )}
                    </SkillGroups>
                  )}
                </div>
              ) : (
                <p className="form-hint form-hint--empty">
                  {skills.length
                    ? t("taskContextPickers.skills.noMatch")
                    : t("taskContextPickers.skills.none")}
                </p>
              )}
            </div>

            <div className="knowledge-column">
              <div className="knowledge-column__head">
                <span>{t("taskContextPickers.memories.title")}</span>
                <span className="knowledge-column__count">
                  {t("taskContextPickers.attached", { count: effectiveMemoryIds.length })}
                </span>
              </div>
              <TextInput
                label={t("taskContextPickers.memories.search")}
                isLabelHidden
                size="sm"
                startIcon={<Icon name="search" size={13} />}
                hasClear
                value={memoryQuery}
                onChange={(value) => setMemoryQuery(value)}
                placeholder={t("taskContextPickers.memories.filter")}
                hasSpellCheck={false}
                isDisabled={disabled}
              />

              {memoriesLoading && !memories.length ? (
                <Skeleton width="100%" height={92} />
              ) : visibleMemories.length ? (
                <div className="check-list">
                  <CheckboxList
                    label={t("taskContextPickers.memories.listAria")}
                    isLabelHidden
                    density="compact"
                    hasDividers
                  >
                    {visibleMemories.map((memory) => {
                      const automatic = autoMemoryIds.has(memory.id);
                      const fromKept = attachedMemoryIds.includes(memory.id);
                      const selected = memoryIds.includes(memory.id);
                      return (
                        <CheckboxListItem
                          key={memory.id}
                          value={memory.id}
                          align="first-line"
                          isChecked={automatic || selected}
                          isDisabled={automatic || disabled || (memory.archived && !selected)}
                          onCheck={() => toggleMemory(memory.id, memory.archived)}
                          aria-label={oneLine(memory.content, 72)}
                          label={<span className="check-row__title">{oneLine(memory.content, 72)}</span>}
                          description={
                            <span className="check-row__tags">
                              <span className="tag-chip">{memoryCategoryLabel(memory.category)}</span>
                              {fromKept ? (
                                <span className="tag-chip tag-chip--accent">
                                  {t("taskContextPickers.chip.kept")}
                                </span>
                              ) : automatic ? (
                                <span className="tag-chip">{t("taskContextPickers.chip.auto")}</span>
                              ) : null}
                              {memory.archived ? (
                                <span className="tag-chip">{t("taskContextPickers.chip.archived")}</span>
                              ) : null}
                            </span>
                          }
                        />
                      );
                    })}
                  </CheckboxList>
                </div>
              ) : (
                <p className="form-hint form-hint--empty">
                  {memories.length
                    ? t("taskContextPickers.memories.noMatch")
                    : t("taskContextPickers.memories.none")}
                </p>
              )}
            </div>
          </div>

          {preview}
        </fieldset>
      ) : null}
    </>
  );
}
