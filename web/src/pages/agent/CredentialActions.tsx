import type { ReactNode } from "react";
import { CheckboxInput } from "@astryxdesign/core/CheckboxInput";
import { TextArea } from "@astryxdesign/core/TextArea";
import { Icon } from "../../components/Icon";
import { t } from "../../i18n";
import type { AgentAction } from "../../lib/api";
import { TextInput } from "../../lib/astryx";
import { formatList } from "../../lib/format";
import { Link } from "../../lib/router";
import { Becomes, type ActionWords } from "./IssueChange";

/*
 * The cards of save_secret and save_connection
 * (internal/orchestrator/thread_secret_actions.go, thread_connection_actions.go):
 * what is stored, which projects get it, for a connection the exact command or
 * address, and what follows. All but the reason is what the server found; the
 * agent gives names and never a value.
 *
 * TypedValues are the fields for those values. The person's answer sends them
 * once; they are kept in the state of the card only, never in a draft.
 */

export const isCredentialAction = ({ name }: AgentAction) => name === "save_secret" || name === "save_connection";

interface CardProject { id: string; name: string }

interface SecretShown {
  name: string;
  description: string;
  always_ask: boolean;
  scope?: string;
  projects?: CardProject[];
}

interface ConnectionShown {
  name: string;
  description: string;
  kind: string;
  transport?: string;
  command?: string;
  args?: string[];
  url?: string;
  enabled: boolean;
  auto_approve_tools: boolean;
  scope: string;
  projects?: CardProject[];
}

const texts = (value: unknown): string[] => (Array.isArray(value) ? value.filter((text): text is string => typeof text === "string") : []);

export function credentialActionWords(action: AgentAction): ActionWords | undefined {
  if (!isCredentialAction(action)) return undefined;
  const words = { title: action.title, kind: action.name === "save_secret" ? "secret" : "connection", change: action.input.from ? "yes" : "no" };
  return {
    ask: t("agentAction.credential.ask", words),
    accept: t("agentAction.credential.accept", words),
    running: t("agentAction.credential.running", words),
    failed: t("agentAction.credential.failed", words),
    rejected: t("agentAction.credential.rejected", words),
  };
}

function Row({ label, children }: { label: string; children: ReactNode }): ReactNode {
  return <div><dt>{label}</dt><dd>{children}</dd></div>;
}

/** One value of the card, with what it is now when that differs. */
function Value<T>({ from, to, field, show }: { from?: T; to: T; field: (shown: T) => unknown; show: (shown: T) => ReactNode }): ReactNode {
  const moved = from !== undefined && JSON.stringify(field(from) ?? "") !== JSON.stringify(field(to) ?? "");
  return <Becomes now={moved ? show(from as T) : undefined}>{show(to)}</Becomes>;
}

const reach = ({ scope, projects }: { scope?: string; projects?: CardProject[] }) =>
  scope === "projects"
    ? projects?.length ? formatList(projects.map(({ name }) => name)) : t("agentAction.credential.noProject")
    : t("credentials.share.allProjects");

const orNone = (text: string) => text || t("agentAction.credential.none");

function Reason({ input }: { input: Record<string, unknown> }): ReactNode {
  return typeof input.reason === "string" && input.reason ? <Row label={t("agentAction.ownWords")}><q>{input.reason}</q></Row> : null;
}

function Effects({ children }: { children: ReactNode }): ReactNode {
  return <Row label={t("agentAction.protected.effects")}><ul className="agent-action__effects">{children}</ul></Row>;
}

function AskedSecret({ action, effects }: { action: AgentAction; effects: boolean }): ReactNode {
  const { input, project } = action;
  const to = input.to as SecretShown;
  const from = input.from as SecretShown | undefined;
  const names = (list: (secret: SecretShown) => ReactNode, field: (secret: SecretShown) => unknown) => <Value from={from} to={to} field={field} show={list} />;
  return (
    <>
      <Row label={t("agentAction.credential.name")}>{names((s) => <code>{s.name}</code>, (s) => s.name)}</Row>
      <Row label={t("agentAction.credential.description")}>{names((s) => orNone(s.description), (s) => s.description)}</Row>
      <Row label={t("agentAction.credential.projects")}>
        {input.project_id ? project?.name ?? t("workSources.access.none") : names(reach, (s) => [s.scope, s.projects])}
      </Row>
      <Row label={t("agentAction.credential.reading")}>
        {names((s) => t("agentAction.credential.asks", { asks: s.always_ask ? "yes" : "no" }), (s) => s.always_ask)}
      </Row>
      <Row label={t("agentAction.credential.value")}>
        {t("agentAction.credential.valueIs", { how: !input.new_value ? "kept" : !effects ? "typed" : from ? "replaced" : "new" })}
      </Row>
      {effects ? (
        <Effects>
          <li>{t("agentAction.credential.effect.secret", { asks: to.always_ask ? "yes" : "no" })}</li>
          {from && from.name !== to.name ? <li>{t("agentAction.credential.effect.renamed", { name: from.name })}</li> : null}
        </Effects>
      ) : null}
    </>
  );
}

/** A command with each argument apart, and one with a space in quotes so that it is not read as two. */
function Command({ connection: { command = "", args = [] } }: { connection: ConnectionShown }): ReactNode {
  return <span className="agent-credential__command">{[command, ...args].map((part, i) => <code key={i}>{part === "" || /[\s"]/.test(part) ? JSON.stringify(part) : part}</code>)}</span>;
}

function AskedConnection({ action, effects }: { action: AgentAction; effects: boolean }): ReactNode {
  const { input } = action;
  const to = input.to as ConnectionShown;
  const from = input.from as ConnectionShown | undefined;
  const shows = (list: (connection: ConnectionShown) => ReactNode, field: (connection: ConnectionShown) => unknown) => <Value from={from} to={to} field={field} show={list} />;
  const [values, kept, removed] = [texts(input.values), texts(input.kept), texts(input.removed)];
  const off = (input.off_in as CardProject[] | undefined) ?? [];
  const runs = Boolean(to.command);
  const hasValues = values.length + kept.length > 0;
  return (
    <>
      <Row label={t("agentAction.credential.name")}>{shows((c) => <code>{c.name}</code>, (c) => c.name)}</Row>
      <Row label={t("agentAction.credential.description")}>{shows((c) => orNone(c.description), (c) => c.description)}</Row>
      <Row label={t("agentAction.credential.kind")}>
        {shows((c) => t("agentAction.credential.kindIs", { kind: c.kind, transport: c.transport || "none" }), (c) => [c.kind, c.transport])}
      </Row>
      {runs || from?.command ? (
        <Row label={t("agentAction.credential.command")}>{shows((c) => (c.command ? <Command connection={c} /> : t("agentAction.credential.none")), (c) => [c.command ?? "", c.args ?? []])}</Row>
      ) : null}
      {to.url || from?.url ? (
        <Row label={t("agentAction.credential.address")}>{shows((c) => (c.url ? <code>{c.url}</code> : t("agentAction.credential.none")), (c) => c.url)}</Row>
      ) : null}
      <Row label={t("agentAction.credential.values")}>
        {values.length + kept.length + removed.length ? (
          <ul className="agent-action__effects">
            {values.length ? <li>{t("agentAction.credential.values.typed", { names: formatList(values), done: effects ? "no" : "yes" })}</li> : null}
            {kept.length ? <li>{t("agentAction.credential.values.kept", { names: formatList(kept) })}</li> : null}
            {removed.length ? <li>{t("agentAction.credential.values.removed", { names: formatList(removed) })}</li> : null}
          </ul>
        ) : t("agentAction.credential.none")}
      </Row>
      <Row label={t("agentAction.credential.projects")}>
        {shows(reach, (c) => [c.scope, c.projects])}
        {off.length ? <> {t("credentials.share.switchedOff", { projects: formatList(off.map(({ name }) => name)) })}</> : null}
      </Row>
      <Row label={t("agentAction.credential.state")}>{shows((c) => t("agentAction.credential.enabled", { on: c.enabled ? "yes" : "no" }), (c) => c.enabled)}</Row>
      {to.kind === "mcp" ? (
        <Row label={t("agentAction.credential.tools")}>{shows((c) => t("agentAction.credential.autoApprove", { on: c.auto_approve_tools ? "yes" : "no" }), (c) => c.auto_approve_tools)}</Row>
      ) : null}
      {effects ? (
        <Effects>
          {to.enabled ? (
            <li>
              {to.kind === "api" ? t("agentAction.credential.effect.api") : runs
                ? t("agentAction.credential.effect.command", { values: hasValues ? "yes" : "no" })
                : t("agentAction.credential.effect.address", { values: hasValues ? "yes" : "no" })}
            </li>
          ) : <li>{t("agentAction.credential.effect.off")}</li>}
          {input.redirected ? <li><strong>{t("agentAction.credential.effect.redirected", { names: formatList(kept) })}</strong></li> : null}
        </Effects>
      ) : null}
    </>
  );
}

/** What is stored and what follows from it; `effects` false once it is over. */
export function AskedCredential({ action, effects = true }: { action: AgentAction; effects?: boolean }): ReactNode {
  return (
    <div className="agent-file__shared-body">
      <dl className="agent-action__input agent-change__fields">
        {action.name === "save_secret" ? <AskedSecret action={action} effects={effects} /> : <AskedConnection action={action} effects={effects} />}
        <Reason input={action.input} />
      </dl>
    </div>
  );
}

export function MadeCredential({ action }: { action: AgentAction }): ReactNode {
  const words = { title: action.title, kind: action.name === "save_secret" ? "secret" : "connection", change: action.input.from ? "yes" : "no" };
  return (
    <>
      <p className="agent-filed__item">
        <Icon name="check" size={12} />
        <span className="agent-filed__main">
          <Link to="/connections" className="agent-filed__link">
            <span className="agent-filed__name">{t("agentAction.credential.done", words)}</span>
          </Link>
        </span>
      </p>
      <AskedCredential action={action} effects={false} />
    </>
  );
}

/** The fields for the values only the person has. */
export function TypedValues({ action, values, onChange, lines, onLines, disabled }: {
  action: AgentAction;
  values: Record<string, string>;
  onChange: (values: Record<string, string>) => void;
  /** Shown as text over several lines, for a key file. */
  lines: boolean;
  onLines: (on: boolean) => void;
  disabled: boolean;
}): ReactNode {
  const names = action.typed ?? [];
  if (!names.length) return null;
  return (
    <div className="agent-credential__typed">
      {names.map((name) => {
        const field = {
          label: action.name === "save_secret" ? t("agentAction.credential.type", { name: action.title }) : t("agentAction.credential.type", { name }),
          value: values[name] ?? "",
          onChange: (value: string) => onChange({ ...values, [name]: value }),
          isDisabled: disabled,
          hasSpellCheck: false,
        };
        return lines ? <TextArea key={name} rows={4} {...field} /> : <TextInput key={name} type="password" autoComplete="new-password" {...field} />;
      })}
      {action.name === "save_secret" ? (
        <CheckboxInput size="sm" label={t("credentials.secretDialog.multiline")} value={lines} onChange={onLines} isDisabled={disabled} />
      ) : null}
      <p className="agent-file__hint">{t("agentAction.credential.typeHint")}</p>
    </div>
  );
}
