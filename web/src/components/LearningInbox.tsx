import { useViewer, canOperate } from "../lib/viewer";
import { useId, useMemo, useState, type ReactNode } from "react";
import {
  acceptLearning,
  dismissLearning,
  errorMessage,
  listSkills,
  type Learning,
  type MemoryInput,
  type SkillInput,
} from "../lib/api";
import { useApi } from "../hooks/useApi";
import { useTaskTitles } from "../hooks/useTaskTitles";
import { toast } from "../hooks/useToasts";
import { t } from "../i18n";
import { formatRelative } from "../lib/format";
import { Link } from "../lib/router";
import { normalizeSkillGroup, skillGroupNames } from "../lib/skillGroups";
import { ConfirmDialog } from "./ConfirmDialog";
import { Icon } from "./Icon";
import { MemoryDialog } from "./MemoryDialog";
import { SkillDialog } from "./SkillDialog";
import { Button } from "@astryxdesign/core/Button";
import { Selector } from "@astryxdesign/core/Selector";
import { TextInput } from "../lib/astryx";

/** Matches the server's cap on a skill group name. */
const MAX_GROUP_LENGTH = 64;

type LearnedScope = "global" | "repo";

/**
 * The learning inbox: memories and skills an agent proposed at the end of a
 * run. Accepting writes into the library with source=learned; editing routes
 * through the normal memory/skill dialog and links the row back here.
 */
export function LearningInbox({
  learnings,
  onChanged,
  empty,
}: {
  learnings: Learning[];
  onChanged: () => void;
  empty?: ReactNode;
}): ReactNode {
  const operates = canOperate(useViewer().role);
  const [busy, setBusy] = useState<string | null>(null);
  const [editing, setEditing] = useState<Learning | null>(null);
  const [dismissing, setDismissing] = useState<Learning | null>(null);
  const [dismissBusy, setDismissBusy] = useState(false);
  const [dismissError, setDismissError] = useState<string | null>(null);

  // Group drafts for skill proposals, keyed by learning id. A row without a
  // draft shows the group the agent suggested.
  const [groupDrafts, setGroupDrafts] = useState<Record<string, string>>({});
  const groupListId = useId();
  const hasSkillProposal = learnings.some(
    (learning) => learning.kind === "skill" && learning.status === "proposed",
  );
  const skillsApi = useApi((signal) => listSkills(false, undefined, signal), [], {
    enabled: hasSkillProposal,
  });
  const groupSuggestions = useMemo(
    () => skillGroupNames(skillsApi.data?.skills ?? []),
    [skillsApi.data],
  );
  const groupFor = (learning: Learning): string =>
    groupDrafts[learning.id] ?? learning.group ?? "";
  // Where an accepted memory goes, by learning id. The row shows it, so what a
  // named agent once learned for itself is never spread without a person.
  const [scopes, setScopes] = useState<Record<string, LearnedScope>>({});
  const scopeFor = (learning: Learning): LearnedScope => scopes[learning.id] ?? "global";
  const taskIds = useMemo(() => learnings.map((learning) => learning.task_id), [learnings]);
  const taskTitles = useTaskTitles(taskIds);

  const memoryInitial = useMemo<Partial<MemoryInput> | undefined>(() => {
    if (!editing || editing.kind !== "memory") return undefined;
    return {
      content: editing.content,
      category: editing.category || "project",
      importance: editing.importance || 3,
      when_to_use: editing.when_to_use ?? "",
      tags: editing.tags,
      scope: "global",
      source: "learned",
    };
  }, [editing]);

  const skillInitial = useMemo<Partial<SkillInput> | undefined>(() => {
    if (!editing || editing.kind !== "skill") return undefined;
    return {
      name: editing.title,
      description: editing.summary ?? "",
      when_to_use: editing.when_to_use ?? "",
      instructions: editing.content,
      tags: editing.tags,
      group: groupDrafts[editing.id] ?? editing.group ?? "",
    };
  }, [editing, groupDrafts]);

  const accept = async (learning: Learning) => {
    if (busy) return;
    setBusy(learning.id);
    try {
      const result = await acceptLearning(
        learning.id,
        learning.kind === "skill"
          ? { group: normalizeSkillGroup(groupFor(learning)) }
          : { scope: scopeFor(learning) },
      );
      const group = result.skill?.group;
      const skillName = result.skill?.name ?? learning.title;
      toast.success(
        result.memory
          ? t("learningInbox.toast.memorySaved")
          : group
            ? t("learningInbox.toast.skillSavedGroup", { name: skillName, group })
            : t("learningInbox.toast.skillSaved", { name: skillName }),
      );
      onChanged();
    } catch (error) {
      toast.error(errorMessage(error));
    } finally {
      setBusy(null);
    }
  };

  const confirmDismiss = async () => {
    if (!dismissing || dismissBusy) return;
    setDismissBusy(true);
    setDismissError(null);
    try {
      await dismissLearning(dismissing.id);
      toast.success(t("learningInbox.toast.dismissed"));
      setDismissing(null);
      onChanged();
    } catch (error) {
      setDismissError(errorMessage(error));
    } finally {
      setDismissBusy(false);
    }
  };

  const finishEdit = async (libraryId: { memory_id?: string; skill_id?: string }) => {
    if (!editing) return;
    try {
      await acceptLearning(editing.id, libraryId);
      toast.success(t("learningInbox.toast.accepted"));
      setEditing(null);
      onChanged();
    } catch (error) {
      toast.error(errorMessage(error));
    }
  };

  if (!learnings.length) {
    return <>{empty ?? null}</>;
  }

  return (
    <>
      <ul className="learning-list">
        {learnings.map((learning) => {
          const proposed = learning.status === "proposed";
          return (
            <li
              className="learning-row"
              key={learning.id}
              data-kind={learning.kind}
              data-status={learning.status}
            >
              <div className="learning-row__head">
                <span className="learning-row__kind">
                  <Icon name={learning.kind === "memory" ? "pin" : "library"} size={12} />
                  {learning.kind === "memory" ? t("learningInbox.kind.memory") : t("learningInbox.kind.skill")}
                </span>
                <h2 className="learning-row__title">{learning.title || t("learningInbox.fallbackTitle")}</h2>
                {!proposed ? (
                  <span className="learning-row__status">
                    {learning.status === "accepted"
                      ? t("learningInbox.status.accepted")
                      : learning.status === "dismissed"
                        ? t("learningInbox.status.dismissed")
                        : t("learningInbox.status.proposed")}
                  </span>
                ) : null}
                <time
                  className="learning-row__time tabular"
                  dateTime={learning.created_at}
                  title={learning.created_at}
                >
                  {formatRelative(learning.created_at, Date.now())}
                </time>
              </div>

              {learning.kind === "memory" ? (
                <p className="learning-row__content">{learning.content}</p>
              ) : (
                <details className="learning-row__details">
                  <summary>
                    {learning.summary || t("learningInbox.fallbackSummary")}
                    {learning.when_to_use ? (
                      <span className="learning-row__when"> · {learning.when_to_use}</span>
                    ) : null}
                  </summary>
                  <pre>{learning.content}</pre>
                </details>
              )}

              {learning.kind === "memory" && learning.when_to_use ? (
                <p className="learning-row__when">{t("learningInbox.when", { when: learning.when_to_use })}</p>
              ) : null}

              <div className="learning-row__foot">
                <span className="learning-row__tags">
                  {learning.category ? (
                    <span className="tag-chip tag-chip--soft">{learning.category}</span>
                  ) : null}
                  {learning.importance ? (
                    <span
                      className="learning-row__importance"
                      title={t("learningInbox.importance.title", { importance: learning.importance })}
                    >
                      {t("learningInbox.importance", { importance: learning.importance })}
                    </span>
                  ) : null}
                  {learning.tags
                    .filter(
                      (tag) =>
                        tag.toLowerCase() !== (learning.category ?? "").toLowerCase(),
                    )
                    .map((tag) => (
                      <span className="tag-chip" key={tag}>
                        {tag}
                      </span>
                    ))}
                  <Link
                    to={`/tasks/${encodeURIComponent(learning.task_id)}`}
                    className="learning-row__source"
                    title={t("learningInbox.source.title", { id: learning.task_id })}
                  >
                    {taskTitles.get(learning.task_id)
                      ? t("learningInbox.source.from", { title: taskTitles.get(learning.task_id) })
                      : t("learningInbox.source.fromFallback")}
                  </Link>
                </span>

                {proposed && learning.kind === "skill" ? (
                  <div
                    className="learning-row__group"
                    title={t("learningInbox.group.title")}
                  >
                    <span aria-hidden="true">{t("learningInbox.group.label")}</span>
                    <TextInput
                      label={t("learningInbox.group.label")}
                      isLabelHidden
                      size="sm"
                      containerClassName="learning-row__group-field"
                      value={groupFor(learning)}
                      onChange={(value) =>
                        setGroupDrafts((drafts) => ({
                          ...drafts,
                          [learning.id]: value,
                        }))
                      }
                      placeholder={t("learningInbox.group.placeholder")}
                      maxLength={MAX_GROUP_LENGTH}
                      list={groupListId}
                      autoComplete="off"
                      isDisabled={busy === learning.id}
                    />
                  </div>
                ) : !proposed && learning.kind === "skill" && learning.group ? (
                  <span className="learning-row__group-name" title={t("learningInbox.group.proposed")}>
                    {learning.group}
                  </span>
                ) : null}

                {proposed && operates && learning.kind === "memory" ? (
                  <div className="learning-row__group">
                    <span aria-hidden="true">{t("learningInbox.scope.label")}</span>
                    <Selector
                      label={t("learningInbox.scope.label")}
                      isLabelHidden
                      size="sm"
                      value={scopeFor(learning)}
                      onChange={(value) =>
                        setScopes((current) => ({ ...current, [learning.id]: value as LearnedScope }))
                      }
                      options={[
                        { value: "global", label: t("learningInbox.scope.project") },
                        { value: "repo", label: t("learningInbox.scope.repo") },
                      ]}
                      isDisabled={busy === learning.id}
                    />
                  </div>
                ) : null}

                {proposed ? (
                  <span className="learning-row__actions">
                    {operates ? (
                      <Button
                        label={t("learningInbox.accept")}
                        variant="primary"
                        size="sm"
                        icon={<Icon name="check" size={12} />}
                        tooltip={t("learningInbox.accept.tooltip")}
                        isDisabled={busy === learning.id}
                        onClick={() => void accept(learning)}
                      />
                    ) : null}
                    {operates ? (
                      <Button
                        label={t("common.edit")}
                        variant="ghost"
                        size="sm"
                        icon={<Icon name="edit" size={12} />}
                        tooltip={t("learningInbox.edit.tooltip")}
                        isDisabled={busy === learning.id}
                        onClick={() => setEditing(learning)}
                      />
                    ) : null}
                    {operates ? (
                      <Button
                        label={t("common.dismiss")}
                        variant="ghost"
                        size="sm"
                        tooltip={t("learningInbox.dismiss.tooltip")}
                        isDisabled={busy === learning.id}
                        onClick={() => {
                          setDismissError(null);
                          setDismissing(learning);
                        }}
                      />
                    ) : null}
                  </span>
                ) : learning.accepted_id ? (
                  <Link
                    to={`/library?tab=${
                      learning.kind === "memory" ? "memories" : "skills"
                    }`}
                    className="learning-row__accepted"
                    title={learning.accepted_id}
                  >
                    {learning.kind === "memory" ? t("learningInbox.savedToMemories") : t("learningInbox.savedToSkills")}
                  </Link>
                ) : null}
              </div>
            </li>
          );
        })}
      </ul>

      {hasSkillProposal ? (
        <datalist id={groupListId}>
          {groupSuggestions.map((name) => (
            <option key={name} value={name} />
          ))}
        </datalist>
      ) : null}

      {editing?.kind === "memory" && memoryInitial ? (
        <MemoryDialog
          memory={null}
          initial={memoryInitial}
          onClose={() => setEditing(null)}
          onSaved={(memory) => void finishEdit({ memory_id: memory.id })}
        />
      ) : null}

      {editing?.kind === "skill" && skillInitial ? (
        <SkillDialog
          skill={null}
          initial={skillInitial}
          groups={groupSuggestions}
          onClose={() => setEditing(null)}
          onSaved={(skill) => void finishEdit({ skill_id: skill.id })}
        />
      ) : null}

      <ConfirmDialog
        open={dismissing !== null}
        title={t("learningInbox.confirm.title")}
        description={t("learningInbox.confirm.description")}
        confirmLabel={t("learningInbox.confirm.confirm")}
        tone="danger"
        busy={dismissBusy}
        error={dismissError}
        onConfirm={() => void confirmDismiss()}
        onClose={() => {
          if (!dismissBusy) setDismissing(null);
        }}
      />
    </>
  );
}
