import { canOperate, useViewer } from "../lib/viewer";
import { useMemo, useState, type ReactNode } from "react";
import type { MemoryInput, Message, SkillInput, Task } from "../lib/api";
import { oneLine, repoName } from "../lib/format";
import { t } from "../i18n";
import { Icon, type IconName } from "./Icon";
import { MemoryDialog } from "./MemoryDialog";
import { SkillDialog } from "./SkillDialog";
import { DropdownMenu, type DropdownMenuItemData, type DropdownMenuOption, type DropdownMenuTriggerProps } from "@astryxdesign/core/DropdownMenu";
import { MoreMenu as AstryxMoreMenu } from "@astryxdesign/core/MoreMenu";

type SaveKind = "memory" | "skill";

/** A run control listed above the save targets in the task's "More" menu. */
export interface MenuAction {
  key: string;
  label: string;
  /** The line under the label; a node when it reads the clock. */
  hint?: ReactNode;
  icon: IconName;
  onSelect: () => void;
  disabled?: boolean;
  tone?: "danger";
}

function menuItem(action: MenuAction): DropdownMenuItemData {
  return {
    id: action.key,
    label: action.label,
    description: action.hint,
    icon: <Icon name={action.icon} size={14} />,
    onClick: action.onSelect,
    isDisabled: action.disabled,
    variant: action.tone === "danger" ? "destructive" : "default",
  };
}

/** Page header overflow, with destructive actions last. */
export function MoreMenu({
  actions,
  label = t("saveAsMenu.more.label"),
  alignment = "end",
  onOpenChange,
}: {
  actions: MenuAction[];
  label?: string;
  /** "start" for a menu near the left edge of what it is about. */
  alignment?: "start" | "end";
  onOpenChange?: (open: boolean) => void;
}): ReactNode {
  const safe = actions.filter((action) => action.tone !== "danger");
  const danger = actions.filter((action) => action.tone === "danger");
  const items: DropdownMenuOption[] = safe.map(menuItem);
  if (safe.length && danger.length) items.push({ type: "divider" });
  items.push(...danger.map(menuItem));
  return <AstryxMoreMenu label={label} items={items} size="sm" alignment={alignment} onOpenChange={onOpenChange} />;
}

/**
 * The task header's overflow: secondary run controls first, then "save this
 * run as" targets. Arrow keys move between items; Esc returns to the trigger.
 *
 * `sheet` is the phone's form: a bottom sheet behind a trigger of the bar's
 * own, with more rows after these. Its `bar` gets the menu and draws the bar
 * around it, so the dialogs stay outside the bar and its navy scope.
 */
export function SaveAsMenu({
  task,
  messages,
  actions = [],
  sheet,
}: {
  task: Task;
  messages: Message[];
  actions?: MenuAction[];
  sheet?: {
    trigger: (props: DropdownMenuTriggerProps) => ReactNode;
    more: DropdownMenuOption[];
    bar: (menu: ReactNode) => ReactNode;
  };
}): ReactNode {
  const operates = canOperate(useViewer().role);
  const [open, setOpen] = useState(false);
  const [dialog, setDialog] = useState<SaveKind | null>(null);

  const lastAssistantText = useMemo(() => {
    for (let index = messages.length - 1; index >= 0; index -= 1) {
      const message = messages[index];
      if (message.role !== "assistant" || message.kind !== "text" || message.partial) continue;
      const text = message.content.trim();
      if (text) return text;
    }
    return "";
  }, [messages]);

  const prompt = task.prompt.trim() || task.title;
  const skillInstructions =
    lastAssistantText && lastAssistantText.length > prompt.length
      ? lastAssistantText
      : prompt;

  const skillTags = useMemo(() => {
    const tags = [repoName(task.repo_path)];
    return [...new Set(tags.filter(Boolean))];
  }, [task.repo_path]);

  const memoryInitial: Partial<MemoryInput> = {
    content: prompt,
    category: "project",
    importance: 3,
    scope: "global",
    source: "manual",
  };

  const skillInitial: Partial<SkillInput> = {
    name: task.title,
    description: oneLine(prompt, 180),
    instructions: skillInstructions,
    tags: skillTags,
  };

  const items: DropdownMenuOption[] = [
    ...actions.map(menuItem),
    ...(operates && actions.length ? [{ type: "divider" } as const] : []),
    ...(operates ? [{
      type: "section",
      title: t("saveAsMenu.section"),
      items: [
        {
          label: t("saveAsMenu.memory.label"),
          description: t("saveAsMenu.memory.description"),
          icon: <Icon name="pin" size={14} />,
          onClick: () => setDialog("memory"),
        },
        {
          label: t("saveAsMenu.skill.label"),
          description: t("saveAsMenu.skill.description"),
          icon: <Icon name="library" size={14} />,
          onClick: () => setDialog("skill"),
        },
      ],
    } satisfies DropdownMenuOption] : []),
    ...(sheet?.more.length ? [{ type: "divider" } as const, ...sheet.more] : []),
  ];

  if (!items.length) return sheet ? sheet.bar(null) : null;

  return (
    <>
      {sheet ? sheet.bar(
        <DropdownMenu
          aria-label={t("saveAsMenu.button.label")}
          isMenuOpen={open}
          onOpenChange={setOpen}
          presentation="bottom-sheet"
          renderTrigger={sheet.trigger}
          items={items}
        />,
      ) : (
        <DropdownMenu
          isMenuOpen={open}
          onOpenChange={setOpen}
          alignment="end"
          menuWidth={320}
          menuMaxHeight={480}
          hasChevron={false}
          button={{
            label: t("saveAsMenu.button.label"),
            variant: "ghost",
            size: "sm",
            className: "detail-action",
            icon: <Icon name="kebab" size={14} />,
            children: <span className="detail-action__label">{t("saveAsMenu.button.label")}</span>,
            tooltip: t("saveAsMenu.button.tooltip"),
          }}
          items={items}
        />
      )}

      {dialog === "memory" ? (
        <MemoryDialog
          memory={null}
          initial={memoryInitial}
          successAction={{ to: "/library?tab=memories", label: t("saveAsMenu.openMemories") }}
          onClose={() => setDialog(null)}
          onSaved={() => setDialog(null)}
        />
      ) : null}

      {dialog === "skill" ? (
        <SkillDialog
          skill={null}
          initial={skillInitial}
          successAction={{ to: `/library?tab=skills&q=${encodeURIComponent(task.title)}`, label: t("saveAsMenu.openSkills") }}
          onClose={() => setDialog(null)}
          onSaved={() => setDialog(null)}
        />
      ) : null}
    </>
  );
}
