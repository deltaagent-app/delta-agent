import type { ReactNode } from "react";
import type { ModuleKey } from "../lib/api";
import { useMode } from "./ModeSwitch";
import { canOperate, useViewer } from "../lib/viewer";
import { useModules } from "../lib/modules";
import { KeyHint } from "./KeyHint";
import { t, tRich } from "../i18n";
import { formatList } from "../lib/format";

type Shortcut = {
  label: string;
  detail?: string;
  keys: string[];
  sequence?: boolean;
  /** Each key alone does it (j or k), rather than all of them at once. */
  either?: boolean;
  /** Listed only while this module is on in the project. */
  module?: ModuleKey;
};

function globalShortcuts(): Shortcut[] {
  return [
    { label: t("shortcutsSheet.global.newTask"), detail: t("shortcutsSheet.global.newTaskDetail"), keys: ["n"] },
    {
      label: t("shortcutsSheet.global.newIssue"),
      detail: t("shortcutsSheet.global.newIssueDetail"),
      keys: ["c"],
      module: "issues",
    },
    { label: t("shortcutsSheet.global.search"), detail: t("shortcutsSheet.global.searchDetail"), keys: ["⌘/Ctrl", "K"] },
    { label: t("shortcutsSheet.global.filter"), detail: t("shortcutsSheet.global.filterDetail"), keys: ["/"] },
    { label: t("shortcutsSheet.global.files"), detail: t("shortcutsSheet.global.filesDetail"), keys: ["f"] },
    { label: t("shortcutsSheet.global.help"), detail: t("shortcutsSheet.global.helpDetail"), keys: ["?"] },
    { label: t("shortcutsSheet.global.close"), detail: t("shortcutsSheet.global.closeDetail"), keys: ["Esc"] },
  ];
}

function goToShortcuts(): Shortcut[] {
  return [
    { label: t("nav.dashboard"), keys: ["g", "d"], sequence: true },
    { label: t("nav.tasks"), keys: ["g", "t"], sequence: true },
    { label: t("nav.bakeOffs"), keys: ["g", "c"], sequence: true, module: "bake_offs" },
    { label: t("nav.issues"), keys: ["g", "i"], sequence: true, module: "issues" },
    { label: t("nav.automations"), keys: ["g", "m"], sequence: true, module: "automations" },
    { label: t("nav.insights"), keys: ["g", "n"], sequence: true, module: "insights" },
    { label: t("nav.library"), keys: ["g", "l"], sequence: true, module: "library" },
    { label: t("nav.artifacts"), keys: ["g", "f"], sequence: true, module: "artifacts" },
    { label: t("nav.branches"), keys: ["g", "b"], sequence: true, module: "git_review" },
    { label: t("nav.pullRequests"), keys: ["g", "p"], sequence: true, module: "git_review" },
  ];
}

function listShortcuts(): Shortcut[] {
  return [
    { label: t("shortcutsSheet.lists.next"), keys: ["j"] },
    { label: t("shortcutsSheet.lists.previous"), keys: ["k"] },
    { label: t("shortcutsSheet.lists.open"), keys: ["↵"] },
    {
      label: t("shortcutsSheet.lists.move"),
      detail: t("shortcutsSheet.lists.moveDetail"),
      keys: ["Shift", "J/K"],
    },
  ];
}

function taskPageShortcuts(): Shortcut[] {
  return [
    { label: t("shortcutsSheet.task.edit"), keys: ["e"] },
    { label: t("shortcutsSheet.task.delete"), detail: t("shortcutsSheet.task.deleteDetail"), keys: ["d"] },
  ];
}

function issueShortcuts(): Shortcut[] {
  return [
    { label: t("shortcutsSheet.issues.next"), keys: ["j", "k"], either: true },
    {
      label: t("shortcutsSheet.issues.column"),
      detail: t("shortcutsSheet.issues.board"),
      keys: ["h", "l"],
      either: true,
    },
    {
      label: t("shortcutsSheet.issues.fields"),
      detail: t("shortcutsSheet.issues.fieldsDetail"),
      keys: ["s", "p", "a"],
      either: true,
    },
    { label: t("shortcutsSheet.issues.labels"), detail: t("shortcutsSheet.issues.labelsDetail"), keys: ["#"] },
    { label: t("shortcutsSheet.issues.move"), detail: t("shortcutsSheet.issues.moveDetail"), keys: ["Shift", "J/K"] },
    {
      label: t("shortcutsSheet.issues.moveColumn"),
      detail: t("shortcutsSheet.issues.board"),
      keys: ["Shift", "H/L"],
    },
    { label: t("shortcutsSheet.issues.newHere"), detail: t("shortcutsSheet.issues.newHereDetail"), keys: ["c"] },
    {
      label: t("shortcutsSheet.issues.editDescription"),
      detail: t("shortcutsSheet.issues.editDescriptionDetail"),
      keys: ["e"],
    },
  ];
}

/* Only the option numbers answer a dialog, and only on the task page. */
function dialogShortcuts(): Shortcut[] {
  return [
    { label: t("shortcutsSheet.dialog.pick"), detail: t("shortcutsSheet.dialog.pickDetail"), keys: ["1–9"] },
  ];
}

function composerShortcuts(): Shortcut[] {
  return [
    { label: t("shortcutsSheet.composer.send"), detail: t("shortcutsSheet.composer.sendDetail"), keys: ["⌘/Ctrl", "↵"] },
    { label: t("shortcutsSheet.composer.newLine"), keys: ["Shift", "↵"] },
  ];
}

/** The keys as one name for a screen reader: "g then d", "j or k", "Shift + J/K". */
function keysLabel(keys: string[], sequence?: boolean, either?: boolean): string {
  if (either) return formatList(keys, { type: "disjunction" });
  if (sequence) return keys.reduce((first, then) => t("shortcutsSheet.keys.sequence", { first, then }));
  return keys.join(" + ");
}

function Keys({
  keys,
  sequence,
  either,
}: {
  keys: string[];
  sequence?: boolean;
  either?: boolean;
}): ReactNode {
  const join = either ? t("shortcutsSheet.keys.or") : sequence ? t("shortcutsSheet.keys.then") : "+";
  return (
    <span className="shortcut-keys" aria-label={keysLabel(keys, sequence, either)}>
      {keys.map((key, index) => (
        <span className="shortcut-keys__step" key={`${key}-${index}`} aria-hidden="true">
          {index > 0 ? <span className="shortcut-keys__join">{join}</span> : null}
          <KeyHint>{key}</KeyHint>
        </span>
      ))}
    </span>
  );
}

function Group({ title, items }: { title: string; items: Shortcut[] }): ReactNode {
  return (
    <section className="shortcuts__group" aria-label={title}>
      <h3 className="shortcuts__title">{title}</h3>
      <ul className="shortcuts__list">
        {items.map((item) => (
          <li className="shortcut-row" key={item.label}>
            <span className="shortcut-row__text">
              <span className="shortcut-row__label">{item.label}</span>
              {item.detail ? <span className="shortcut-row__detail">{item.detail}</span> : null}
            </span>
            <Keys keys={item.keys} sequence={item.sequence} either={item.either} />
          </li>
        ))}
      </ul>
    </section>
  );
}

/** The shortcut sheet: Help's Keyboard shortcuts tab. */
export function ShortcutsSheet(): ReactNode {
  const modules = useModules();
  const { scope } = useMode();
  const { accountRole } = useViewer();
  if (scope !== "work") {
    const items: Shortcut[] = [
      { label: scope === "agent" ? t("agentHome.search") : t("mode.switchAgent"), keys: ["⌘/Ctrl", "K"] },
      { label: t("shortcutsSheet.global.help"), keys: ["?"] },
      { label: t("shortcutsSheet.global.close"), keys: ["Esc"] },
    ];
    if (scope === "agent" && canOperate(accountRole)) {
      items.unshift(
        { label: t("agentHome.new"), keys: ["n"] },
        { label: t("agentChat.shortcut.send"), keys: ["Enter"] },
        { label: t("agentChat.shortcut.newLine"), keys: ["Shift", "Enter"] },
        { label: t("agentChat.shortcut.stop"), keys: ["Esc"] },
        { label: t("agentChat.shortcut.discardRecording"), keys: ["Esc"] },
        { label: t("agentChat.shortcut.stopReading"), keys: ["Esc"] },
      );
    }
    return <Group title={scope === "agent" ? t("mode.agent") : t("setupWizard.label")} items={items} />;
  }
  const shown = (items: Shortcut[]) => items.filter((item) => !item.module || modules.on(item.module));
  return (
    <div className="shortcuts">
      <div className="shortcuts__column">
        <Group title={t("shortcutsSheet.group.anywhere")} items={shown(globalShortcuts())} />
        <Group title={t("shortcutsSheet.group.goTo")} items={shown(goToShortcuts())} />
        {modules.on("issues") ? (
          <Group title={t("shortcutsSheet.group.issues")} items={issueShortcuts()} />
        ) : null}
      </div>
      <div className="shortcuts__column">
        <Group title={t("shortcutsSheet.group.lists")} items={listShortcuts()} />
        <Group title={t("shortcutsSheet.group.task")} items={taskPageShortcuts()} />
        <Group title={t("shortcutsSheet.group.dialog")} items={dialogShortcuts()} />
        <Group title={t("shortcutsSheet.group.composer")} items={composerShortcuts()} />
        <p className="shortcuts__note">
          {tRich("shortcutsSheet.note", { key: <KeyHint>g</KeyHint> })}
        </p>
      </div>
    </div>
  );
}
