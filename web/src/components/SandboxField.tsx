import { Banner } from "@astryxdesign/core/Banner";
import { Button } from "@astryxdesign/core/Button";
import { CheckboxInput } from "@astryxdesign/core/CheckboxInput";
import { Selector } from "@astryxdesign/core/Selector";
import { TextArea } from "@astryxdesign/core/TextArea";
import { useId, type ReactNode } from "react";
import { useApi } from "../hooks/useApi";
import { t } from "../i18n";
import {
  getProjectContainerImage,
  getProjectSandbox,
  listSandboxMoves,
  type Project,
  type SandboxMove,
  type SandboxMoveTarget,
  type SandboxState,
  type SandboxView,
} from "../lib/api";
import { TextInput } from "../lib/astryx";
import { formatDateTime } from "../lib/format";
import { sandboxLevelText, type SandboxDraft } from "../lib/sandbox";
import { stateText } from "../lib/sandboxMove";
import { isAdmin, useViewer } from "../lib/viewer";
import { ExceptionFacts, SandboxChanges } from "./SandboxMoveDialog";

/** The limit that holds while a field is empty, with its level, and the most it takes. */
function limitHint(above: string | undefined, level: string, maximum: string | undefined): string {
  const now = above
    ? t("sandbox.from.value", { value: above, from: sandboxLevelText(level) })
    : t("sandboxField.limit.none");
  return maximum
    ? t("sandboxField.limit.hintMax", { value: now, maximum })
    : t("sandboxField.limit.hint", { value: now });
}

/** CPUs and memory side by side; empty follows the level above. */
export function SandboxLimitFields({ cpus, memory, onChange, above, levels, maximum, disabled }: {
  cpus: string;
  memory: string;
  onChange: (next: { cpus?: string; memory?: string }) => void;
  above?: { cpus?: string; memory?: string };
  /** Where each limit of above comes from. */
  levels: { cpus: string; memory: string };
  maximum?: SandboxView["maximum"];
  disabled: boolean;
}): ReactNode {
  return (
    <div className="sandbox-field__limits">
      <TextInput
        label={t("sandboxField.cpus.label")}
        description={above ? limitHint(above.cpus, levels.cpus, maximum?.cpus) : undefined}
        isOptional
        value={cpus}
        onChange={(value) => onChange({ cpus: value })}
        placeholder={above?.cpus}
        isDisabled={disabled}
      />
      <TextInput
        label={t("sandboxField.memory.label")}
        description={above ? limitHint(above.memory, levels.memory, maximum?.memory) : undefined}
        isOptional
        value={memory}
        onChange={(value) => onChange({ memory: value })}
        placeholder={above?.memory}
        isDisabled={disabled}
      />
    </div>
  );
}

/**
 * Where the project's new tasks run, the way to another place, and the hosts
 * and limits they get in the sandbox on top of the server's. An admin moves
 * the project and changes the settings; everyone else reads them. A move is
 * made in a dialog of its own (SandboxMoveDialog), never with Save. Without
 * containers a start needs bubblewrap on the server itself and a network
 * through the gateway, and fails elsewhere, so the field says when they are off.
 */
export function SandboxField({ project, value, onChange, personal, onPersonalChange, onMove, disabled }: {
  project: Project;
  value: SandboxDraft;
  onChange: (value: SandboxDraft) => void;
  /** The person's own instructions and skills come along, read-only. */
  personal: boolean;
  onPersonalChange: (value: boolean) => void;
  /** Shows everything a move changes, where the admin can make it. */
  onMove: (to: SandboxMoveTarget) => void;
  disabled: boolean;
}): ReactNode {
  const admin = isAdmin(useViewer().role);
  const titleId = useId();
  const enabled = Boolean(project.sandbox);
  const state: SandboxState = enabled ? "sandbox" : project.sandbox_exception ? "outside" : "off";
  const options = { enabled, scope: project.id };
  const image = useApi((signal) => getProjectContainerImage(project.id, signal), [], options);
  const view = useApi((signal) => getProjectSandbox(project.id, signal), [], options);
  const history = useApi((signal) => listSandboxMoves(project.id, signal), [state], { enabled: admin, scope: project.id });
  const off = disabled || !admin;
  const set = (next: Partial<SandboxDraft>) => onChange({ ...value, ...next });
  const server = view.data?.server;
  const back = history.data?.back;
  return (
    <section className="sandbox-field" aria-labelledby={titleId}>
      <h3 className="sandbox-field__title" id={titleId}>{t("sandboxField.title")}</h3>
      <p className="sandbox-field__state">
        <strong>{stateText(state)}</strong>{" "}
        {state === "sandbox" ? t("sandboxField.state.sandbox") : state === "outside" ? t("sandboxField.state.outside") : t("sandboxField.state.off")}
      </p>
      {project.sandbox_exception ? <p className="sandbox-field__state"><ExceptionFacts exception={project.sandbox_exception} /></p> : null}
      {admin ? (
        <div className="sandbox-field__moves">
          {enabled ? null : <Button label={t("sandboxField.move.sandbox")} size="sm" onClick={() => onMove("sandbox")} isDisabled={disabled} />}
          {back ? <Button label={t("sandboxField.move.back")} size="sm" onClick={() => onMove("back")} isDisabled={disabled} /> : null}
          {state === "outside" ? null : (
            <Button label={t("sandboxField.move.outside")} size="sm" variant="ghost" onClick={() => onMove("outside")} isDisabled={disabled} />
          )}
        </div>
      ) : (
        <p className="form-hint">{t("sandboxField.descriptionAdmin")}</p>
      )}
      {history.data?.moves.length ? <MoveHistory moves={history.data.moves} /> : null}
      {enabled ? (
        <CheckboxInput
          size="sm"
          label={t("sandboxField.personal.label")}
          description={t("sandboxField.personal.description")}
          value={personal}
          onChange={onPersonalChange}
          isDisabled={off}
          className="checkbox-row"
        />
      ) : null}
      <div aria-live="polite">
        {enabled && image.data && !image.data.enabled ? (
          <p className="sandbox-field__warning">{t("sandboxField.noContainers")}</p>
        ) : null}
      </div>
      {enabled ? (
        <div className="sandbox-field__settings">
          <Selector
            label={t("sandboxField.network.label")}
            description={value.direct ? undefined : t("sandboxField.network.gatewayHint")}
            value={value.direct ? "direct" : "gateway"}
            onChange={(next) => set({ direct: next === "direct" })}
            isDisabled={off}
            options={[
              { value: "gateway", label: t("sandboxField.network.gateway") },
              { value: "direct", label: t("sandboxField.network.direct") },
            ]}
          />
          {value.direct ? (
            <Banner
              status="warning"
              title={t("sandboxField.network.directTitle")}
              description={image.data && !image.data.enabled
                ? t("sandboxField.network.directNoContainers")
                : t("sandboxField.network.directHint")}
            />
          ) : null}
          <TextArea
            label={t("sandboxField.hosts.label")}
            description={t("sandboxField.hosts.description")}
            isOptional
            rows={3}
            value={value.hosts}
            onChange={(hosts) => set({ hosts })}
            placeholder={"registry.example.com\ndb.internal:5432"}
            isDisabled={off}
          />
          {server ? (
            <p className="form-hint form-hint--fixed sandbox-field__from">
              {server.hosts.length
                ? t("sandboxField.hosts.server", { hosts: server.hosts.join(", ") })
                : t("sandboxField.hosts.serverNone")}
            </p>
          ) : null}
          <SandboxLimitFields
            cpus={value.cpus}
            memory={value.memory}
            onChange={set}
            above={server}
            levels={{ cpus: "server", memory: "server" }}
            maximum={view.data?.maximum}
            disabled={off}
          />
        </div>
      ) : null}
    </section>
  );
}

/** Who moved the project and when, with everything each move changed. */
function MoveHistory({ moves }: { moves: SandboxMove[] }): ReactNode {
  return (
    <details className="sandbox-field__history">
      <summary>{t("sandboxField.history.title", { count: moves.length })}</summary>
      <ol>
        {moves.map((move) => (
          <li key={move.id}>
            <details>
              <summary>
                {t("sandboxField.history.move", {
                  from: stateText(move.from),
                  to: stateText(move.to),
                  who: move.by || t("sandboxMove.someone"),
                  date: formatDateTime(move.at),
                })}
                {move.undone_at ? <> <span className="archived-badge">{t("sandboxField.history.undone")}</span></> : null}
              </summary>
              {move.reason ? <p className="form-hint">{t("sandboxField.history.reason", { reason: move.reason })}</p> : null}
              {move.changes.length
                ? <SandboxChanges changes={move.changes} from={move.from} to={move.to} />
                : <p className="form-hint">{t("sandboxMove.none")}</p>}
            </details>
          </li>
        ))}
      </ol>
    </details>
  );
}
