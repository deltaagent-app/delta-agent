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
  type SandboxState,
  type SandboxView,
} from "../lib/api";
import { TextInput } from "../lib/astryx";
import { formatDateTime } from "../lib/format";
import { sandboxLevelText, type SandboxDraft } from "../lib/sandbox";
import { stateText } from "../lib/sandboxMove";
import { isAdmin, useViewer } from "../lib/viewer";
import { HostNoteFacts, SandboxChanges } from "./SandboxMoveDialog";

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
 * Where the project's new tasks run, in the sandbox or on the host, the way to
 * the other, and the hosts and limits they get in the sandbox on top of the
 * server's. An admin changes all of it; everyone else reads it. Going to the
 * other place has a dialog of its own (SandboxMoveDialog), never Save. Without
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
  /** Shows everything that changes there, where the admin can confirm it; the place it is at is for its note. */
  onMove: (to: SandboxState) => void;
  disabled: boolean;
}): ReactNode {
  const admin = isAdmin(useViewer().role);
  const titleId = useId();
  const enabled = Boolean(project.sandbox);
  const state: SandboxState = enabled ? "sandbox" : "host";
  const options = { enabled, scope: project.id };
  const image = useApi((signal) => getProjectContainerImage(project.id, signal), [], options);
  const view = useApi((signal) => getProjectSandbox(project.id, signal), [], options);
  const history = useApi((signal) => listSandboxMoves(project.id, signal), [state, project.host_note?.at], { enabled: admin, scope: project.id });
  const off = disabled || !admin;
  const set = (next: Partial<SandboxDraft>) => onChange({ ...value, ...next });
  const server = view.data?.server;
  return (
    <section className="sandbox-field" aria-labelledby={titleId}>
      <h3 className="sandbox-field__title" id={titleId}>{t("sandboxField.title")}</h3>
      <p className="sandbox-field__state">
        <strong>{stateText(state)}</strong>
        {enabled ? t("sandboxField.state.sandbox") : t("sandboxField.state.host")}
      </p>
      {project.host_note ? <p className="sandbox-field__state"><HostNoteFacts note={project.host_note} /></p> : null}
      {admin ? (
        <div className="sandbox-field__moves">
          <Button
            label={enabled ? t("sandboxField.move.host") : t("sandboxField.move.sandbox")}
            size="sm"
            onClick={() => onMove(enabled ? "host" : "sandbox")}
            isDisabled={disabled}
          />
          {enabled ? null : (
            <Button
              label={project.host_note ? t("sandboxField.note.change") : t("sandboxField.note.add")}
              size="sm"
              variant="ghost"
              onClick={() => onMove("host")}
              isDisabled={disabled}
            />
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

/** One line of the history: the project was created there, went there, or got another note. */
function moveText(move: SandboxMove): string {
  const facts = { who: move.by || t("sandboxMove.someone"), date: formatDateTime(move.at) };
  if (!move.from) return t("sandboxField.history.created", { to: stateText(move.to), ...facts });
  if (move.from === move.to) return t("sandboxField.history.noteChanged", facts);
  return t("sandboxField.history.move", { from: stateText(move.from), to: stateText(move.to), ...facts });
}

/** Who chose the sandbox or the host and when, with everything each change did. */
function MoveHistory({ moves }: { moves: SandboxMove[] }): ReactNode {
  return (
    <details className="sandbox-field__history">
      <summary>{t("sandboxField.history.title", { count: moves.length })}</summary>
      <ol>
        {moves.map((move) => (
          <li key={move.id}>
            <details>
              <summary>
                {moveText(move)}
              </summary>
              {move.note ? <p className="form-hint">{t("sandboxField.history.note", { note: move.note })}</p> : null}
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
