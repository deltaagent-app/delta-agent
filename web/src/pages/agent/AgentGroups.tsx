import { useEffect, useId, useRef, useState, type FormEvent, type ReactNode } from "react";
import { Banner } from "@astryxdesign/core/Banner";
import { Button } from "@astryxdesign/core/Button";
import { MultiSelector } from "@astryxdesign/core/MultiSelector";
import { VStack } from "@astryxdesign/core/VStack";
import { ConfirmDialog } from "../../components/ConfirmDialog";
import { Dialog } from "../../components/Dialog";
import { Icon } from "../../components/Icon";
import { MoreMenu } from "../../components/SaveAsMenu";
import type { CollapsedGroups } from "../../hooks/useCollapsedGroups";
import { t } from "../../i18n";
import { groupAgents, MAX_AGENT_GROUP_NAME } from "../../lib/agentGroups";
import {
  createThreadAgentGroup, deleteThreadAgentGroup, errorMessage, updateThreadAgentGroup, type ThreadAgent, type ThreadAgentGroup,
} from "../../lib/api";
import { TextInput } from "../../lib/astryx";
import { NeedsCount, type AgentRow } from "./ThreadAgents";

/* The groups of agents in Agent mode's sidebar, and the dialogs that make,
   change and delete a group of the person's own. */

/** What a dialog saved, and the element that opened it. */
export interface SavedInDialog {
  agent?: string;
  group?: string;
  opener: Element | null;
}

export function AgentGroups({
  agents,
  groups,
  filter,
  needs,
  writable,
  saved,
  folded,
  row,
  onEditGroup,
  onDeleteGroup,
  onMoveGroup,
}: {
  agents: readonly ThreadAgent[];
  groups: readonly ThreadAgentGroup[];
  /** The agent the inbox is filtered to; null for none. */
  filter: string | null;
  /** How many threads of these agents need the person. */
  needs: (ids: readonly string[]) => number;
  writable: boolean;
  /** What a dialog just saved: a new object each time. */
  saved: SavedInDialog | null;
  folded: CollapsedGroups;
  row: AgentRow;
  onEditGroup: (group: ThreadAgentGroup) => void;
  onDeleteGroup: (group: ThreadAgentGroup) => void;
  /** Resolves once the group has its new place, from 0; false when it failed. */
  onMoveGroup: (group: ThreadAgentGroup, position: number) => Promise<boolean>;
}): ReactNode {
  const baseId = useId();
  const region = useRef<HTMLDivElement>(null);
  const [moved, setMoved] = useState<{ key: string; text: string } | null>(null);
  const [moving, setMoving] = useState(false);
  const shown = groupAgents(agents, groups);
  const filteredName = agents.find((agent) => agent.id === filter)?.name;

  // A long list opens at the chosen agent.
  useEffect(() => {
    region.current?.querySelector('[aria-pressed="true"]')?.scrollIntoView({ block: "nearest" });
  }, []);

  // Moving a group moves its element, which drops the focus of its menu.
  useEffect(() => {
    if (!moved) return;
    const menu = region.current?.querySelector<HTMLElement>(`[data-group="${moved.key}"] .agent-groups__menu button`);
    menu?.scrollIntoView({ block: "nearest" });
    menu?.focus();
  }, [moved]);

  // Saving can take away the row the dialog was opened from: the focus goes
  // to where that agent or group is now. An opener that is still there gets
  // it back from the dialog.
  useEffect(() => {
    if (!saved || saved.opener?.isConnected) return;
    region.current?.querySelector<HTMLElement>(
      saved.agent ? `[data-agent="${saved.agent}"] button` : `[data-group="group:${saved.group}"] .agent-groups__menu button`,
    )?.focus();
  }, [saved]);

  const move = async (group: ThreadAgentGroup, position: number) => {
    if (moving) return;
    setMoving(true);
    if (await onMoveGroup(group, position)) {
      setMoved({
        key: `group:${group.id}`,
        text: t("agentGroups.moved", { name: group.name, position: position + 1, count: groups.length }),
      });
    }
    setMoving(false);
  };

  return (
    <div className="agent-groups" ref={region}>
      {shown.map((group, index) => {
        // Without groups of the person's own, the agents are just a list.
        if (!groups.length) return <ul key={group.key} className="agent-threads__list">{group.agents.map(row)}</ul>;
        const open = !folded.collapsed.has(group.key);
        const name = group.kind === "custom" ? group.group.name : t("agentGroups.other");
        const holds = !open && group.agents.some((agent) => agent.id === filter);
        const bodyId = `${baseId}-${index}`;
        return (
          <section key={group.key} className="agent-groups__group" data-group={group.key} aria-labelledby={`${bodyId}-name`}>
            <div className="agent-groups__head">
              <h3 className="agent-groups__heading">
                <button
                  type="button"
                  className="agent-groups__toggle"
                  aria-expanded={open}
                  aria-controls={open ? bodyId : undefined}
                  data-holds={holds || undefined}
                  onClick={(event) => {
                    folded.toggle(group.key);
                    // Opened at the end of the region, it would unfold out of sight.
                    const section = event.currentTarget.closest("section");
                    if (!open) requestAnimationFrame(() => section?.scrollIntoView({ block: "nearest" }));
                  }}
                >
                  <Icon name="chevron-right" size={11} />
                  <span className="agent-groups__name" id={`${bodyId}-name`} title={name}>{name}</span>
                  {holds ? (
                    <span className="agent-groups__held">
                      <span className="sr-only">{t("agentGroups.holds")} </span>
                      {filteredName}
                    </span>
                  ) : null}
                  {open ? null : <NeedsCount count={needs(group.agents.map((agent) => agent.id))} />}
                  {group.agents.length ? (
                    <span className="agent-groups__count">
                      <span aria-hidden="true">{group.agents.length}</span>
                      <span className="sr-only">{t("agentGroups.count.agents", { count: group.agents.length })}</span>
                    </span>
                  ) : null}
                </button>
              </h3>
              {group.kind === "custom" && writable ? (
                <span className="agent-groups__menu">
                  <MoreMenu
                    label={t("agentGroups.menu", { name })}
                    actions={[
                      { key: "edit", label: t("agentGroups.edit"), icon: "edit", onSelect: () => onEditGroup(group.group) },
                      { key: "up", label: t("agentGroups.moveUp"), icon: "chevron-up", disabled: index === 0, onSelect: () => void move(group.group, index - 1) },
                      { key: "down", label: t("agentGroups.moveDown"), icon: "chevron-down", disabled: index === groups.length - 1, onSelect: () => void move(group.group, index + 1) },
                      { key: "delete", label: t("agentGroups.delete"), icon: "trash", tone: "danger", onSelect: () => onDeleteGroup(group.group) },
                    ]}
                  />
                </span>
              ) : null}
            </div>
            {open ? (
              <ul id={bodyId} className="agent-threads__list" aria-labelledby={`${bodyId}-name`}>
                {group.agents.length ? group.agents.map(row) : group.kind === "custom" && writable ? (
                  <li>
                    <button
                      type="button"
                      className="agent-groups__entry"
                      aria-label={t("agentGroups.fill", { name })}
                      title={t("agentGroups.fill", { name })}
                      aria-haspopup="dialog"
                      onClick={() => onEditGroup(group.group)}
                    >
                      <Icon name="plus" size={11} />
                      <span>{t("agentGroups.fill.short")}</span>
                    </button>
                  </li>
                ) : <li className="agent-groups__none">{t("agentGroups.none")}</li>}
              </ul>
            ) : null}
          </section>
        );
      })}
      <p className="sr-only" role="status">{moved?.text}</p>
    </div>
  );
}

/** Makes a group of the person's own, or changes its name and agents. */
export function AgentGroupDialog({ group, groups, agents, onClose, onSaved }: {
  /** The group to change; absent for a new one. */
  group?: ThreadAgentGroup;
  /** All of the person's groups: an agent that is chosen leaves its own. */
  groups: readonly ThreadAgentGroup[];
  agents: readonly ThreadAgent[];
  onClose: () => void;
  onSaved: (group: ThreadAgentGroup, created: boolean) => void;
}): ReactNode {
  const formId = useId();
  const [name, setName] = useState(group?.name ?? "");
  // Null until the person changes them, so a rename leaves the agents alone.
  const [members, setMembers] = useState<string[] | null>(null);
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState<string | null>(null);
  const submit = async (event: FormEvent) => {
    event.preventDefault();
    if (busy || !name.trim()) return;
    setBusy(true);
    setError(null);
    try {
      const input = { name, ...(members ? { agent_ids: members } : {}) };
      onSaved(group ? await updateThreadAgentGroup(group.id, input) : await createThreadAgentGroup(input), !group);
    } catch (failure) {
      setError(errorMessage(failure));
      setBusy(false);
    }
  };
  return (
    <Dialog
      open
      onClose={onClose}
      title={group ? group.name : t("agentGroups.new")}
      description={t("agentGroups.dialog.description")}
      width={520}
      footer={
        <>
          <Button label={t("common.cancel")} variant="ghost" isDisabled={busy} onClick={onClose} />
          <Button
            label={busy ? t("common.saving") : group ? t("common.save") : t("agentGroups.create")}
            variant="primary"
            type="submit"
            form={formId}
            isDisabled={busy || !name.trim()}
          />
        </>
      }
    >
      <form id={formId} onSubmit={(event) => void submit(event)} noValidate>
        <VStack gap={5}>
          <TextInput label={t("agentGroups.name")} value={name} onChange={setName} maxLength={MAX_AGENT_GROUP_NAME} isDisabled={busy} hasAutoFocus />
          <MultiSelector
            label={t("threadAgents.title")}
            description={t("agentGroups.agents.hint")}
            placeholder={t("agentGroups.agents.placeholder")}
            options={agents.map((agent) => {
              const label = agent.owner ? t("agentGroups.agents.shared", { name: agent.name, owner: agent.owner }) : agent.name;
              const now = groups.find((other) => other.id !== group?.id && other.agent_ids.includes(agent.id));
              return { value: agent.id, label: now ? t("agentGroups.agents.in", { name: label, group: now.name }) : label };
            })}
            value={members ?? group?.agent_ids ?? []}
            onChange={setMembers}
            triggerDisplay="labels"
            hasSearch
            searchPlaceholder={t("agentGroups.agents.search")}
            emptySearchText={t("agentGroups.agents.noMatch")}
            emptyText={t("agentGroups.agents.empty")}
            presentation="adaptive"
            width="100%"
            isDisabled={busy}
          />
          {error ? <Banner status="error" title={error} /> : null}
        </VStack>
      </form>
    </Dialog>
  );
}

export function DeleteAgentGroup({ group, onClose, onDeleted }: {
  group: ThreadAgentGroup;
  onClose: () => void;
  onDeleted: () => void;
}): ReactNode {
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState<string | null>(null);
  return (
    <ConfirmDialog
      open
      title={t("threadAgents.delete.title", { name: group.name })}
      description={t("agentGroups.delete.description", { count: group.agent_ids.length })}
      confirmLabel={t("agentGroups.delete")}
      tone="danger"
      busy={busy}
      error={error}
      onConfirm={() => {
        setBusy(true);
        setError(null);
        deleteThreadAgentGroup(group.id).then(onDeleted, (failure: unknown) => {
          setError(errorMessage(failure));
          setBusy(false);
        });
      }}
      onClose={onClose}
    />
  );
}
