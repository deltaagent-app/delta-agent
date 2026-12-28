import { useState, type FormEvent, type ReactNode } from "react";
import {
  createMemory,
  errorMessage,
  getRepos,
  updateMemory,
  type Memory,
  type MemoryInput,
  type MemoryScope,
} from "../lib/api";
import { useApi } from "../hooks/useApi";
import { toast, type ToastAction } from "../hooks/useToasts";
import { t } from "../i18n";
import { shortPath } from "../lib/format";
import {
  MEMORY_CATEGORIES,
  MEMORY_SCOPES,
  parseTags,
  tagsToInput,
} from "../lib/knowledge";
import { Dialog } from "./Dialog";
import { Button } from "@astryxdesign/core/Button";
import { TextArea } from "@astryxdesign/core/TextArea";
import { TextInput } from "../lib/astryx";
import { CheckboxInput } from "@astryxdesign/core/CheckboxInput";
import { Selector } from "@astryxdesign/core/Selector";
import { VStack } from "@astryxdesign/core/VStack";
import { ErrorText } from "./ErrorText";

/**
 * Creates or edits a memory. One of an archived named agent is edited where
 * it is, or moved to the project or a repository here; nothing moves to an
 * agent any more.
 */
export function MemoryDialog({
  memory,
  agentName,
  initial,
  successAction,
  onClose,
  onSaved,
}: {
  memory: Memory | null;
  /** Of the archived agent the memory belongs to, when it still has one. */
  agentName?: string;
  /** Draft values for a create flow; ignored when editing an existing memory. */
  initial?: Partial<MemoryInput>;
  /** Optional link shown in the success toast (e.g. open the memory library). */
  successAction?: ToastAction;
  onClose: () => void;
  onSaved: (memory: Memory) => void;
}): ReactNode {
  const reposApi = useApi((signal) => getRepos(signal), []);
  const [content, setContent] = useState(memory?.content ?? initial?.content ?? "");
  const [category, setCategory] = useState(
    memory?.category ?? initial?.category ?? "project",
  );
  const [importance, setImportance] = useState(
    memory?.importance ?? initial?.importance ?? 3,
  );
  const [pinned, setPinned] = useState(memory?.pinned ?? initial?.pinned ?? false);
  const [tags, setTags] = useState(tagsToInput(memory?.tags ?? initial?.tags));
  const [whenToUse, setWhenToUse] = useState(
    memory?.when_to_use ?? initial?.when_to_use ?? "",
  );
  const [scope, setScope] = useState<MemoryScope>(
    memory?.scope ?? initial?.scope ?? "global",
  );
  const [repoPath, setRepoPath] = useState(
    memory?.repo_path ?? initial?.repo_path ?? "",
  );
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState<string | null>(null);
  const repos = reposApi.data?.repos ?? [];
  // Offered only while the memory still is the agent's.
  const scopes = MEMORY_SCOPES.filter((item) => item.value !== "profile" || memory?.scope === "profile");
  const moving = memory?.scope === "profile" && scope !== "profile";

  const submit = async (event: FormEvent<HTMLFormElement>) => {
    event.preventDefault();
    if (busy) return;
    if (!content.trim()) {
      setError(t("memoryDialog.error.content"));
      return;
    }
    if (scope === "repo" && !repoPath.trim()) {
      setError(t("memoryDialog.error.repo"));
      return;
    }
    setBusy(true);
    setError(null);
    const input: MemoryInput = {
      content: content.trim(),
      category,
      importance,
      pinned,
      tags: parseTags(tags),
      when_to_use: whenToUse.trim(),
      scope,
      repo_path: scope === "repo" ? repoPath.trim() : "",
      ...(memory ? {} : { source: initial?.source ?? ("user" as const) }),
    };
    try {
      const saved = memory
        ? await updateMemory(memory.id, input)
        : await createMemory(input);
      toast.success(memory ? t("memoryDialog.toast.updated") : t("memoryDialog.toast.created"), successAction);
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
      title={memory ? t("memoryDialog.title.edit") : t("memoryDialog.title.new")}
      description={t("memoryDialog.description")}
      width={680}
      footer={
        <>
          <Button label={t("common.cancel")} variant="ghost" isDisabled={busy} onClick={onClose} />
          <Button
            label={busy ? t("common.saving") : memory ? t("memoryDialog.save") : t("memoryDialog.create")}
            variant="primary"
            type="submit"
            form="memory-form"
            isDisabled={busy}
          />
        </>
      }
    >
      <form id="memory-form" onSubmit={submit} noValidate>
        <VStack gap={5}>
          <TextArea
            label={t("memoryDialog.fact.label")}
            isRequired
            hasAutoFocus
            value={content}
            onChange={(value) => {
              setContent(value);
              setError(null);
            }}
            placeholder={t("memoryDialog.fact.placeholder")}
            rows={5}
          />

          <div className="form-grid">
            <Selector
              label={t("memoryDialog.category.label")}
              description={MEMORY_CATEGORIES.find((item) => item.value === category)?.hint}
              value={category}
              onChange={(value) => setCategory(value)}
              options={MEMORY_CATEGORIES.map((item) => ({ value: item.value, label: item.label }))}
            />

            <Selector
              label={t("memoryDialog.importance.label")}
              description={importance >= 4
                  ? t("memoryDialog.importance.hintHigh")
                  : t("memoryDialog.importance.hintLow")}
              value={String(importance)}
              onChange={(value) => setImportance(Number(value))}
              options={[1, 2, 3, 4, 5].map((value) => ({
                value: String(value),
                label:
                  value >= 4
                    ? t("memoryDialog.importance.always", { value })
                    : value === 1
                      ? t("memoryDialog.importance.low", { value })
                      : t("memoryDialog.importance.normal", { value }),
              }))}
            />
          </div>

          <CheckboxInput
            size="sm"
            label={t("memoryDialog.pin.label")}
            description={t("memoryDialog.pin.hint")}
            value={pinned}
            onChange={(checked) => setPinned(checked)}
            className="checkbox-row"
          />

          <div className="form-grid">
            <Selector
              label={t("memoryDialog.scope.label")}
              description={
                scope === "profile" && agentName
                  ? t("memoryDialog.scope.agentHint", { name: agentName })
                  : moving
                    ? t(scope === "repo" ? "memoryDialog.scope.moveRepo" : "memoryDialog.scope.moveProject")
                    : MEMORY_SCOPES.find((item) => item.value === scope)?.hint
              }
              value={scope}
              onChange={(value) => {
                const next = value as MemoryScope;
                setScope(next);
                setError(null);
              }}
              options={scopes.map((item) => ({ value: item.value, label: item.label }))}
            />

            {scope === "repo" ? (
              <>
                <TextInput
                  label={t("memoryDialog.repo.label")}
                  controlClassName="input--mono"
                  value={repoPath}
                  onChange={(value) => setRepoPath(value)}
                  placeholder={t("memoryDialog.repo.placeholder")}
                  list="memory-repo-options"
                  hasSpellCheck={false}
                />
                <datalist id="memory-repo-options">
                  {repos.map((repo) => (
                    <option key={repo.path} value={repo.path}>
                      {repo.name || shortPath(repo.path)}
                    </option>
                  ))}
                </datalist>
              </>
            ) : null}
          </div>

          <TextInput
            label={t("memoryDialog.whenToUse.label")}
            value={whenToUse}
            onChange={(value) => setWhenToUse(value)}
            placeholder={t("memoryDialog.whenToUse.placeholder")}
            maxLength={180}
          />

          <TextInput
            label={t("memoryDialog.tags.label")}
            description={t("memoryDialog.tags.hint")}
            value={tags}
            onChange={(value) => setTags(value)}
            placeholder={t("memoryDialog.tags.placeholder")}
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
