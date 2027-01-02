import { useCallback, useEffect, useRef, useState, type ReactNode } from "react";
import { ProgressBar } from "@astryxdesign/core/ProgressBar";
import { Selector } from "@astryxdesign/core/Selector";
import {
  cancelCloneJob,
  getCloneJob,
  getCloneOptions,
  startClone,
  type CloneInput,
  type CloneJob,
  type CloneOptions,
  type ClonePhase,
  type SandboxState,
} from "../lib/api";
import { useDebounced } from "../hooks/useDebounced";
import { PlainButton, TextInput } from "../lib/astryx";
import { Link } from "../lib/router";
import { t, tRich } from "../i18n";
import { SETTINGS_CONNECTIONS } from "./Credentials";
import { Icon } from "./Icon";

/**
 * Clone a repository for a new project: the fields (URL, branch, sign-in,
 * where the clone goes), git's progress while it runs, and the job it runs
 * as. New project and the first-run setup share them; each creates the
 * project from the finished clone's folder.
 */

export interface CloneDraft {
  url: string;
  branch: string;
  /** The folder the clone goes in; empty is the projects root. */
  parent: string;
  /** The clone's folder name; empty takes the repository's. */
  folder: string;
  /** A connection whose token signs in; empty is git's own sign-in. */
  connectionId: string;
}

export const EMPTY_CLONE: CloneDraft = { url: "", branch: "", parent: "", folder: "", connectionId: "" };

/** The folder git would clone url into. */
export function repoFolder(url: string): string {
  const trimmed = url.trim().replace(/\/+$/, "");
  if (!trimmed) return "";
  const last = trimmed.split(/[/:]/).pop() ?? "";
  return folderName(last.replace(/\.git$/, ""));
}

/** A folder name made of name, as the server makes one. */
export function folderName(name: string): string {
  return name.trim().replace(/[^A-Za-z0-9._-]+/g, "-").replace(/^[-.]+|[-.]+$/g, "");
}

/** The folder a new one goes in: chosen in the folder browser, or empty for the projects folder at root. */
export function ParentFolder({ label, hint, value, root, onBrowse, disabled }: {
  label: string;
  /** Below a chosen folder; the projects folder explains itself. */
  hint: string;
  value: string;
  root: string | undefined;
  onBrowse: () => void;
  disabled: boolean;
}): ReactNode {
  const parent = value.trim() || root || "";
  return (
    <div className="form-field">
      <span className="form-label">{label}</span>
      <PlainButton
        className="project-form__path"
        onClick={onBrowse}
        tooltip={t("cloneRepository.parent.choose")}
        isDisabled={disabled}
      >
        <Icon name="folder" size={16} />
        <span className={`mono ${parent ? "" : "project-form__path--empty"}`}>
          {parent || t("cloneRepository.parent.root")}
        </span>
        <span className="project-form__browse">{t("cloneRepository.parent.browse")}</span>
      </PlainButton>
      <p className="form-hint">{value.trim() ? hint : t("cloneRepository.parent.hintRoot")}</p>
    </div>
  );
}

/** What the server is asked to clone. */
export function cloneInput(draft: CloneDraft, runsIn: SandboxState): CloneInput {
  const branch = draft.branch.trim();
  const parent = draft.parent.trim();
  const name = draft.folder.trim();
  return {
    runs_in: runsIn,
    url: draft.url.trim(),
    ...(branch ? { branch } : {}),
    ...(parent ? { parent } : {}),
    ...(name ? { name } : {}),
    ...(draft.connectionId ? { connection_id: draft.connectionId } : {}),
  };
}

/** The host of an https:// URL, for the sign-in hint; "" for any other. */
function httpsHost(url: string): string {
  try {
    const parsed = new URL(url.trim());
    return parsed.protocol === "https:" ? parsed.host : "";
  } catch {
    return "";
  }
}

function sshURL(url: string): boolean {
  const trimmed = url.trim();
  return /^ssh:\/\//i.test(trimmed) || /^[\w.-]+@[\w.-]{2,}:/.test(trimmed);
}

/**
 * The clone's fields. onChange takes an updater, so a sign-in picked for the
 * URL's host never overwrites what was typed meanwhile. onBrowse opens the
 * folder browser for the parent folder; the caller renders it, outside its
 * own dialog.
 */
export function CloneFields({
  value,
  onChange,
  onBrowse,
  disabled = false,
  hasAutoFocus = false,
}: {
  value: CloneDraft;
  onChange: (update: (draft: CloneDraft) => CloneDraft) => void;
  onBrowse: () => void;
  disabled?: boolean;
  hasAutoFocus?: boolean;
}): ReactNode {
  const url = useDebounced(value.url.trim(), 300);
  const [options, setOptions] = useState<CloneOptions | null>(null);
  // Once the person picks a sign-in, the URL's host no longer picks one.
  const chosen = useRef(false);

  useEffect(() => {
    const controller = new AbortController();
    getCloneOptions(url, controller.signal).then(
      (next) => setOptions(next),
      () => {
        // Keep what was known: the clone itself reports a real problem.
      },
    );
    return () => controller.abort();
  }, [url]);

  useEffect(() => {
    if (!options) return;
    const ids = options.credentials.map((credential) => credential.connection_id);
    onChange((draft) => {
      if (draft.connectionId && !ids.includes(draft.connectionId)) return { ...draft, connectionId: "" };
      if (!chosen.current && !draft.connectionId && ids.length > 0) return { ...draft, connectionId: ids[0] };
      return draft;
    });
  }, [options, onChange]);

  const credentials = options?.credentials ?? [];
  const host = httpsHost(value.url);
  const folder = value.folder.trim() || repoFolder(value.url);
  const parent = value.parent.trim() || options?.root || "";
  const signInHint = options?.locked
    ? t("cloneRepository.signIn.locked")
    : sshURL(value.url)
      ? t("cloneRepository.signIn.ssh")
      : host && credentials.length === 0
        ? tRich("cloneRepository.signIn.none", {
            host,
            link: (chunks) => <Link to={SETTINGS_CONNECTIONS}>{chunks}</Link>,
          })
        : t("cloneRepository.signIn.hint");

  return (
    <>
      <TextInput
        label={t("cloneRepository.url.label")}
        description={t("cloneRepository.url.description")}
        value={value.url}
        onChange={(next) => onChange((draft) => ({ ...draft, url: next }))}
        placeholder="https://github.com/owner/repo.git"
        controlClassName="input--mono"
        autoComplete="off"
        hasSpellCheck={false}
        hasAutoFocus={hasAutoFocus}
        isDisabled={disabled}
      />
      <TextInput
        label={t("cloneRepository.branch.label")}
        description={t("cloneRepository.branch.description")}
        isOptional
        value={value.branch}
        onChange={(next) => onChange((draft) => ({ ...draft, branch: next }))}
        placeholder={t("cloneRepository.branch.placeholder")}
        controlClassName="input--mono"
        autoComplete="off"
        hasSpellCheck={false}
        isDisabled={disabled}
      />
      <Selector
        label={t("cloneRepository.signIn.label")}
        value={value.connectionId}
        onChange={(next) => {
          chosen.current = true;
          onChange((draft) => ({ ...draft, connectionId: next ?? "" }));
        }}
        isDisabled={disabled}
        options={[
          { value: "", label: t("cloneRepository.signIn.git"), description: t("cloneRepository.signIn.gitDescription") },
          ...credentials.map((credential) => ({
            value: credential.connection_id,
            label: t("cloneRepository.signIn.connection", { name: credential.name }),
            description: t("cloneRepository.signIn.connectionDescription", { host }),
          })),
        ]}
      />
      <p className="form-hint clone-form__hint">{signInHint}</p>
      <ParentFolder
        label={t("cloneRepository.parent.label")}
        hint={t("cloneRepository.parent.hintChosen")}
        value={value.parent}
        root={options?.root}
        onBrowse={onBrowse}
        disabled={disabled}
      />
      <TextInput
        label={t("cloneRepository.folder.label")}
        isOptional
        value={value.folder}
        onChange={(next) => onChange((draft) => ({ ...draft, folder: next }))}
        placeholder={repoFolder(value.url) || t("cloneRepository.folder.placeholder")}
        description={
          parent && folder ? t("cloneRepository.folder.into", { path: `${parent.replace(/\/+$/, "")}/${folder}` }) : undefined
        }
        controlClassName="input--mono"
        autoComplete="off"
        hasSpellCheck={false}
        isDisabled={disabled}
      />
    </>
  );
}

/** What git is doing, in the panel's words. */
function phaseLabel(phase: ClonePhase): string {
  switch (phase) {
    case "connecting":
      return t("cloneRepository.phase.connecting");
    case "preparing":
      return t("cloneRepository.phase.preparing");
    case "receiving":
      return t("cloneRepository.phase.receiving");
    case "resolving":
      return t("cloneRepository.phase.resolving");
    case "checkout":
      return t("cloneRepository.phase.checkout");
    default:
      return t("cloneRepository.phase.connecting");
  }
}

/**
 * A running clone's progress: git's phase, how far into it, what it
 * received. compact drops the folder, for a dialog's footer.
 */
export function CloneProgress({ job, compact = false }: { job: CloneJob; compact?: boolean }): ReactNode {
  const known = job.percent >= 0;
  // git's rate means something only while it downloads.
  const transfer = job.phase === "receiving" ? job.transfer : undefined;
  return (
    <span className={`clone-progress${compact ? " clone-progress--compact" : ""}`}>
      <ProgressBar
        label={phaseLabel(job.phase)}
        value={known ? job.percent : 0}
        isIndeterminate={!known}
        hasValueLabel={known}
      />
      {compact ? (
        transfer ? <span className="clone-progress__detail mono tabular">{transfer}</span> : null
      ) : (
        <span className="form-hint clone-progress__detail">
          <span className="mono">{job.path}</span>
          {transfer ? <span className="mono tabular"> · {transfer}</span> : null}
        </span>
      )}
    </span>
  );
}

/** A clone that ended without a folder: cancelled, or failed with job.error. */
export class CloneEnded extends Error {
  constructor(readonly job: CloneJob) {
    super(job.state === "canceled" ? t("cloneRepository.canceled") : t("error.clone_failed", { detail: job.error ?? "" }));
    this.name = "CloneEnded";
  }

  get canceled(): boolean {
    return this.job.state === "canceled";
  }
}

const POLL_MS = 500;
/** Polls in a row that may fail (a restart, a dropped connection) before the clone is given up. */
const POLL_FAILURES = 5;

/**
 * Runs clone jobs: run starts one and resolves with it once git is done, or
 * throws CloneEnded (failed or cancelled) or the request's own error; job is
 * the latest state while it runs. A clone still running when its form goes
 * away is cancelled, so no folder is left half written.
 */
export function useCloneJob(): {
  job: CloneJob | null;
  running: boolean;
  run: (input: CloneInput) => Promise<CloneJob>;
  cancel: () => Promise<void>;
  reset: () => void;
} {
  const [job, setJob] = useState<CloneJob | null>(null);
  const current = useRef<string | null>(null);

  useEffect(
    () => () => {
      const id = current.current;
      current.current = null;
      if (id) void cancelCloneJob(id).catch(() => undefined);
    },
    [],
  );

  const run = useCallback(async (input: CloneInput): Promise<CloneJob> => {
    let latest = await startClone(input);
    const id = latest.id;
    current.current = id;
    setJob(latest);
    let failures = 0;
    while (latest.state === "running") {
      await new Promise((resolve) => window.setTimeout(resolve, POLL_MS));
      // reset() or a newer run let this one go.
      if (current.current !== id) throw new CloneEnded({ ...latest, state: "canceled" });
      try {
        latest = await getCloneJob(id);
        failures = 0;
      } catch (failure) {
        failures += 1;
        if (failures >= POLL_FAILURES) {
          current.current = null;
          throw failure;
        }
        continue;
      }
      if (current.current === id) setJob(latest);
    }
    if (current.current === id) current.current = null;
    if (latest.state !== "done") throw new CloneEnded(latest);
    return latest;
  }, []);

  const cancel = useCallback(async () => {
    const id = current.current;
    if (!id) return;
    const ended = await cancelCloneJob(id);
    if (current.current === id) setJob(ended);
  }, []);

  const reset = useCallback(() => {
    current.current = null;
    setJob(null);
  }, []);

  return { job, running: job?.state === "running", run, cancel, reset };
}
