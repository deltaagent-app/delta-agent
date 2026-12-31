import { useEffect, useState, type ReactNode } from "react";
import { Banner } from "@astryxdesign/core/Banner";
import { Button } from "@astryxdesign/core/Button";
import {
  DropdownMenu,
  DropdownMenuDivider,
  DropdownMenuItem,
} from "@astryxdesign/core/DropdownMenu";
import { RadioList, RadioListItem } from "@astryxdesign/core/RadioList";
import { VStack } from "@astryxdesign/core/VStack";
import {
  errorMessage,
  getStopAllPreview,
  stopAll,
  type Pause,
  type Project,
  type StopAllResult,
} from "../lib/api";
import { useApi } from "../hooks/useApi";
import { useDebounced } from "../hooks/useDebounced";
import { toast } from "../hooks/useToasts";
import { TextInput } from "../lib/astryx";
import { formatClock, formatDateTime, formatList } from "../lib/format";
import { t, tRich } from "../i18n";
import {
  pauseSourcePhrase,
  projectPause,
  usePause,
  usePauseActions,
} from "../lib/pause";
import { useProject } from "../lib/project";
import { useServerEvents } from "../lib/serverEvents";
import { useViewer } from "../lib/viewer";
import { AgentBadge } from "./AgentBadge";
import { Dialog } from "./Dialog";
import { Icon } from "./Icon";
import { SkeletonRows } from "./Skeleton";
import { StatusPill } from "./StatusPill";

/** The server takes up to 500 characters; the field keeps the note to a line. */
const REASON_MAX = 200;

type Scope = "all" | "project";
type DialogMode = "pause" | "stop";

/** "14:02" today, "Dec 7, 14:02" before that. */
function sinceLabel(iso: string): string {
  const at = new Date(iso);
  if (Number.isNaN(at.getTime())) return "—";
  return at.toDateString() === new Date().toDateString() ? formatClock(iso) : formatDateTime(iso);
}

/**
 * The top bar's Pause control: pause the whole instance or this
 * project, resume whichever is on, or open Stop everything. While the
 * current view is held it shows a steady caution lamp and reads "Paused",
 * so the state stays in sight on every page, scrolled or not.
 */
export function PauseControl({ pathname }: { pathname: string }): ReactNode {
  const { project } = useProject();
  // A person limited to some projects pauses and resumes only theirs: the
  // server refuses the whole instance to them.
  const { limited } = useViewer();
  const { state } = usePause();
  const actions = usePauseActions();
  const [open, setOpen] = useState(false);
  // The mode is set with the open flag so the dialog mounts with its form.
  const [dialog, setDialog] = useState<{ mode: DialogMode; open: boolean }>({
    mode: "pause",
    open: false,
  });

  useEffect(() => {
    setOpen(false);
  }, [pathname]);

  const global = state?.global ?? null;
  const own = projectPause(state, project?.id);
  const held = global ?? own;
  const others = (state?.projects ?? []).filter((pause) => pause.project_id !== project?.id);
  const name = project?.name ?? t("pauseControl.thisProject");
  const busy = actions.busy !== null;

  const label = global
    ? t("pauseControl.label.global")
    : own
      ? t("pauseControl.label.project", { name })
      : t("pauseControl.label.none");
  const tooltip = global
    ? t("pauseControl.tooltip.global", { since: sinceLabel(global.paused_at) })
    : own
      ? t("pauseControl.tooltip.project", { name, since: sinceLabel(own.paused_at) })
      : t("pauseControl.tooltip.none");

  const resumeOther = (pause: Pause) => (
    <DropdownMenuItem
      key={pause.project_id}
      label={t("pauseControl.resumeNamed", {
        name: pause.project_name ?? t("pauseControl.fallbackProject"),
      })}
      description={t("pauseControl.pausedOwnSince", { since: sinceLabel(pause.paused_at) })}
      icon={<Icon name="play" size={14} />}
      isDisabled={busy}
      onClick={() =>
        void actions.resume({ projectId: pause.project_id, projectName: pause.project_name })
      }
    />
  );

  return (
    <div className="topbar__pause-wrap" data-tour="pause">
      <DropdownMenu
        isMenuOpen={open}
        onOpenChange={setOpen}
        menuWidth={330}
        alignment="end"
        className="pause-menu"
        renderTrigger={(props) => (
          <Button
            {...props}
            label={label}
            tooltip={tooltip}
            variant="secondary"
            className={held ? "topbar__pause topbar__pause--held" : "topbar__pause"}
            icon={
              held ? (
                <span
                  className="lamp topbar__pause-lamp"
                  data-status="needs_input"
                  data-lit="true"
                  aria-hidden="true"
                />
              ) : (
                <Icon name="pause" size={15} />
              )
            }
          >
            <span className="topbar__pause-label">{held ? t("pauseControl.state.paused") : t("pauseControl.state.pause")}</span>
            <Icon name="chevron-down" size={13} className="topbar__pause-chevron" />
          </Button>
        )}
      >
        {global && !limited ? (
          <DropdownMenuItem
            label={t("pauseControl.resumeEverything")}
            description={
              own
                ? t("pauseControl.resumeEverything.ownStays", { name })
                : t("pauseControl.resumeEverything.description")
            }
            icon={<Icon name="play" size={14} />}
            isDisabled={busy}
            onClick={() => void actions.resume({})}
          />
        ) : null}
        {own ? (
          <DropdownMenuItem
            label={t("pauseControl.resumeNamed", { name })}
            description={
              global
                ? t("pauseControl.resumeProject.globalStays")
                : t("pauseControl.resumeProject.description")
            }
            icon={<Icon name="play" size={14} />}
            isDisabled={busy}
            onClick={() =>
              void actions.resume({ projectId: project?.id, projectName: project?.name })
            }
          />
        ) : null}
        {!global && !limited ? (
          <DropdownMenuItem
            label={t("pauseControl.pauseEverything")}
            description={t("pauseControl.pauseEverything.description")}
            icon={<Icon name="pause" size={14} />}
            isDisabled={busy}
            onClick={() => void actions.pause({})}
          />
        ) : null}
        {!global && !own && project ? (
          <DropdownMenuItem
            label={t("pauseControl.pauseNamed", { name })}
            description={t("pauseControl.pauseProject.description")}
            icon={<Icon name="pause" size={14} />}
            isDisabled={busy}
            onClick={() => void actions.pause({ projectId: project.id, projectName: project.name })}
          />
        ) : null}
        {!global ? (
          <DropdownMenuItem
            label={t("pauseControl.pauseWithReason")}
            description={t("pauseControl.pauseWithReason.description")}
            icon={<Icon name="edit" size={14} />}
            isDisabled={busy}
            onClick={() => setDialog({ mode: "pause", open: true })}
          />
        ) : null}
        {others.length ? (
          <>
            <DropdownMenuDivider />
            <p aria-hidden="true" className="pause-menu__label engraved">
              {t("pauseControl.pausedProjects")}
            </p>
            {others.map(resumeOther)}
          </>
        ) : null}
        <DropdownMenuDivider />
        <DropdownMenuItem
          label={t("pauseControl.stopEverything.menu")}
          description={t("pauseControl.stopEverything.description")}
          icon={<Icon name="stop" size={14} />}
          variant="destructive"
          onClick={() => setDialog({ mode: "stop", open: true })}
        />
      </DropdownMenu>

      {dialog.open ? (
        <PauseDialog
          key={dialog.mode}
          mode={dialog.mode}
          open
          project={project}
          globalPaused={Boolean(global)}
          projectPaused={Boolean(own)}
          onClose={() => setDialog((current) => ({ ...current, open: false }))}
        />
      ) : null}
    </div>
  );
}

/**
 * Pause with a reason, or Stop everything. Stop first reads what it would
 * stop for the chosen scope and lists it, so the confirm button names the
 * count it acts on; the list follows task events while the dialog is open.
 */
function PauseDialog({
  mode,
  open,
  project,
  globalPaused,
  projectPaused,
  onClose,
}: {
  mode: DialogMode;
  open: boolean;
  project: Project | null;
  globalPaused: boolean;
  projectPaused: boolean;
  onClose: () => void;
}): ReactNode {
  const { apply } = usePause();
  const actions = usePauseActions();
  const { limited } = useViewer();
  // The dialog mounts fresh when opened; a pause dialog opened while
  // everything is held can only add a project.
  const [scope, setScope] = useState<Scope>(
    ((mode === "pause" && globalPaused) || limited) && project ? "project" : "all",
  );
  const [reason, setReason] = useState("");
  const [stopping, setStopping] = useState(false);
  const [error, setError] = useState<string | null>(null);
  const [taskNonce, setTaskNonce] = useState(0);
  const refreshKey = useDebounced(taskNonce, 300, 1_200);

  useServerEvents((event) => {
    if (!open || mode !== "stop") return;
    if (event.type.startsWith("task.") || event.type === "queue.updated" || event.type === "resync") {
      setTaskNonce((value) => value + 1);
    }
  });

  const projectId = scope === "project" ? project?.id : undefined;
  const name = project?.name ?? t("pauseControl.thisProject");
  const preview = useApi(
    (signal) => getStopAllPreview(projectId, signal),
    [projectId, refreshKey, open],
    { enabled: open && mode === "stop", scope: `${open}:${projectId ?? ""}` },
  );

  const busy = stopping || actions.busy !== null;
  const tasks = preview.data?.tasks ?? [];
  const queued = preview.data?.queued ?? 0;

  const confirmStop = async () => {
    if (busy) return;
    setStopping(true);
    setError(null);
    try {
      const result = await stopAll({ project_id: projectId, reason: reason.trim() || undefined });
      apply(result.pause);
      reportStop(result, scope === "project" ? name : null);
      onClose();
    } catch (stopError) {
      setError(errorMessage(stopError));
    } finally {
      setStopping(false);
    }
  };

  const confirmPause = async () => {
    if (busy) return;
    const done = await actions.pause(
      scope === "project" && project ? { projectId: project.id, projectName: project.name } : {},
      reason,
    );
    if (done) onClose();
  };

  const scopeField = (
    <RadioList
      label={mode === "stop" ? t("pauseControl.scope.stop") : t("pauseControl.scope.pause")}
      value={scope}
      onChange={(next) => setScope(next === "project" ? "project" : "all")}
    >
      <RadioListItem
        value="all"
        align="first-line"
        label={t("pauseControl.scope.everything")}
        isDisabled={(mode === "pause" && globalPaused) || limited}
        description={
          limited
            ? t("pauseControl.scope.everything.limited")
            : mode === "stop"
              ? t("pauseControl.scope.everything.stop")
              : t("pauseControl.scope.everything.pause")
        }
      />
      {project ? (
        <RadioListItem
          value="project"
          align="first-line"
          label={t("pauseControl.scope.only", { name })}
          isDisabled={mode === "pause" && projectPaused}
          description={
            mode === "pause" && projectPaused
              ? t("pauseControl.scope.alreadyPaused")
              : t("pauseControl.scope.othersWork")
          }
        />
      ) : null}
    </RadioList>
  );

  const reasonField = (
    <TextInput
      label={t("pauseControl.reason.label")}
      isOptional
      description={t("pauseControl.reason.description")}
      placeholder={mode === "stop" ? t("pauseControl.reason.placeholderStop") : t("pauseControl.reason.placeholderPause")}
      maxLength={REASON_MAX}
      value={reason}
      onChange={(value) => setReason(value)}
    />
  );

  if (mode === "pause") {
    return (
      <Dialog
        open={open}
        onClose={onClose}
        title={t("pauseControl.dialog.pause.title")}
        description={t("pauseControl.dialog.pause.description")}
        width={520}
        footer={
          <>
            <Button label={t("common.cancel")} variant="ghost" onClick={onClose} isDisabled={busy} />
            <Button
              label={
                scope === "project"
                  ? t("pauseControl.pauseNamed", { name })
                  : t("pauseControl.pauseEverything")
              }
              icon={<Icon name="pause" size={14} />}
              type="submit"
              form="pause-form"
              isLoading={actions.busy !== null}
              isDisabled={(scope === "all" && globalPaused) || (scope === "project" && projectPaused)}
            />
          </>
        }
      >
        <form
          id="pause-form"
          className="pause-dialog"
          onSubmit={(event) => {
            event.preventDefault();
            void confirmPause();
          }}
        >
          <VStack gap={4}>
            {scopeField}
            {reasonField}
          </VStack>
        </form>
      </Dialog>
    );
  }

  const count = tasks.length;
  const confirmLabel = stopping
    ? t("pauseControl.stopping")
    : count
      ? t("pauseControl.stopAgents", { count })
      : scope === "project"
        ? t("pauseControl.pauseNamed", { name })
        : t("pauseControl.pauseEverything");

  return (
    <Dialog
      open={open}
      onClose={onClose}
      title={t("pauseControl.dialog.stop.title")}
      description={t("pauseControl.dialog.stop.description")}
      width={600}
      footer={
        <>
          <Button label={t("common.cancel")} variant="ghost" onClick={onClose} isDisabled={stopping} />
          <Button
            label={confirmLabel}
            icon={<Icon name="stop" size={14} />}
            variant="destructive"
            onClick={() => void confirmStop()}
            isLoading={stopping}
            isDisabled={preview.loading && !preview.data && !preview.error}
          />
        </>
      }
    >
      {/* No form: Enter in the reason must not stop agents. */}
      <div className="pause-dialog">
        <VStack gap={4}>
          {scopeField}
          <section className="stop-preview" aria-labelledby="stop-preview-title" aria-busy={preview.loading}>
            <h3 className="stop-preview__title engraved" id="stop-preview-title">
              {t("pauseControl.preview.title")}
              {preview.data ? <span className="stop-preview__count">{count}</span> : null}
            </h3>
            {preview.loading && !preview.data ? (
              <SkeletonRows rows={3} />
            ) : preview.error && !preview.data ? (
              <Banner
                status="warning"
                title={t("pauseControl.preview.error.title")}
                description={t("pauseControl.preview.error.description", {
                  error: errorMessage(preview.error),
                  scope: scope === "project" ? "project" : "all",
                  name,
                })}
              />
            ) : count ? (
              <ul className="stop-preview__list">
                {tasks.map((task) => (
                  <li className="stop-preview__row" key={task.id}>
                    <StatusPill status={task.status} className="stop-preview__status" />
                    <span className="stop-preview__name">{task.title}</span>
                    {scope === "all" && task.project_name ? (
                      <span className="stop-preview__project">
                        <Icon name="folder" size={12} />
                        {task.project_name}
                      </span>
                    ) : null}
                    <AgentBadge kind={task.agent_kind} className="stop-preview__agent" />
                  </li>
                ))}
              </ul>
            ) : (
              <p className="stop-preview__empty">
                {t("pauseControl.preview.empty", {
                  scope: scope === "project" ? "project" : "all",
                  name,
                })}
              </p>
            )}
            {queued > 0 ? (
              <p className="stop-preview__queued">
                <Icon name="clock" size={14} />
                {t("pauseControl.preview.queued", { count: queued })}
              </p>
            ) : null}
          </section>
          {reasonField}
          {error ? <Banner status="error" title={error} /> : null}
        </VStack>
      </div>
    </Dialog>
  );
}

/** `projectName` is null when everything was paused. */
function reportStop(result: StopAllResult, projectName: string | null): void {
  const stopped = result.stopped.length;
  const failed = result.failed;
  const scope = projectName === null ? "all" : "project";
  const name = projectName ?? "";
  if (failed.length === 0) {
    toast.success(
      stopped
        ? t("pauseControl.toast.stopped", { count: stopped, scope, name })
        : t("pauseControl.toast.noneActive", { scope, name }),
    );
    return;
  }
  const list = formatList(
    failed.map((item) => t("pauseControl.toast.failedItem", { title: item.title, error: item.error })),
    { type: "unit" },
  );
  toast.error(
    t("pauseControl.toast.partial", { stopped, total: stopped + failed.length, list, scope, name }),
    undefined,
    { durationMs: 15_000 },
  );
}

/**
 * The paused bar: full width under the top bar on every page while the
 * instance or the current project is paused. It is not dismissible; it goes
 * when the pause ends. The instance-wide pause is named first, since
 * resuming the project alone would not release its work.
 */
export function PauseBar(): ReactNode {
  const { project } = useProject();
  const { limited } = useViewer();
  const { state } = usePause();
  const actions = usePauseActions();
  const global = state?.global ?? null;
  const own = projectPause(state, project?.id);
  const held = global ?? own;
  if (!held) return null;

  const isGlobal = held === global;
  const name = project?.name ?? held.project_name ?? t("pauseControl.thisProjectCap");
  const source = pauseSourcePhrase(held.source);
  const resumeLabel = isGlobal
    ? t("pauseControl.resumeEverything")
    : t("pauseControl.resumeNamed", { name });

  return (
    <div className="pause-bar" role="status" data-scope={isGlobal ? "global" : "project"}>
      <span
        className="lamp pause-bar__lamp"
        data-status="needs_input"
        data-lit="true"
        aria-hidden="true"
      />
      <div className="pause-bar__text">
        <p className="pause-bar__headline">
          <strong className="pause-bar__state">
            {isGlobal ? t("pauseControl.bar.global") : t("pauseControl.bar.project", { name })}
          </strong>
          <span className="pause-bar__detail">
            <span className="pause-bar__sep" aria-hidden="true">
              {" · "}
            </span>
            {isGlobal ? t("pauseControl.bar.detail.global") : t("pauseControl.bar.detail.project")}
          </span>
        </p>
        <p className="pause-bar__meta">
          <span>
            {tRich("pauseControl.bar.since", {
              time: (
                <time dateTime={held.paused_at} title={formatDateTime(held.paused_at)}>
                  {sinceLabel(held.paused_at)}
                </time>
              ),
            })}
          </span>
          {source ? <span>{source}</span> : null}
          {held.reason ? <q className="pause-bar__reason">{held.reason}</q> : null}
          {isGlobal && own ? <span>{t("pauseControl.bar.alsoOwn", { name })}</span> : null}
        </p>
      </div>
      {isGlobal && limited ? null : (
      <Button
        label={resumeLabel}
        icon={<Icon name="play" size={14} />}
        variant="secondary"
        size="sm"
        className="pause-bar__resume"
        isLoading={actions.busy !== null}
        onClick={() =>
          void actions.resume(
            isGlobal ? {} : { projectId: project?.id, projectName: project?.name },
          )
        }
      >
        <span className="pause-bar__resume-long">{resumeLabel}</span>
        <span className="pause-bar__resume-short">{t("pauseControl.bar.resumeShort")}</span>
      </Button>
      )}
    </div>
  );
}
