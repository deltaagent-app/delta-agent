import { useEffect, useRef, useState, type ReactNode } from "react";
import { CheckboxInput } from "@astryxdesign/core/CheckboxInput";
import { ConfirmDialog } from "../../components/ConfirmDialog";
import { toast } from "../../hooks/useToasts";
import { t } from "../../i18n";
import { ApiError, deleteThread, errorMessage, type AgentThreadView } from "../../lib/api";

/** The projects this thread's agent is cloning now; deleting the thread stops them. */
function runningClones(thread: AgentThreadView): { id: string; title: string }[] {
  return thread.messages.flatMap(({ actions = [], plans = [] }) => [
    ...actions.filter(({ state, clone_job }) => state === "running" && clone_job),
    ...plans.filter(({ clone_job }) => clone_job).map(({ id, new_project }) => ({ id, title: new_project?.name ?? "" })),
  ]);
}

/**
 * The one way to delete a thread: every place that offers it calls `ask`, and
 * the question is `dialog`. The notes made in the thread go with it, unless
 * the person keeps them. `busy` stays true once the thread is gone, so a read that finds it
 * missing meanwhile is not news to the person who deleted it.
 */
export function useDeleteThread(
  thread: AgentThreadView | null,
  /** The thread is gone. `here` is false when the person left it meanwhile. */
  onDeleted: (id: string, here: boolean) => void,
): { ask: () => void; busy: boolean; dialog: ReactNode } {
  // Kept from the moment of asking: a read may lose the thread before the
  // delete is answered, and the question stays until it is.
  const [asked, setAsked] = useState<AgentThreadView | null>(null);
  const [withNotes, setWithNotes] = useState(true);
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState<string | null>(null);
  const here = useRef(true);
  useEffect(() => {
    here.current = true;
    return () => {
      here.current = false;
    };
  }, []);
  const live = thread ?? asked;
  const clones = asked && live ? runningClones(live) : [];
  const notes = live?.notes_made ?? 0;
  const remove = async (id: string) => {
    if (busy) return;
    setBusy(true);
    setError(null);
    try {
      await deleteThread(id, notes > 0 && withNotes);
    } catch (failure) {
      // Deleted elsewhere, or by a request whose answer was lost: it is gone.
      if (!(failure instanceof ApiError && failure.status === 404)) {
        if (!here.current) toast.error(errorMessage(failure));
        setError(errorMessage(failure));
        setBusy(false);
        return;
      }
    }
    toast.success(t("agentChat.delete.done"));
    onDeleted(id, here.current);
  };
  return {
    ask: () => setAsked(thread),
    busy,
    dialog: asked ? (
      <ConfirmDialog
        open
        title={t("threadAgents.delete.title", { name: asked.title })}
        description={t("agentChat.delete.text")}
        confirmLabel={t("agentChat.delete")}
        tone="danger"
        busy={busy}
        error={error}
        onConfirm={() => void remove(asked.id)}
        onClose={() => {
          if (busy) return;
          setAsked(null);
          setWithNotes(true);
          setError(null);
        }}
      >
        {clones.length || notes ? (
          <>
            {clones.map(({ id, title }) => <p key={id}>{t("agentChat.delete.clone", { title })}</p>)}
            {notes ? (
              <CheckboxInput
                size="sm"
                label={t("agentNotes.withThread", { count: notes })}
                description={t("agentNotes.withThread.hint")}
                value={withNotes}
                onChange={setWithNotes}
                isDisabled={busy}
                className="checkbox-row"
              />
            ) : null}
          </>
        ) : null}
      </ConfirmDialog>
    ) : null,
  };
}
