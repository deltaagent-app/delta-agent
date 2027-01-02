import { useEffect, useState, type ReactNode } from "react";
import {
  errorMessage,
  getPermissionModes,
  isMockMode,
  permissionNote,
  type PermissionAgentMapping,
  type PermissionMode,
  type PermissionModeInfo,
  type PermissionModes,
  type Project,
  type SandboxState,
} from "../lib/api";
import { agentLabel } from "../lib/format";
import { useProject } from "../lib/project";
import { t, tRich } from "../i18n";
import { Icon } from "./Icon";
import { Selector } from "@astryxdesign/core/Selector";

/**
 * The six modes' labels and summaries, worded by the panel so they translate.
 * The server's catalogue (GET /api/permission-modes, permissionLabels in
 * internal/orchestrator/permissions.go) holds the same English: keep the two
 * in step. Everything else (flags, each CLI's note, the order, a mode this
 * build does not know) comes from the catalogue.
 */
function fallbackLabel(mode: PermissionMode): string {
  switch (mode) {
    case "cli":
      return t("permissionModeField.fallback.cli");
    case "read_only":
      return t("permissionModeField.fallback.readOnly");
    case "ask":
      return t("permissionModeField.fallback.ask");
    case "edit":
      return t("permissionModeField.fallback.edit");
    case "sandbox":
      return t("permissionModeField.fallback.sandbox");
    case "full":
      return t("permissionModeField.fallback.full");
  }
}

function modeSummary(mode: PermissionMode): string {
  switch (mode) {
    case "cli":
      return t("permissionModeField.summary.cli");
    case "read_only":
      return t("permissionModeField.summary.readOnly");
    case "ask":
      return t("permissionModeField.summary.ask");
    case "edit":
      return t("permissionModeField.summary.edit");
    case "sandbox":
      return t("permissionModeField.summary.sandbox");
    case "full":
      return t("permissionModeField.summary.full");
  }
}

/** The modes of a project in the sandbox, in display order. */
const SANDBOX_MODES: PermissionMode[] = ["read_only", "ask", "sandbox", "full"];

/** The mode a project in the sandbox runs for a stored one: what asked there, or had its own rules, is Ask first. */
function sandboxColumn(mode: string): string {
  return mode === "edit" || mode === "cli" ? "ask" : mode;
}

/** The four modes of the sandbox (sandboxLabels in permissions.go has the same English). */
function sandboxLabel(mode: string): string | undefined {
  switch (mode) {
    case "read_only":
      return t("permissionModeField.fallback.readOnly");
    case "ask":
      return t("permissionModeField.fallback.ask");
    case "sandbox":
      return t("permissionModeField.sandbox.unattended");
    case "full":
      return t("permissionModeField.fallback.full");
  }
}

function sandboxSummary(mode: string): string | undefined {
  switch (mode) {
    case "read_only":
      return t("permissionModeField.sandbox.summary.readOnly");
    case "ask":
      return t("permissionModeField.sandbox.summary.ask");
    case "sandbox":
      return t("permissionModeField.sandbox.summary.unattended");
    case "full":
      return t("permissionModeField.sandbox.summary.full");
  }
}

/** The four modes as the options of a select. */
export function sandboxModeOptions(): { value: string; label: string }[] {
  return SANDBOX_MODES.map((id) => ({ value: id, label: sandboxLabel(id) ?? id }));
}

/** Whether a project runs its tasks in the sandbox; without an id, the selected one. */
export function useProjectSandboxed(projectId?: string): boolean {
  const { projects, project } = useProject();
  return Boolean((projectId === undefined ? project : projects.find(({ id }) => id === projectId))?.sandbox);
}

const FALLBACK_ORDER: PermissionMode[] = ["cli", "read_only", "ask", "edit", "sandbox", "full"];

function knownMode(mode: string): mode is PermissionMode {
  return FALLBACK_ORDER.includes(mode as PermissionMode);
}

/** A mode's summary: the panel's own for a known mode, else the catalogue's. */
export function permissionModeSummary(
  info: Pick<PermissionModeInfo, "id" | "summary"> | undefined,
  sandboxed = false,
): string | undefined {
  if (!info) return undefined;
  if (sandboxed) return sandboxSummary(sandboxColumn(info.id)) ?? info.summary;
  return knownMode(info.id) ? modeSummary(info.id) : info.summary;
}

/* The catalogue a previous mount already loaded, so a reopened dialog has its
   labels on the first paint. Keyed like getPermissionModes' own cache. */
const resolvedCatalogue = new Map<string, PermissionModes>();

function catalogueKey(): string {
  return isMockMode() ? "mock" : "live";
}

/** The permission-mode catalogue, fetched once per page and shared. */
export function usePermissionModes(): { data: PermissionModes | null; error: unknown } {
  const [state, setState] = useState<{ data: PermissionModes | null; error: unknown }>(() => ({
    data: resolvedCatalogue.get(catalogueKey()) ?? null,
    error: null,
  }));
  useEffect(() => {
    if (state.data) return;
    let cancelled = false;
    getPermissionModes()
      .then((data) => {
        resolvedCatalogue.set(catalogueKey(), data);
        if (!cancelled) setState({ data, error: null });
      })
      .catch((error: unknown) => {
        if (!cancelled) setState({ data: null, error });
      });
    return () => {
      cancelled = true;
    };
    // Loaded once; the promise itself is cached in lib/api.
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, []);
  return state;
}

/** The catalogue entry for a mode, when the catalogue has loaded. */
export function permissionModeInfo(
  catalogue: PermissionModes | null,
  mode: string | undefined,
): PermissionModeInfo | undefined {
  return mode ? catalogue?.modes.find((item) => item.id === mode) : undefined;
}

/** A mode's display label: the panel's own for a known mode, else the catalogue's, else the raw id. */
export function permissionModeLabel(catalogue: PermissionModes | null, mode: string, sandboxed = false): string {
  if (sandboxed) return sandboxLabel(sandboxColumn(mode)) ?? mode;
  return knownMode(mode) ? fallbackLabel(mode) : (permissionModeInfo(catalogue, mode)?.label ?? mode);
}

/** One argv word as a shell would need it typed. */
function shellWord(word: string): string {
  return /^[A-Za-z0-9_@%+=:,./-]+$/.test(word) ? word : `'${word.replace(/'/g, `'\\''`)}'`;
}

/** "--permission-mode acceptEdits", quoted where a word needs it. */
function argsText(mapping: PermissionAgentMapping): string {
  return (mapping.args ?? []).map(shellWord).join(" ");
}

/**
 * Where an inherited mode comes from, for the "" option: "Project default",
 * "Template “Nightly sweep”", "Mara's default". `mode` is what it resolves
 * to now, named on the option so nobody has to guess.
 */
export interface PermissionInherit {
  source: string;
  mode?: PermissionMode | "";
}

/**
 * What a task (or, `unattended`, an automation) inherits when no mode is
 * picked, mirroring the server: the template's mode, then the one kept from
 * an archived agent, then the project's default for that kind of work. A
 * parent task's mode sits before the project's for follow-ups; none of these
 * forms creates one.
 */
export function inheritedPermission(
  layers: {
    template?: { name: string; permission_mode?: PermissionMode | "" };
    kept?: { name: string; permission_mode?: PermissionMode | "" };
    project?: Pick<Project, "permission_mode" | "unattended_permission_mode"> | null;
  },
  unattended = false,
): PermissionInherit {
  const { template, kept, project } = layers;
  if (template?.permission_mode) {
    return {
      source: t("permissionModeField.inherit.template", { name: template.name }),
      mode: template.permission_mode,
    };
  }
  if (kept?.permission_mode) {
    return {
      source: t("permissionModeField.inherit.kept", { name: kept.name }),
      mode: kept.permission_mode,
    };
  }
  return unattended
    ? {
        source: t("permissionModeField.inherit.projectAutomations"),
        mode: project?.unattended_permission_mode,
      }
    : { source: t("permissionModeField.inherit.project"), mode: project?.permission_mode };
}

/**
 * The permission mode picker: a select over the catalogue, optionally with
 * an inherit choice (""), and under it what the effective mode means for
 * the chosen agent CLI: the exact flags, its note, what the CLI's own config
 * says for "cli", and cautions for unattended or unsandboxed work.
 *
 * In a project in the sandbox (`sandboxed`) there are four modes, and the
 * sandbox decides what each allows: no flags of an agent CLI are shown.
 */
export function PermissionModeField({
  value,
  onChange,
  label = t("permissionModeField.label"),
  inherit,
  agentKind,
  unattended = false,
  sandboxed = false,
  disabled = false,
  isOptional = false,
  note,
  className,
}: {
  /** A mode id, or "" for the inherit option (only offered with `inherit`). */
  value: PermissionMode | "";
  onChange: (next: PermissionMode | "") => void;
  label?: string;
  /** Offer "" as a choice that follows another layer. */
  inherit?: PermissionInherit;
  /** The agent CLI the task resolves to; shows its flags for the mode. */
  agentKind?: string;
  /** Nobody may be watching (schedules, triggers): warn about modes that ask. */
  unattended?: boolean;
  /** The project runs its tasks in the sandbox. */
  sandboxed?: boolean;
  disabled?: boolean;
  isOptional?: boolean;
  /** One more line under the field, e.g. who the setting applies to. */
  note?: ReactNode;
  className?: string;
}): ReactNode {
  const { data: catalogue, error } = usePermissionModes();
  const modes: { id: string; label: string; summary?: string }[] = sandboxed
    ? SANDBOX_MODES.map((id) => ({ id, label: sandboxLabel(id) ?? id, summary: sandboxSummary(id) }))
    : catalogue
    ? catalogue.modes.map((mode) => ({
        id: mode.id,
        label: permissionModeLabel(catalogue, mode.id),
        summary: permissionModeSummary(mode),
      }))
    : FALLBACK_ORDER.map((id) => ({ id, label: fallbackLabel(id) }));
  // A stored mode this server does not list stays visible instead of being
  // silently swapped for another.
  const chosen = sandboxed ? sandboxColumn(value) : value;
  const unknown = chosen && !modes.some((mode) => mode.id === chosen) ? chosen : "";
  const effective = chosen || (sandboxed && inherit ? sandboxColumn(inherit.mode || "cli") : inherit?.mode) || "";
  const info = permissionModeInfo(catalogue, effective);
  const effectiveLabel = effective ? permissionModeLabel(catalogue, effective, sandboxed) : "";
  const inheritLabel = inherit
    ? inherit.mode
      ? t("permissionModeField.inherit.option", {
          source: inherit.source,
          mode: permissionModeLabel(catalogue, inherit.mode, sandboxed),
        })
      : inherit.source
    : "";

  // The selected option already names the mode (and where an inherited one
  // comes from); the description says what it does.
  const description = error && !catalogue
    ? t("permissionModeField.error.load", { error: errorMessage(error) })
    : info
      ? permissionModeSummary(info, sandboxed)
      : !catalogue
        ? t("permissionModeField.loading")
        : "";

  const mapping = info && agentKind ? info.agents[agentKind] : undefined;
  const flags = mapping ? argsText(mapping) : "";
  const env = Object.entries(mapping?.env ?? {});
  const cliDefault = agentKind ? catalogue?.cli_defaults?.[agentKind] : undefined;
  const cliName = agentKind ? agentLabel(agentKind) : "";
  const asks = sandboxed ? effective === "ask" : Boolean(info && !info.never_asks);

  return (
    <div className={`permission-mode-field ${className ?? ""}`.trim()}>
      <Selector
        label={label}
        description={description || undefined}
        isOptional={isOptional}
        value={chosen}
        onChange={(next) => onChange((next ?? "") as PermissionMode | "")}
        isDisabled={disabled}
        isLoading={!catalogue && !error}
        options={[
          ...(inherit ? [{ value: "", label: inheritLabel }] : []),
          ...(unknown ? [{ value: unknown, label: unknown }] : []),
          ...modes.map((mode) => ({
            value: mode.id,
            label: mode.label,
            ...(mode.summary ? { description: mode.summary } : {}),
          })),
        ]}
      />

      {info && agentKind && !sandboxed ? (
        <div className="permission-mode-detail">
          {info.id === "cli" ? (
            cliDefault ? (
              <p className="form-hint">
                {tRich("permissionModeField.cliDefault", {
                  agent: cliName,
                  mode: cliDefault,
                  code: (chunks) => <code className="permission-mode-detail__code">{chunks}</code>,
                })}
              </p>
            ) : null
          ) : mapping && (flags || env.length) ? (
            <div className="permission-mode-detail__adds">
              <span className="form-hint">{t("permissionModeField.adds.agent", { agent: cliName })}</span>
              {/* Shell-like: environment first, then the flags. */}
              <code className="permission-mode-detail__code">
                {[...env.map(([name, envValue]) => `${name}=${shellWord(envValue)}`), flags]
                  .filter(Boolean)
                  .join(" ")}
              </code>
            </div>
          ) : !mapping ? (
            <p className="form-hint">
              {t("permissionModeField.noFlags", { agent: cliName, mode: effectiveLabel })}
            </p>
          ) : null}
          {mapping?.container?.length ? (
            <div className="permission-mode-detail__adds">
              <span className="form-hint">
                {catalogue?.container
                  ? t("permissionModeField.adds.container", { engine: catalogue.container })
                  : t("permissionModeField.adds.containerGeneric")}
              </span>
              <code className="permission-mode-detail__code">
                {mapping.container.map(shellWord).join(" ")}
              </code>
            </div>
          ) : null}
          {mapping?.note ? <p className="form-hint">{permissionNote(mapping)}</p> : null}
        </div>
      ) : null}

      {note ? <p className="form-hint">{note}</p> : null}

      {unattended && asks ? (
        <p className="form-hint permission-mode-caution" role="status">
          <Icon name="warning" size={12} />
          <span>
            {sandboxed
              ? t("permissionModeField.sandbox.caution.unattended", { mode: effectiveLabel })
              : t("permissionModeField.caution.unattended", { mode: effectiveLabel })}
          </span>
        </p>
      ) : null}
      {info?.id === "full" && !sandboxed ? (
        <p className="form-hint permission-mode-caution">
          <Icon name="warning" size={12} />
          <span>
            {t("permissionModeField.caution.full", {
              claude: !agentKind || agentKind === "claude" ? "yes" : "no",
            })}
          </span>
        </p>
      ) : null}
    </div>
  );
}

/**
 * A compact chip naming a task's or automation's permission mode, with the
 * summary as its tooltip. Neutral, except Full auto, which is a caution.
 * `cautionOnly` is for dense lists (the dashboard, the Tasks list): there
 * the chip appears only for Full auto, the one mode that runs unconfined,
 * and every other mode stays on the task page. In the sandbox Full auto is
 * confined too, so there it is no caution.
 */
export function PermissionModeChip({
  mode,
  className,
  cautionOnly = false,
  sandboxed = false,
}: {
  mode: string | undefined;
  className?: string;
  cautionOnly?: boolean;
  sandboxed?: boolean;
}): ReactNode {
  const { data: catalogue } = usePermissionModes();
  const caution = mode === "full" && !sandboxed;
  if (!mode || (cautionOnly && !caution)) return null;
  const info = permissionModeInfo(catalogue, mode);
  const label = permissionModeLabel(catalogue, mode, sandboxed);
  return (
    <span
      className={`permission-chip ${className ?? ""}`.trim()}
      data-caution={caution || undefined}
      title={
        info
          ? t("permissionModeField.chip.titleWithSummary", { label, summary: permissionModeSummary(info, sandboxed) ?? "" })
          : t("permissionModeField.chip.title", { label })
      }
    >
      <Icon name={caution ? "warning" : "key"} size={11} />
      <span className="sr-only">{t("permissionModeField.chip.prefix")} </span>
      {label}
    </span>
  );
}

/**
 * A mode's label as plain text, for meta rows, with the summary as its
 * tooltip.
 */
export function PermissionModeName({
  mode,
  className,
  sandboxed = false,
}: {
  mode: string;
  className?: string;
  sandboxed?: boolean;
}): ReactNode {
  const { data: catalogue } = usePermissionModes();
  const info = permissionModeInfo(catalogue, mode);
  return (
    <span className={className} title={permissionModeSummary(info, sandboxed)}>
      {permissionModeLabel(catalogue, mode, sandboxed)}
    </span>
  );
}

/** Where a task runs: in Delta Agent's sandbox or on the host. Neither is a caution, so it stays neutral. */
export function RunsInChip({ state }: { state: SandboxState | undefined }): ReactNode {
  if (state !== "sandbox" && state !== "host") return null;
  const sandbox = state === "sandbox";
  return (
    <span className="permission-chip" title={sandbox ? t("sandboxMove.chip.sandbox.title") : t("sandboxMove.chip.host.title")}>
      <Icon name={sandbox ? "card" : "terminal"} size={11} />
      <span className="sr-only">{t("sandboxMove.chip.prefix")} </span>
      {sandbox ? t("sandboxMove.chip.sandbox") : t("sandboxMove.chip.host")}
    </span>
  );
}
