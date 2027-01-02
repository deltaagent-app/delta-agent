import { Banner } from "@astryxdesign/core/Banner";
import { Button } from "@astryxdesign/core/Button";
import { CheckboxInput } from "@astryxdesign/core/CheckboxInput";
import { Selector } from "@astryxdesign/core/Selector";
import { TextArea } from "@astryxdesign/core/TextArea";
import { useId, useRef, useState, type ReactNode } from "react";
import { useApi } from "../hooks/useApi";
import { toast } from "../hooks/useToasts";
import { t } from "../i18n";
import {
  ApiError,
  errorMessage,
  moveProjectSandbox,
  previewSandboxMove,
  type HealthCheck,
  type Project,
  type SandboxChange,
  type HostNote,
  type SandboxPreview,
  type SandboxState,
} from "../lib/api";
import { PlainButton } from "../lib/astryx";
import { agentLabel, formatDateTime } from "../lib/format";
import { changeName, effectText, groupTitle } from "../lib/sandboxMove";
import { changeGroups, changeKey, fullOnHost, hasMode, openChoices, storedMode } from "../lib/sandboxPlan";
import { Dialog } from "./Dialog";
import { ErrorText } from "./ErrorText";
import { CheckCard } from "./HealthPanel";
import { Icon } from "./Icon";
import { permissionModeLabel, sandboxModeOptions, usePermissionModes } from "./PermissionModeField";

/** The longest note the server takes (maxHostNote). */
const MAX_NOTE = 500;

/** A mode in the words of where the project is then. */
function ModeName({ change, mode, sandboxed }: { change: SandboxChange; mode: string; sandboxed: boolean }): ReactNode {
  const { data: catalogue } = usePermissionModes();
  const stored = storedMode(change.kind, mode);
  return <>{stored ? permissionModeLabel(catalogue, stored, sandboxed) : t("sandboxMove.mode.inherits")}</>;
}

/** Every value of a change: what it is now, what it becomes, and what that means. */
export function SandboxChanges({ changes, from, to, chosen, onChoose, missing, disabled = false }: {
  changes: SandboxChange[];
  from: string;
  to: string;
  /** The modes picked so far, by changeKey; without onChoose the rows only read. */
  chosen?: Record<string, string>;
  onChoose?: (key: string, mode: string) => void;
  /** Mark the rows that still need a mode. */
  missing?: boolean;
  disabled?: boolean;
}): ReactNode {
  const id = useId();
  return (
    <div className="sandbox-changes">
      {changeGroups(changes).map((group) => (
        <section key={group.kind} aria-labelledby={`${id}-${group.kind}`}>
          <h3 className="sandbox-changes__title" id={`${id}-${group.kind}`}>{groupTitle(group.kind)}</h3>
          <ul className="sandbox-changes__list">
            {group.changes.map((change) => {
              const key = changeKey(change);
              const name = changeName(change);
              const picks = change.choose && onChoose;
              return (
                <li key={key} className="sandbox-changes__row">
                  <div className="sandbox-changes__what">
                    <p className="sandbox-changes__name">
                      {change.kind === "rule" ? <code>{name}</code> : name}
                      {change.off ? <span className="archived-badge">{t("sandboxMove.row.off")}</span> : null}
                    </p>
                    {hasMode(change) ? (
                      <p className="sandbox-changes__modes">
                        <span className="sandbox-changes__from">
                          <span className="sr-only">{t("sandboxMove.row.now")} </span>
                          <ModeName change={change} mode={change.from} sandboxed={from === "sandbox"} />
                        </span>
                        {picks || (!change.from && !change.to && change.effect === "inherits") ? null : (
                          <>
                            <Icon name="arrow-right" size={12} />
                            <strong>
                              <span className="sr-only">{t("sandboxMove.row.next")} </span>
                              <ModeName change={change} mode={change.to} sandboxed={to === "sandbox"} />
                            </strong>
                          </>
                        )}
                      </p>
                    ) : null}
                  </div>
                  <div className="sandbox-changes__means">
                    <p>{effectText(change, !onChoose)}</p>
                    {picks ? (
                      <Selector
                        label={t("sandboxMove.choose.label", { name })}
                        isLabelHidden
                        placeholder={t("sandboxMove.choose.placeholder")}
                        value={chosen?.[key] ?? ""}
                        onChange={(mode) => onChoose(key, mode)}
                        options={sandboxModeOptions()}
                        isDisabled={disabled}
                        isRequired
                        status={missing && !chosen?.[key] ? { type: "error", message: t("sandboxMove.choose.missing") } : undefined}
                      />
                    ) : null}
                  </div>
                </li>
              );
            })}
          </ul>
        </section>
      ))}
    </div>
  );
}

/** What an admin wrote about a project on the host, and who and when. */
export function HostNoteFacts({ note }: { note: HostNote }): ReactNode {
  return (
    <>
      <q className="host-note__text">{note.note}</q>{" "}
      <span className="meta-row__note">
        {t("sandboxMove.note.by", { who: note.by || t("sandboxMove.someone"), date: formatDateTime(note.at) })}
      </span>
    </>
  );
}

/** What the dialog is for: going to one of the two places, or the note of a project that stays on the host. */
type Task = SandboxState | "note";

function wordsOf(task: Task, name: string): { title: string; intro: string; confirm: string; done: string } {
  switch (task) {
    case "sandbox":
      return {
        title: t("sandboxMove.title.sandbox", { name }), intro: t("sandboxMove.intro.sandbox"),
        confirm: t("sandboxMove.confirm.sandbox"), done: t("sandboxMove.done.sandbox", { name }),
      };
    case "host":
      return {
        title: t("sandboxMove.title.host", { name }), intro: t("sandboxMove.intro.host"),
        confirm: t("sandboxMove.confirm.host"), done: t("sandboxMove.done.host", { name }),
      };
    case "note":
      return {
        title: t("sandboxMove.title.note", { name }), intro: t("sandboxMove.intro.note"),
        confirm: t("sandboxMove.confirm.note"), done: t("sandboxMove.done.note", { name }),
      };
  }
}

/** The finding as it is, without the fixes the server would carry out: those are in Settings. */
function EngineFinding({ engine }: { engine: HealthCheck }): ReactNode {
  const check = engine.fix ? { ...engine, fix: { ...engine.fix, action: undefined } } : engine;
  return <CheckCard check={check} busy={false} running={false} onFix={() => undefined} compact />;
}

/**
 * Everything that changes when a project goes to the sandbox or to the host,
 * with what the admin settles in the same step. For a project that is on the
 * host already it only takes another note.
 * The server makes the change from the plan shown here and refuses it once
 * something changed since; the dialog then shows the new plan, and the admin
 * confirms again.
 */
export function SandboxMoveDialog({ project, to, onClose, onMoved }: {
  project: Project;
  to: SandboxState;
  onClose: () => void;
  onMoved: (project: Project) => void;
}): ReactNode {
  const preview = useApi((signal) => previewSandboxMove(project.id, to, signal), [project.id, to]);
  const [chosen, setChosen] = useState<Record<string, string>>({});
  const [trust, setTrust] = useState<Record<string, boolean>>({});
  const [accept, setAccept] = useState(false);
  /** The note as typed; until then the one it has, or had there before. */
  const [typed, setTyped] = useState<string | null>(null);
  const [tried, setTried] = useState(false);
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState<string | null>(null);
  const [stale, setStale] = useState(false);
  const body = useRef<HTMLDivElement>(null);
  const plan = preview.data;
  const open = plan ? openChoices(plan.changes, chosen) : [];
  const words = wordsOf(to === "host" && !project.sandbox ? "note" : to, project.name);
  const noteOnly = to === "host" && !project.sandbox;
  const earlier = (plan?.note ?? plan?.restores)?.note ?? "";
  const note = typed ?? earlier;
  const full = plan ? fullOnHost(plan) : 0;

  const confirm = async () => {
    if (!plan || busy || preview.refreshing || plan.blocked) return;
    setTried(true);
    setError(null);
    if (noteOnly && note.trim() === earlier) {
      onClose();
      return;
    }
    if (open.length) {
      // The first answer that is missing takes the focus.
      window.setTimeout(() => {
        const field = body.current?.querySelector<HTMLElement>('[aria-invalid="true"]');
        field?.scrollIntoView({ block: "center" });
        field?.focus();
      }, 0);
      return;
    }
    setBusy(true);
    try {
      const moved = await moveProjectSandbox(project.id, {
        to,
        revision: plan.revision,
        choices: plan.changes
          .filter((change) => change.choose)
          .map((change) => ({ kind: change.kind, id: change.id ?? "", mode: chosen[changeKey(change)] })),
        // Untouched, the one from before comes back with who wrote it.
        ...(to === "host" && note.trim() !== earlier ? { note: note.trim() } : {}),
        ...(accept && plan.claude_warning && !plan.claude_warning.accepted_at ? { accept_claude_warning: true } : {}),
        trust: (plan.trust ?? []).filter((ask) => !ask.trusted && trust[ask.agent]).map((ask) => ask.agent),
      });
      toast.success(words.done);
      onMoved(moved);
    } catch (cause) {
      const changed = cause instanceof ApiError && cause.status === 409;
      setStale(changed);
      setError(changed ? null : errorMessage(cause));
      if (changed) preview.refresh();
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
      title={words.title}
      description={words.intro}
      width={noteOnly ? 560 : 760}
      footer={
        <>
          <Button label={t("common.cancel")} variant="ghost" onClick={onClose} isDisabled={busy} />
          <Button
            label={busy ? t("sandboxMove.moving") : words.confirm}
            variant="primary"
            onClick={() => void confirm()}
            isLoading={busy}
            isDisabled={!plan || plan.blocked || preview.refreshing}
          />
        </>
      }
    >
      <div className="sandbox-move" ref={body}>
        {stale ? <Banner status="warning" title={t("sandboxMove.stale.title")} description={t("sandboxMove.stale.description")} /> : null}
        {error ? <p className="form-error-banner" role="alert"><ErrorText message={error} /></p> : null}
        {preview.error ? (
          <div className="inline-banner inline-banner--error" role="alert">
            <Icon name="warning" size={14} />
            <span><ErrorText error={preview.error} /></span>
            <PlainButton label={t("common.retry")} className="link-button" onClick={preview.refresh} />
          </div>
        ) : null}
        {!plan && !preview.error ? <p className="form-hint" role="status">{t("sandboxMove.loading")}</p> : null}
        {plan ? (
          <>
            {plan.engine && plan.engine.status !== "ok" ? (
              <section className="sandbox-move__engine" aria-label={t("sandboxMove.engine.title")}>
                <p className="sandbox-move__lead">
                  {plan.blocked ? t("sandboxMove.engine.blocked") : t("sandboxMove.engine.unsure")}
                </p>
                <EngineFinding engine={plan.engine} />
              </section>
            ) : null}
            {full ? (
              <Banner status="warning" title={t("sandboxMove.full.title")} description={t("sandboxMove.full.description", { count: full })} />
            ) : null}
            {to === "host" ? (
              <TextArea
                label={t("sandboxMove.note.label")}
                description={t("sandboxMove.note.description")}
                value={note}
                onChange={(value) => setTyped(value.slice(0, MAX_NOTE))}
                rows={2}
                isOptional
                isDisabled={busy}
              />
            ) : null}
            {noteOnly ? null : <p className="sandbox-move__lead">{t("sandboxMove.tasks", { queued: plan.queued, live: plan.live })}</p>}
            {plan.changes.length ? (
              <SandboxChanges
                changes={plan.changes}
                from={plan.from}
                to={plan.to}
                chosen={chosen}
                onChoose={(key, mode) => setChosen((now) => ({ ...now, [key]: mode }))}
                missing={tried}
                disabled={busy}
              />
            ) : noteOnly ? null : (
              <p className="form-hint">{t("sandboxMove.none")}</p>
            )}
            <Settle plan={plan} accept={accept} onAccept={setAccept} trust={trust} onTrust={(agent, on) => setTrust((now) => ({ ...now, [agent]: on }))} disabled={busy} />
            {plan.from === "sandbox" ? (
              <section className="sandbox-move__stays">
                <h3 className="sandbox-changes__title">{t("sandboxMove.stays.title")}</h3>
                <ul>
                  <li>{t("sandboxMove.stays.running")}</li>
                  <li>{t("sandboxMove.stays.settings")}</li>
                  <li>{t("sandboxMove.stays.warning")}</li>
                </ul>
              </section>
            ) : null}
          </>
        ) : null}
      </div>
    </Dialog>
  );
}

/** What would otherwise stop each first task in the sandbox: an admin may settle it with the move. */
function Settle({ plan, accept, onAccept, trust, onTrust, disabled }: {
  plan: SandboxPreview;
  accept: boolean;
  onAccept: (on: boolean) => void;
  trust: Record<string, boolean>;
  onTrust: (agent: string, on: boolean) => void;
  disabled: boolean;
}): ReactNode {
  const warning = plan.claude_warning;
  const asks = plan.trust ?? [];
  if (!warning && !asks.length) return null;
  return (
    <section className="sandbox-move__settle" role="group" aria-label={t("sandboxMove.settle.title")}>
      <h3 className="sandbox-changes__title">{t("sandboxMove.settle.title")}</h3>
      <p className="form-hint">{t("sandboxMove.settle.note")}</p>
      {warning ? (
        <CheckboxInput
          size="sm"
          className="checkbox-row"
          label={t("sandboxMove.warning.label")}
          description={warning.accepted_at
            ? t("agentNotices.accepted", { name: warning.accepted_by || t("sandboxMove.someone"), date: formatDateTime(warning.accepted_at) })
            : t("sandboxMove.warning.description")}
          value={Boolean(warning.accepted_at) || accept}
          onChange={onAccept}
          isDisabled={disabled || Boolean(warning.accepted_at)}
        />
      ) : null}
      {asks.map((ask) => (
        <CheckboxInput
          key={ask.agent}
          size="sm"
          className="checkbox-row"
          label={t("sandboxMove.trust.label", { agent: agentLabel(ask.agent), path: ask.path })}
          description={ask.trusted ? t("sandboxMove.trust.already") : t("sandboxMove.trust.description")}
          value={ask.trusted || Boolean(trust[ask.agent])}
          onChange={(on) => onTrust(ask.agent, on)}
          isDisabled={disabled || ask.trusted}
        />
      ))}
    </section>
  );
}
