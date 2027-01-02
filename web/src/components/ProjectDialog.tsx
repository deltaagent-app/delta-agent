import { PlainButton } from "../lib/astryx";
import { useCallback, useEffect, useId, useRef, useState, type ReactNode } from "react";
import {
  createProject,
  errorMessage,
  getCloneOptions,
  setProjectSandbox,
  setProjectSandboxPersonal,
  updateProject,
  type ContainerImageSource,
  type PermissionMode,
  type Project,
  type ProjectInput,
  type SandboxState,
} from "../lib/api";
import { toast } from "../hooks/useToasts";
import { useProject, type ProjectSource } from "../lib/project";
import { parseBranches } from "../lib/protectedBranches";
import { useNavigate } from "../lib/router";
import { Dialog } from "./Dialog";
import { FolderBrowser } from "./FolderBrowser";
import { Icon } from "./Icon";
import { t } from "../i18n";
import { CloseMergedField } from "./CloseMergedField";
import { ContainerImageField } from "./ContainerImageField";
import { DialogRulesField } from "./DialogRulesField";
import { showSetting } from "../lib/settingLinks";
import { PermissionModeField } from "./PermissionModeField";
import { RunsInField, focusRunsIn } from "./RunsInField";
import { SandboxField } from "./SandboxField";
import { SandboxMoveDialog } from "./SandboxMoveDialog";
import { sandboxChange, sandboxDraft } from "../lib/sandbox";
import {
  LOCAL_PLACEMENT,
  RunnerField,
  onRunners,
  placementOf,
  placementRunners,
  poolName,
  samePlacement,
  useRunners,
  type RunnerPlacement,
} from "./RunnerField";
import { Button } from "@astryxdesign/core/Button";
import { CheckboxInput } from "@astryxdesign/core/CheckboxInput";
import { SegmentedControl, SegmentedControlItem } from "@astryxdesign/core/SegmentedControl";
import { TextInput } from "../lib/astryx";
import { ErrorText } from "./ErrorText";
import {
  CloneEnded,
  CloneFields,
  CloneProgress,
  EMPTY_CLONE,
  ParentFolder,
  cloneInput,
  folderName,
  repoFolder,
  useCloneJob,
  type CloneDraft,
} from "./CloneRepository";

/**
 * Create or rename a project. The working directory is the point of the form,
 * so it gets the file explorer instead of a free-text field. A new project's
 * folder can also be a clone: Clone a repository clones it on this machine
 * with git's progress, then creates the project from the clone and opens
 * its (empty) dashboard. New folder makes one with an empty Git repository.
 *
 * Where the project runs comes first once remote runners exist:
 * this machine, one runner, or a pool of runners. The folder is then picked
 * on that machine, browsing a connected runner's folders, and typed when no
 * runner of the project is connected.
 */
export function ProjectDialog(): ReactNode {
  const { dialog, closeDialog, reload, select } = useProject();
  const navigate = useNavigate();
  const open = dialog?.mode === "create" || dialog?.mode === "edit";
  const edited = dialog?.mode === "edit" ? dialog.project : null;
  // A move is made while the form is open: what it changed shows here, and the
  // rest of the form keeps what was typed.
  const [moved, setMoved] = useState<Project | null>(null);
  const [moving, setMoving] = useState<SandboxState | null>(null);
  const editing = edited && moved?.id === edited.id ? moved : edited;
  const focus = dialog?.mode === "edit" ? dialog.focus : undefined;
  const requestedSource = dialog?.mode === "create" ? (dialog.source ?? "folder") : "folder";

  const [name, setName] = useState("");
  const [path, setPath] = useState("");
  const [description, setDescription] = useState("");
  const [cleanupScratchpads, setCleanupScratchpads] = useState(true);
  // Sandbox or host: nothing is chosen beforehand, and nothing is made without it.
  const [runsIn, setRunsIn] = useState<SandboxState | "">("");
  const [runsInMissing, setRunsInMissing] = useState(false);
  const runsInRef = useRef<HTMLDivElement>(null);
  const [permissionMode, setPermissionMode] = useState<PermissionMode>("cli");
  const [unattendedMode, setUnattendedMode] = useState<PermissionMode>("sandbox");
  const [sandbox, setSandbox] = useState(() => sandboxDraft());
  const [sandboxPersonal, setSandboxPersonal] = useState(false);
  const [containerSource, setContainerSource] = useState<ContainerImageSource>("auto");
  const [containerImage, setContainerImage] = useState("");
  const [branches, setBranches] = useState("");
  const [closeMerged, setCloseMerged] = useState(false);
  const [closeExisting, setCloseExisting] = useState(false);
  const [placement, setPlacement] = useState<RunnerPlacement>(LOCAL_PLACEMENT);
  const [runnerPath, setRunnerPath] = useState("");
  const [browsing, setBrowsing] = useState(false);
  const [source, setSource] = useState<ProjectSource>("folder");
  const [draft, setDraft] = useState<CloneDraft>(EMPTY_CLONE);
  const [browsingParent, setBrowsingParent] = useState(false);
  // New folder shares the parent folder and folder name of the clone's draft.
  const [projectsRoot, setProjectsRoot] = useState<string>();
  const clone = useCloneJob();
  const updateDraft = useCallback((update: (current: CloneDraft) => CloneDraft) => {
    setDraft(update);
    setError(null);
  }, []);
  // A new project opens on the folder picker, unless there are runners to
  // choose between first: wait for the list before showing either.
  const [autoBrowse, setAutoBrowse] = useState(false);
  const runners = useRunners(open);
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState<string | null>(null);
  const errorRef = useRef<HTMLParagraphElement | null>(null);
  const formId = useId();

  useEffect(() => {
    if (!open) return;
    setMoved(null);
    setMoving(null);
    setRunsIn("");
    setRunsInMissing(false);
    setName(edited?.name ?? "");
    setPath(edited?.path ?? "");
    setDescription(edited?.description ?? "");
    setCleanupScratchpads(edited?.cleanup_claude_scratchpads ?? true);
    // A new project starts from the server's defaults: the CLIs' own settings
    // for tasks people start, the sandbox for automations.
    setPermissionMode(edited?.permission_mode ?? "cli");
    setUnattendedMode(edited?.unattended_permission_mode ?? "sandbox");
    setSandbox(sandboxDraft(edited?.sandbox_settings));
    setSandboxPersonal(edited?.sandbox_personal ?? false);
    setContainerSource(edited?.container_image_source ?? "auto");
    setContainerImage(edited?.container_image ?? "");
    setBranches((edited?.protected_branches ?? []).join(", "));
    setCloseMerged(edited?.close_merged_tasks ?? false);
    setCloseExisting(false);
    setPlacement(edited ? placementOf(edited) : LOCAL_PLACEMENT);
    setRunnerPath(edited?.runner_path ?? "");
    setError(null);
    setBrowsing(false);
    setSource(edited ? "folder" : requestedSource);
    setDraft(EMPTY_CLONE);
    setBrowsingParent(false);
    // Clone a repository opens on its fields, not on the folder picker.
    setAutoBrowse(!edited && requestedSource === "folder");
  }, [open, edited, requestedSource]);

  useEffect(() => {
    if (!autoBrowse || runners === null) return;
    setAutoBrowse(false);
    // With no runner the folder is the whole point of the form.
    if (runners.length === 0) setBrowsing(true);
  }, [autoBrowse, runners]);

  const cloning = source === "clone" && !editing;
  const making = source === "new" && !editing;
  // A clone or a new folder is made on this machine, so the project runs here.
  const remote = !cloning && !making && onRunners(placement);
  const newFolder = draft.folder.trim() || folderName(name);
  const newParent = draft.parent.trim() || projectsRoot || "";
  useEffect(() => {
    if (!open || !making) return;
    const controller = new AbortController();
    // Only the hint needs it: the server knows the projects folder itself.
    getCloneOptions("", controller.signal).then((options) => setProjectsRoot(options.root), () => undefined);
    return () => controller.abort();
  }, [open, making]);
  // A link to one setting opens on it, once the dialog has set its own focus.
  useEffect(() => {
    if (!open || !focus) return;
    const timer = window.setTimeout(() => showSetting(focus), 200);
    return () => window.clearTimeout(timer);
  }, [open, focus]);
  // The error ends a long form: bring it into view when it appears.
  useEffect(() => {
    if (error) errorRef.current?.scrollIntoView({ block: "nearest" });
  }, [error]);
  // The runner whose folders Browse… lists: the project's runner, or the
  // first connected runner of its pool. Null when none of them is connected.
  const browseRunner = remote
    ? (placementRunners(runners ?? [], placement).find((runner) => runner.connected) ?? null)
    : undefined;
  // A runner that goes away while its folders are open hands back to the form.
  const showBrowser = open && browsing && browseRunner !== null && !cloning && !making;
  const showParentBrowser = open && browsingParent && (cloning || making);
  const noBrowseRunner = browseRunner === null;
  useEffect(() => {
    if (noBrowseRunner) setBrowsing(false);
  }, [noBrowseRunner]);
  const placementName = placement.runner_pool
    ? poolName(placement.runner_labels)
    : (runners?.find((runner) => runner.id === placement.runner_id)?.name ?? placement.runner_id);

  /** Back in the form, at the field the move was opened from. */
  const closeMove = () => {
    setMoving(null);
    window.setTimeout(() => showSetting("sandbox"), 200);
  };

  const close = () => {
    // Closing the form stops its clone, which removes the half-written folder.
    if (clone.running) void clone.cancel().catch(() => undefined);
    closeDialog();
  };

  /** The choice, or "" after showing the person that it is missing. */
  const chosenPlace = (): SandboxState | "" => {
    setRunsInMissing(!runsIn);
    if (!runsIn) focusRunsIn(runsInRef);
    return runsIn;
  };

  /** Clone the repository, then create the project from it. */
  const submitClone = async () => {
    if (!draft.url.trim()) {
      setError(t("projectDialog.clone.error.url"));
      return;
    }
    const place = chosenPlace();
    if (!place) return;
    setBusy(true);
    setError(null);
    let cloned;
    try {
      cloned = await clone.run(cloneInput(draft, place));
    } catch (err) {
      if (!(err instanceof CloneEnded && err.canceled)) setError(errorMessage(err));
      setBusy(false);
      return;
    }
    // A failed create keeps the clone: the form now names its folder, and
    // Create project tries again without cloning twice.
    setSource("folder");
    setPath(cloned.path);
    clone.reset();
    toast.success(t("projectDialog.toast.cloned", { path: cloned.path }));
    setBusy(false);
    await create(cloned.path, place, {}, cloned.name);
  };

  /** Create the project in folder and open its dashboard. */
  const create = async (folder: string, place: SandboxState, runner: Partial<ProjectInput>, fallbackName?: string) => {
    setBusy(true);
    setError(null);
    try {
      const created = await createProject({
        runs_in: place,
        name: name.trim() || fallbackName || undefined,
        path: folder,
        description,
        cleanup_claude_scratchpads: cleanupScratchpads,
        permission_mode: permissionMode,
        unattended_permission_mode: unattendedMode,
        ...runner,
      });
      toast.success(t("projectDialog.toast.created", { name: created.name }));
      await reload();
      select(created.id);
      closeDialog();
      // A new project lands on its dashboard, ready for a first task.
      navigate("/work");
    } catch (err) {
      setError(errorMessage(err));
    } finally {
      setBusy(false);
    }
  };

  const submit = async () => {
    if (busy) return;
    if (cloning) {
      await submitClone();
      return;
    }
    if (making) {
      if (!newFolder) {
        setError(t("projectDialog.newFolder.error"));
        return;
      }
      const place = chosenPlace();
      if (!place) return;
      // Without a chosen parent the server puts it in the projects folder.
      const parent = draft.parent.trim().replace(/\/+$/, "");
      await create(draft.parent.trim() ? `${parent}/${newFolder}` : newFolder, place, { new_folder: true }, newFolder);
      return;
    }
    const trimmedPath = path.trim();
    if (!trimmedPath) {
      setError(t("projectDialog.error.noFolder"));
      // With no runner of the project connected, the folder is typed.
      if (browseRunner !== null) setBrowsing(true);
      return;
    }
    const trimmedRunnerPath = runnerPath.trim();
    if (remote && trimmedRunnerPath && !trimmedRunnerPath.startsWith("/") && !trimmedRunnerPath.startsWith("~")) {
      setError(t("projectDialog.runnerPath.error"));
      return;
    }
    // The runner or pool and its folder go together: this machine has no
    // runner path, and a runner id with a pool is refused. An unchanged
    // placement is left out, so a pool whose runners were relabelled since
    // does not block renaming the project.
    const runner = {
      ...(editing && samePlacement(placementOf(editing), placement)
        ? {}
        : {
            runner_id: placement.runner_pool ? "" : placement.runner_id,
            runner_pool: placement.runner_pool,
            runner_labels: placement.runner_pool ? placement.runner_labels : [],
          }),
      runner_path: remote ? trimmedRunnerPath : "",
    };
    const place = editing ? "" : chosenPlace();
    if (!editing && !place) return;
    setBusy(true);
    setError(null);
    try {
      if (editing) {
        const updated = await updateProject(editing.id, {
          name: name.trim() || undefined,
          path: trimmedPath,
          description,
          cleanup_claude_scratchpads: cleanupScratchpads,
          permission_mode: permissionMode,
          unattended_permission_mode: unattendedMode,
          container_image_source: containerSource,
          // Another source keeps the stored image for a later switch back.
          ...(containerSource === "image" ? { container_image: containerImage.trim() } : {}),
          protected_branches: parseBranches(branches),
          ...(closeMerged === Boolean(editing.close_merged_tasks)
            ? {}
            : { close_merged_tasks: closeMerged, ...(closeMerged ? { close_merged_existing: closeExisting } : {}) }),
          ...runner,
        });
        // Routes of their own, for an admin only.
        const change = sandboxChange(sandbox, sandboxDraft(editing.sandbox_settings));
        if (change) await setProjectSandbox(editing.id, change);
        if (sandboxPersonal !== Boolean(editing.sandbox_personal)) {
          await setProjectSandboxPersonal(editing.id, sandboxPersonal);
        }
        toast.success(t("projectDialog.toast.updated", { name: updated.name }));
        await reload();
      } else if (place) {
        await create(trimmedPath, place, runner);
        return;
      }
      closeDialog();
    } catch (err) {
      setError(errorMessage(err));
    } finally {
      setBusy(false);
    }
  };

  return (
    <>
      <Dialog
        open={open && !showBrowser && !autoBrowse && !showParentBrowser && !moving}
        onClose={close}
        title={editing ? t("projectDialog.title.edit") : t("projectDialog.title.create")}
        description={
          editing ? t("projectDialog.description.edit") : t("projectDialog.description.create")
        }
        width={560}
        footerNote={
          clone.job && clone.running ? (
            // Beside Stop clone, where it stays in view however far the form scrolls.
            <CloneProgress job={clone.job} compact />
          ) : editing ? (
            t("projectDialog.footerNote")
          ) : undefined
        }
        footer={
          <>
            {clone.running ? (
              <Button label={t("projectDialog.clone.stop")} onClick={() => void clone.cancel().catch(() => undefined)} />
            ) : (
              <Button label={t("common.cancel")} isDisabled={busy} onClick={close} />
            )}
            <Button
              label={
                clone.running
                  ? t("projectDialog.clone.submitting")
                  : busy
                    ? t("common.saving")
                    : editing
                      ? t("projectDialog.submit.save")
                      : !runsIn
                        ? t("runsIn.submit")
                        : cloning
                        ? t("projectDialog.clone.submit")
                        : t("projectDialog.submit.create")
              }
              variant="primary"
              type="submit"
              form={formId}
              isDisabled={busy}
              aria-busy={busy}
            />
          </>
        }
      >
        <form
          id={formId}
          className="project-form"
          onSubmit={(event) => {
            event.preventDefault();
            void submit();
          }}
        >
          {editing ? null : (
            <SegmentedControl
              label={t("projectDialog.source.label")}
              value={source}
              isDisabled={busy}
              onChange={(value) => {
                setSource(value as ProjectSource);
                setError(null);
              }}
            >
              <SegmentedControlItem value="folder" label={t("projectDialog.source.folder")} />
              <SegmentedControlItem value="new" label={t("projectDialog.source.new")} />
              <SegmentedControlItem value="clone" label={t("projectDialog.source.clone")} />
            </SegmentedControl>
          )}

          {cloning ? (
            <>
              <CloneFields
                value={draft}
                onChange={updateDraft}
                onBrowse={() => setBrowsingParent(true)}
                disabled={busy}
                hasAutoFocus
              />
              {(runners?.length ?? 0) > 0 ? (
                <p className="form-hint">{t("projectDialog.clone.thisMachine")}</p>
              ) : null}
            </>
          ) : null}

          {/* A clone's name follows its repository, so it comes after the URL. */}
          <TextInput
            label={t("common.field.name")}
            description={t("projectDialog.name.description")}
            value={name}
            onChange={(value) => setName(value)}
            placeholder={
              cloning
                ? draft.folder.trim() || repoFolder(draft.url) || "atlas-api"
                : path && !making
                  ? path.split("/").pop() || path
                  : "atlas-api"
            }
            autoComplete="off"
            hasAutoFocus={!cloning}
          />

          {making ? (
            <>
              <ParentFolder
                label={t("projectDialog.newFolder.parent")}
                hint={t("projectDialog.newFolder.parentHint")}
                value={draft.parent}
                root={projectsRoot}
                onBrowse={() => setBrowsingParent(true)}
                disabled={busy}
              />
              <TextInput
                label={t("cloneRepository.folder.label")}
                isOptional
                value={draft.folder}
                onChange={(next) => updateDraft((current) => ({ ...current, folder: next }))}
                placeholder={folderName(name) || "atlas-api"}
                description={
                  newParent && newFolder
                    ? t("projectDialog.newFolder.into", { path: `${newParent.replace(/\/+$/, "")}/${newFolder}` })
                    : t("projectDialog.newFolder.hint")
                }
                controlClassName="input--mono"
                autoComplete="off"
                hasSpellCheck={false}
                isDisabled={busy}
              />
              {(runners?.length ?? 0) > 0 ? (
                <p className="form-hint">{t("projectDialog.newFolder.thisMachine")}</p>
              ) : null}
            </>
          ) : null}

          <div className="setting-anchor" data-setting="path runner">
            {cloning || making ? null : (
              <>
                <RunnerField
                  label={t("projectDialog.runner.label")}
                  description={t("projectDialog.runner.description")}
                  value={placement}
                  onChange={(next) => {
                    setPlacement(next ?? LOCAL_PLACEMENT);
                    setError(null);
                  }}
                  disabled={busy}
                />

                {browseRunner === null ? (
                  // No runner of the project is connected to list its folders:
                  // the folder there is typed instead.
                  <TextInput
                    label={t("projectDialog.path.label")}
                    description={t("projectDialog.path.offline", {
                      pool: placement.runner_pool ? "yes" : "no",
                      name: placementName,
                    })}
                    controlClassName="input--mono"
                    value={path}
                    onChange={(value) => {
                      setPath(value);
                      setError(null);
                    }}
                    placeholder="/home/you/src/project"
                    autoComplete="off"
                    hasSpellCheck={false}
                  />
                ) : (
                  <div className="form-field">
                    <span className="form-label">{t("projectDialog.path.label")}</span>
                    <PlainButton
                      className="project-form__path"
                      onClick={() => setBrowsing(true)}
                      tooltip={
                        browseRunner
                          ? t("projectDialog.path.chooseOnRunner", { name: browseRunner.name })
                          : t("projectDialog.path.choose")
                      }
                    >
                      <Icon name="folder" size={16} />
                      <span className={`mono ${path ? "" : "project-form__path--empty"}`}>
                        {path || t("projectDialog.path.none")}
                      </span>
                      <span className="project-form__browse">{t("projectDialog.path.browse")}</span>
                    </PlainButton>
                    <p className="form-hint">
                      {remote
                        ? t("projectDialog.path.hintRunner", {
                            pool: placement.runner_pool ? "yes" : "no",
                            name: placementName,
                          })
                        : t("projectDialog.path.hint")}
                    </p>
                  </div>
                )}

                {remote ? (
                  <TextInput
                    label={
                      placement.runner_pool
                        ? t("projectDialog.runnerPath.labelPool")
                        : t("projectDialog.runnerPath.label")
                    }
                    description={
                      placement.runner_pool
                        ? t("projectDialog.runnerPath.descriptionPool")
                        : t("projectDialog.runnerPath.description")
                    }
                    isOptional
                    controlClassName="input--mono"
                    value={runnerPath}
                    onChange={(value) => {
                      setRunnerPath(value);
                      setError(null);
                    }}
                    placeholder={placement.runner_pool ? "~/src/project" : path || "/home/you/src/project"}
                    autoComplete="off"
                    hasSpellCheck={false}
                  />
                ) : null}
              </>
            )}
          </div>

          <TextInput
            label={t("common.field.description")}
            isOptional
            value={description}
            onChange={(value) => setDescription(value)}
            placeholder={t("projectDialog.descriptionPlaceholder")}
          />

          {editing ? null : (
            <RunsInField
              value={runsIn}
              onChange={(next) => {
                setRunsIn(next);
                setError(null);
              }}
              place={remote ? placement : undefined}
              missing={runsInMissing}
              disabled={busy}
              fieldRef={runsInRef}
            />
          )}

          {/* What a mode means depends on that choice, so a new project's modes follow it. */}
          {editing || runsIn ? <>
          <div className="setting-anchor" data-setting="permission_mode">
            <PermissionModeField
              label={t("projectDialog.permissions.label")}
              value={permissionMode}
              onChange={(next) => {
                if (next) setPermissionMode(next);
              }}
              sandboxed={editing ? editing.sandbox : runsIn === "sandbox"}
              disabled={busy}
              note={t("projectDialog.permissions.note")}
            />
          </div>

          <div className="setting-anchor" data-setting="unattended_permission_mode">
            <PermissionModeField
              label={t("projectDialog.unattended.label")}
              value={unattendedMode}
              onChange={(next) => {
                if (next) setUnattendedMode(next);
              }}
              unattended
              sandboxed={editing ? editing.sandbox : runsIn === "sandbox"}
              disabled={busy}
              note={t("projectDialog.unattended.note")}
            />
          </div>
          </> : null}

          {editing ? (
            <div className="setting-anchor" data-setting="sandbox sandbox_personal">
              <SandboxField
                project={editing}
                value={sandbox}
                onChange={setSandbox}
                personal={sandboxPersonal}
                onPersonalChange={setSandboxPersonal}
                onMove={setMoving}
                disabled={busy}
              />
            </div>
          ) : null}

          {editing ? (
            <ContainerImageField
              projectId={editing.id}
              source={containerSource}
              image={containerImage}
              savedSource={editing.container_image_source ?? "auto"}
              savedImage={editing.container_image ?? ""}
              onSourceChange={setContainerSource}
              onImageChange={setContainerImage}
              disabled={busy}
            />
          ) : null}

          <div className="setting-anchor" data-setting="protected_branches">
            {editing ? (
              <TextInput
                label={t("projectDialog.protected.label")}
                description={t("projectDialog.protected.description")}
                isOptional
                controlClassName="input--mono"
                value={branches}
                onChange={setBranches}
                placeholder="main, release/*"
                autoComplete="off"
                hasSpellCheck={false}
                isDisabled={busy}
              />
            ) : null}
          </div>

          <div className="setting-anchor" data-setting="close_merged_tasks">
            {editing ? (
              <CloseMergedField
                projectId={editing.id}
                wasOn={Boolean(editing.close_merged_tasks)}
                value={closeMerged}
                onChange={(checked) => {
                  setCloseMerged(checked);
                  setCloseExisting(false);
                }}
                existing={closeExisting}
                onExisting={setCloseExisting}
                disabled={busy}
              />
            ) : null}
          </div>

          <div className="setting-anchor" data-setting="cleanup_claude_scratchpads">
            <CheckboxInput
              size="sm"
              label={t("projectDialog.scratchpads.label")}
              description={t("projectDialog.scratchpads.description")}
              value={cleanupScratchpads}
              onChange={(checked) => setCleanupScratchpads(checked)}
              isDisabled={busy}
              className="checkbox-row"
            />
          </div>

          {error ? (
            <p ref={errorRef} className="form-error-banner" role="alert">
              <ErrorText message={error} />
            </p>
          ) : null}
        </form>

        {/* Outside the project form: rules save one by one, not with Save. */}
        {editing ? <div className="setting-anchor" data-setting="dialog_rules"><DialogRulesField projectId={editing.id} sandboxed={editing.sandbox} disabled={busy} /></div> : null}
      </Dialog>

      {showParentBrowser ? (
        <FolderBrowser
          open
          title={making ? t("projectDialog.newFolder.browserTitle") : t("projectDialog.clone.browserTitle")}
          description={making ? t("projectDialog.newFolder.browserDescription") : t("projectDialog.clone.browserDescription")}
          initialPath={draft.parent}
          onCancel={() => setBrowsingParent(false)}
          onChoose={(chosen) => {
            updateDraft((current) => ({ ...current, parent: chosen }));
            setBrowsingParent(false);
          }}
        />
      ) : null}

      {editing && moving ? (
        <SandboxMoveDialog
          project={editing}
          to={moving}
          onClose={closeMove}
          onMoved={(project) => {
            setMoved(project);
            setPermissionMode(project.permission_mode);
            setUnattendedMode(project.unattended_permission_mode);
            setSandbox(sandboxDraft(project.sandbox_settings));
            closeMove();
            void reload();
          }}
        />
      ) : null}

      {/* Mounted only while browsing: it reads the folders when it mounts,
          on this server or on the project's runner. */}
      {showBrowser ? (
        <FolderBrowser
          open
          title={t("projectDialog.browser.title")}
          description={
            browseRunner
              ? t("projectDialog.browser.descriptionRunner", { name: browseRunner.name })
              : t("projectDialog.browser.description")
          }
          initialPath={path}
          runnerId={browseRunner?.id}
          onCancel={() => setBrowsing(false)}
          onChoose={(chosen) => {
            setPath(chosen);
            if (!name.trim()) setName(chosen.split("/").filter(Boolean).pop() ?? "");
            setBrowsing(false);
          }}
        />
      ) : null}
    </>
  );
}
