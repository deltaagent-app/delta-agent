import { useRef, useState, type ReactNode } from "react";
import { Button } from "@astryxdesign/core/Button";
import { ErrorText } from "../../components/ErrorText";
import { t } from "../../i18n";
import { ApiError, deleteAgentNote, type AgentAction } from "../../lib/api";
import { NoteProject, useThreadNotes } from "./AgentNotes";
import type { ActionWords } from "./IssueChange";

/*
 * The card and the line of save_note: what an agent wants to remember, and
 * what it saved (internal/orchestrator/thread_note_actions.go).
 * AgentActions.tsx holds what every action's card shares.
 */

export const isNoteAction = (action: AgentAction) => action.name === "save_note";

/** The words of save_note; undefined for any other action. */
export function noteActionWords(action: AgentAction): ActionWords | undefined {
  if (!isNoteAction(action)) return undefined;
  return {
    ask: t("agentAction.saveNote.ask"),
    accept: t("agentAction.saveNote.accept"),
    running: t("agentAction.saveNote.running"),
    failed: t("agentAction.saveNote.failed"),
    rejected: t("agentAction.saveNote.rejected"),
  };
}

/** The whole note: accepting saves exactly this. */
export function AskedNote({ action }: { action: AgentAction }): ReactNode {
  return (
    <div className="agent-file__shared-body">
      <p className="agent-notes__text">{typeof action.input.text === "string" ? action.input.text : ""}</p>
    </div>
  );
}

/** A saved note as it is now, with a way to undo it; or that it was deleted. */
export function SavedNote({ action: { note }, onChanged }: { action: AgentAction; onChanged: () => void }): ReactNode {
  const thread = useThreadNotes();
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState<unknown>(null);
  const line = useRef<HTMLDivElement>(null);
  const undo = async () => {
    if (!note || !thread) return;
    setBusy(true);
    setError(null);
    try {
      await deleteAgentNote(thread.agent, note.id);
    } catch (failure) {
      // Deleted in another tab: the thread shows it.
      if (!(failure instanceof ApiError && failure.status === 404)) {
        setError(failure);
        setBusy(false);
        return;
      }
    }
    line.current?.focus();
    onChanged();
    setBusy(false);
  };
  return (
    <div className="agent-notes__saved" ref={line} tabIndex={-1}>
      <p className="agent-filed__item">
        <span className="lamp" data-status={note ? "done" : "stopped"} aria-hidden="true" />
        <span className="agent-action__line">{note ? t("agentAction.saveNote.done") : t("agentAction.saveNote.gone")}</span>
        {note ? <NoteProject note={note} /> : null}
      </p>
      {note ? <p className="agent-notes__text">{note.text}</p> : null}
      {error ? <p className="agent-action__error" role="alert"><ErrorText error={error} /></p> : null}
      {thread ? (
        <span className="agent-notes__buttons">
          {note && thread.writable ? (
            <Button label={t("agentAction.saveNote.undo")} size="sm" variant="secondary" isDisabled={busy} isLoading={busy} onClick={() => void undo()} />
          ) : null}
          <Button label={t("agentNotes.open")} size="sm" variant="ghost" aria-haspopup="dialog" onClick={thread.open} />
        </span>
      ) : null}
    </div>
  );
}
