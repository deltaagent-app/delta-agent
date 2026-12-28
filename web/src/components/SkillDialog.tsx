import { useId, useState, type FormEvent, type ReactNode } from "react";
import {
  createSkill,
  errorMessage,
  listSkills,
  updateSkill,
  type Skill,
  type SkillInput,
} from "../lib/api";
import { useApi } from "../hooks/useApi";
import { toast, type ToastAction } from "../hooks/useToasts";
import { t } from "../i18n";
import { parseTags, tagsToInput } from "../lib/knowledge";
import { normalizeSkillGroup, skillGroupNames } from "../lib/skillGroups";
import { Dialog } from "./Dialog";
import { Icon } from "./Icon";
import { SkillFiles } from "./SkillFiles";
import { Button } from "@astryxdesign/core/Button";
import { VStack } from "@astryxdesign/core/VStack";
import { TextInput } from "../lib/astryx";
import { TextArea } from "@astryxdesign/core/TextArea";
import { ErrorText } from "./ErrorText";

/** Matches the server's cap on a group name. */
const MAX_GROUP_LENGTH = 64;

export function SkillDialog({
  skill,
  initial,
  groups,
  successAction,
  onClose,
  onSaved,
}: {
  skill: Skill | null;
  /** Draft values for a create flow; ignored when editing an existing skill. */
  initial?: Partial<SkillInput>;
  /** Group names already in use, offered as suggestions. Loaded when omitted. */
  groups?: string[];
  /** Optional link shown in the success toast (e.g. open the skill library). */
  successAction?: ToastAction;
  onClose: () => void;
  onSaved: (skill: Skill) => void;
}): ReactNode {
  const seed = skill ?? initial;
  const [name, setName] = useState(seed?.name ?? "");
  const [description, setDescription] = useState(seed?.description ?? "");
  const [whenToUse, setWhenToUse] = useState(seed?.when_to_use ?? "");
  const [instructions, setInstructions] = useState(seed?.instructions ?? "");
  const [tags, setTags] = useState(tagsToInput(seed?.tags));
  const [group, setGroup] = useState(seed?.group ?? "");
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState<string | null>(null);
  const groupListId = useId();

  const libraryApi = useApi((signal) => listSkills(true, undefined, signal), [], {
    enabled: groups === undefined,
  });
  const groupSuggestions = groups ?? skillGroupNames(libraryApi.data?.skills ?? []);

  const submit = async (event: FormEvent<HTMLFormElement>) => {
    event.preventDefault();
    if (busy) return;
    if (!name.trim()) {
      setError(t("skillDialog.error.name"));
      return;
    }
    setBusy(true);
    setError(null);
    const input = {
      name: name.trim(),
      description: description.trim(),
      when_to_use: whenToUse.trim(),
      instructions: instructions.trim(),
      tags: parseTags(tags),
      group: normalizeSkillGroup(group),
    };
    try {
      const saved = skill
        ? await updateSkill(skill.id, input)
        : await createSkill(input);
      toast.success(
        skill
          ? t("skillDialog.toast.updated", { name: saved.name })
          : t("skillDialog.toast.created", { name: saved.name }),
        successAction,
      );
      onSaved(saved);
    } catch (saveError) {
      setError(errorMessage(saveError));
    } finally {
      setBusy(false);
    }
  };

  return (
    <Dialog
      open
      onClose={() => {
        if (!busy) onClose();
      }}
      title={skill ? t("skillDialog.title.edit", { name: skill.name }) : t("skillDialog.title.new")}
      description={t("skillDialog.description")}
      width={680}
      footer={
        <>
          <Button label={t("common.cancel")} variant="ghost" isDisabled={busy} onClick={onClose} />
          <Button
            label={busy ? t("common.saving") : skill ? t("skillDialog.save") : t("skillDialog.create")}
            variant="primary"
            type="submit"
            form="skill-form"
            isDisabled={busy}
          />
        </>
      }
    >
      <form id="skill-form" onSubmit={submit} noValidate>
        <VStack gap={5}>
          {skill?.source_id ? (
            <p className="inline-banner">
              <Icon name="info" size={14} />
              <span>
                {skill.group
                  ? t("skillDialog.sourceGroup", { group: skill.group })
                  : t("skillDialog.source")}
              </span>
            </p>
          ) : null}
          <TextInput
            label={t("common.field.name")}
            isRequired
            hasAutoFocus
            value={name}
            onChange={(value) => {
              setName(value);
              setError(null);
            }}
            placeholder={t("skillDialog.name.placeholder")}
            maxLength={100}
            autoComplete="off"
          />

          <TextInput
            label={t("skillDialog.group.label")}
            description={t("skillDialog.group.hint")}
            value={group}
            onChange={(value) => setGroup(value)}
            placeholder={t("skillDialog.group.placeholder")}
            maxLength={MAX_GROUP_LENGTH}
            list={groupListId}
            autoComplete="off"
          />
          <datalist id={groupListId}>
            {groupSuggestions.map((name) => (
              <option key={name} value={name} />
            ))}
          </datalist>

          <TextInput
            label={t("common.field.description")}
            value={description}
            onChange={(value) => setDescription(value)}
            placeholder={t("skillDialog.description.placeholder")}
            maxLength={180}
          />

          <TextArea
            label={t("skillDialog.whenToUse.label")}
            description={t("skillDialog.whenToUse.hint")}
            value={whenToUse}
            onChange={(value) => setWhenToUse(value)}
            placeholder={t("skillDialog.whenToUse.placeholder")}
            rows={2}
          />

          <TextArea
            label={t("skillDialog.instructions.label")}
            description={t("skillDialog.instructions.hint")}
            controlClassName="input--mono"
            value={instructions}
            onChange={(value) => setInstructions(value)}
            placeholder={t("skillDialog.instructions.placeholder")}
            rows={9}
          />

          {skill?.source_id && skill.file_count ? <SkillFiles skill={skill} /> : null}

          <TextInput
            label={t("skillDialog.tags.label")}
            description={t("skillDialog.tags.hint")}
            value={tags}
            onChange={(value) => setTags(value)}
            placeholder={t("skillDialog.tags.placeholder")}
            autoComplete="off"
          />

          {error ? (
            <div className="form-error-banner" role="alert">
              <ErrorText message={error} />
            </div>
          ) : null}
        </VStack>
      </form>
    </Dialog>
  );
}
