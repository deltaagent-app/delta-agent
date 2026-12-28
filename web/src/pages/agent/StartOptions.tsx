import { useId, useState, type ReactNode } from "react";
import { Banner } from "@astryxdesign/core/Banner";
import { Button } from "@astryxdesign/core/Button";
import { Selector } from "@astryxdesign/core/Selector";
import { VStack } from "@astryxdesign/core/VStack";
import { Dialog } from "../../components/Dialog";
import { ErrorText } from "../../components/ErrorText";
import { RunnerField } from "../../components/RunnerField";
import { Skeleton } from "../../components/Skeleton";
import { TaskContextPickers } from "../../components/TaskContextPickers";
import { useApi } from "../../hooks/useApi";
import { t } from "../../i18n";
import { listStartChoices, type AgentAction, type StartChoices, type StartOptions } from "../../lib/api";
import { TextInput } from "../../lib/astryx";
import { formatList, oneLine } from "../../lib/format";
import { moduleOn } from "../../lib/modules";
import { useProject } from "../../lib/project";
import { cleanOptions, optionsOf, placementOfRunner, runnerOfPlacement } from "../../lib/startOptions";

/*
 * The options of a task an agent asks to start: what its card shows, and the
 * dialog where the person changes them before they accept. The server checks
 * them again then (internal/orchestrator/thread_task_options.go). There is no
 * permission mode among them: it is the project's.
 */

/** The options a person made of the agent's, with what the ids are called. */
export interface ChosenOptions {
  options: StartOptions;
  names: Record<string, string>;
}

function runnerText(runner: string, names: Record<string, string>): string {
  const place = placementOfRunner(runner);
  if (place?.runner_pool) return place.runner_labels.length ? t("runnerField.anyLabelled", { labels: formatList(place.runner_labels) }) : t("runnerField.anyFree");
  return place?.runner_id ? names[place.runner_id] ?? place.runner_id : t("runnerField.thisMachine");
}

/** The chosen options in words, and where the person changes them. */
export function StartOptionsOf({ action, chosen, onChoose }: {
  action: AgentAction;
  chosen?: ChosenOptions;
  /** Absent when the person cannot answer the card. */
  onChoose?: (chosen: ChosenOptions | undefined) => void;
}): ReactNode {
  const [open, setOpen] = useState(false);
  const options = chosen?.options ?? optionsOf(action);
  const names = { ...action.option_names, ...chosen?.names };
  const named = (ids: string[] = []) => formatList(ids.map((id) => names[id] ?? id));
  const rows: [string, string][] = [
    [t("agentAction.options.template"), named(options.template ? [options.template] : [])],
    [t("taskContextPickers.rubric.label"), named(options.rubric ? [options.rubric] : [])],
    [t("agentAction.options.skills"), named(options.skills)],
    [t("agentAction.options.memories"), named(options.memories)],
    [t("newTaskDialog.dependency.label"), named(options.depends_on ? [options.depends_on] : [])],
    [t("agentAction.options.branch"), options.start_branch ?? ""],
    [t("agentAction.options.worktree"), options.worktree === undefined ? "" : options.worktree ? t("newTaskDialog.worktree.label") : t("agentAction.options.worktree.shared")],
    [t("newTaskDialog.runner.label"), options.runner ? runnerText(options.runner, names) : ""],
  ];
  const shown = rows.filter(([, value]) => value);
  return (
    <div className="agent-start-options">
      {shown.length ? (
        <dl className="agent-action__input agent-change__fields">
          {shown.map(([label, value]) => (
            <div key={label}>
              <dt>{label}</dt>
              <dd>{value}</dd>
            </div>
          ))}
        </dl>
      ) : <p className="agent-file__hint">{t("agentAction.options.none")}</p>}
      {options.template ? <p className="agent-file__hint">{t("agentAction.options.template.means")}</p> : null}
      {onChoose ? (
        <div className="agent-start-options__change">
          <Button label={t("agentAction.options.change")} size="sm" variant="ghost" onClick={() => setOpen(true)} />
          {chosen ? (
            <>
              <span className="agent-file__hint">{t("agentAction.options.changed")}</span>
              <Button label={t("agentAction.options.reset")} size="sm" variant="ghost" onClick={() => onChoose(undefined)} />
            </>
          ) : null}
        </div>
      ) : null}
      {open && onChoose ? (
        <OptionsDialog
          project={action.project?.id ?? ""}
          title={action.title}
          chosen={{ options, names }}
          onClose={() => setOpen(false)}
          onChoose={(next) => {
            setOpen(false);
            onChoose(next);
          }}
        />
      ) : null}
    </div>
  );
}

function OptionsDialog({ project, title, chosen, onClose, onChoose }: {
  project: string;
  title: string;
  chosen: ChosenOptions;
  onClose: () => void;
  onChoose: (chosen: ChosenOptions) => void;
}): ReactNode {
  const formId = useId();
  const { projects } = useProject();
  const of = projects.find(({ id }) => id === project);
  const library = !of || moduleOn(of, "library");
  const choices = useApi((signal) => listStartChoices(project, library, signal), [project, library]);
  return (
    <Dialog
      open
      onClose={onClose}
      title={t("agentAction.options.title")}
      description={title}
      footerNote={t("agentAction.options.note")}
      footer={
        <>
          <Button label={t("common.cancel")} variant="secondary" onClick={onClose} />
          <Button label={t("agentAction.options.save")} variant="primary" type="submit" form={formId} isDisabled={!choices.data} />
        </>
      }
    >
      {choices.data ? (
        <OptionsForm id={formId} choices={choices.data} library={library} chosen={chosen} onChoose={onChoose} />
      ) : choices.error ? (
        <Banner status="error" title={<ErrorText error={choices.error} />} />
      ) : <Skeleton width="100%" height={240} />}
    </Dialog>
  );
}

const WORKTREE = { own: true, shared: false } as const;

function OptionsForm({ id, choices, library, chosen, onChoose }: {
  id: string;
  choices: StartChoices;
  library: boolean;
  chosen: ChosenOptions;
  onChoose: (chosen: ChosenOptions) => void;
}): ReactNode {
  const { templates, rubrics, skills, memories } = choices;
  const { names } = chosen;
  // What is gone by now has no place in the lists, and could not be taken off.
  const [options, setOptions] = useState<StartOptions>(() => ({
    ...chosen.options,
    rubric: rubrics.some((item) => item.id === chosen.options.rubric) ? chosen.options.rubric : undefined,
    skills: chosen.options.skills?.filter((skill) => skills.some((item) => item.id === skill)),
    memories: chosen.options.memories?.filter((memory) => memories.some((item) => item.id === memory)),
  }));
  const set = (change: StartOptions) => setOptions((now) => ({ ...now, ...change }));
  /** The choices, with the one on the card when the list lacks it. */
  const withOwn = (own: string | undefined, items: { value: string; label: string }[]) =>
    own && !items.some(({ value }) => value === own) ? [{ value: own, label: names[own] ?? own }, ...items] : items;
  const submit = () => {
    const known = { ...names };
    for (const { id: item, name } of [...templates, ...rubrics, ...skills]) known[item] = name;
    for (const memory of memories) known[memory.id] = oneLine(memory.content, 120);
    for (const task of choices.tasks) known[task.id] = task.title;
    // A branch is continued in a worktree, whatever was chosen before.
    onChoose({ options: cleanOptions(options.start_branch?.trim() ? { ...options, worktree: undefined } : options), names: known });
  };
  const branch = Boolean(options.start_branch?.trim());
  return (
    <form
      id={id}
      onSubmit={(event) => {
        event.preventDefault();
        submit();
      }}
    >
      <VStack gap={4}>
        <Selector
          label={t("agentAction.options.template")}
          description={t("agentAction.options.template.means")}
          value={options.template ?? ""}
          onChange={(template) => set({ template })}
          options={[
            { value: "", label: t("agentAction.options.template.none") },
            ...withOwn(options.template, templates.map(({ id: value, name: label }) => ({ value, label }))),
          ]}
          width="100%"
        />
        {library ? (
          <TaskContextPickers
            skills={skills}
            memories={memories}
            rubrics={rubrics}
            skillIds={options.skills ?? []}
            memoryIds={options.memories ?? []}
            rubricId={options.rubric ?? ""}
            onSkillIdsChange={(ids) => set({ skills: ids })}
            onMemoryIdsChange={(ids) => set({ memories: ids })}
            onRubricIdChange={(rubric) => set({ rubric })}
          />
        ) : null}
        <Selector
          label={t("newTaskDialog.dependency.label")}
          description={t("newTaskDialog.dependency.hint")}
          value={options.depends_on ?? ""}
          onChange={(task) => set({ depends_on: task })}
          options={[
            { value: "", label: t("agentAction.options.dependency.none") },
            ...withOwn(options.depends_on, choices.tasks.map(({ id: value, title: label }) => ({ value, label }))),
          ]}
          hasSearch
          searchPlaceholder={t("newTaskDialog.dependency.placeholder")}
          emptySearchText={t("newTaskDialog.dependency.none")}
          width="100%"
        />
        <TextInput
          label={t("agentAction.options.branch")}
          description={t("agentAction.options.branch.hint")}
          value={options.start_branch ?? ""}
          onChange={(value) => set({ start_branch: value })}
          hasSpellCheck={false}
          isOptional
        />
        <Selector
          label={t("agentAction.options.worktree")}
          description={branch ? t("agentAction.options.worktree.branch") : undefined}
          value={branch ? "own" : options.worktree === undefined ? "" : options.worktree ? "own" : "shared"}
          onChange={(value) => set({ worktree: value === "own" || value === "shared" ? WORKTREE[value] : undefined })}
          options={[
            { value: "", label: t("agentAction.options.worktree.default") },
            { value: "own", label: t("newTaskDialog.worktree.label") },
            { value: "shared", label: t("agentAction.options.worktree.shared") },
          ]}
          isDisabled={branch}
          width="100%"
        />
        <RunnerField
          label={t("newTaskDialog.runner.label")}
          description={t("newTaskDialog.runner.description")}
          inheritLabel={t("newTaskDialog.runner.inherit")}
          value={placementOfRunner(options.runner)}
          onChange={(placement) => set({ runner: runnerOfPlacement(placement) })}
        />
      </VStack>
    </form>
  );
}
