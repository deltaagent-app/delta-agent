import type { ReactNode } from "react";
import { getSecretsKey, listConnections, listSecrets } from "../lib/api";
import { useApi } from "../hooks/useApi";
import { t } from "../i18n";
import { useProject } from "../lib/project";
import { useServerEvents } from "../lib/serverEvents";
import { Icon } from "../components/Icon";
import {
  ConnectionsPanel,
  SETTINGS_CONNECTIONS,
  SecretsKeyNotice,
  SecretsPanel,
  mergeConnection,
} from "../components/Credentials";
import { Button } from "@astryxdesign/core/Button";
import { PageTitle } from "../components/PageHelp";

/**
 * The selected project's view of connections and secrets. Connections and
 * shared secrets are defined once and shared from the global settings; here a
 * project switches each connection it is shared with on or off, and keeps its
 * own secrets. Credential values are write-only: the page only ever shows
 * their names.
 */
export function Connections(): ReactNode {
  const { project } = useProject();
  const connectionsApi = useApi((signal) => listConnections(signal), []);
  const secretsApi = useApi((signal) => listSecrets(signal), [project?.id], {
    enabled: Boolean(project),
  });
  const keyApi = useApi((signal) => getSecretsKey(signal), []);

  useServerEvents((event) => {
    if (event.type === "connection.updated" || event.type === "resync") connectionsApi.refresh();
    if ((event.type === "secret.updated" || event.type === "resync") && project) {
      secretsApi.refresh();
    }
    if (
      event.type === "connection.updated" ||
      event.type === "secret.updated" ||
      event.type === "resync"
    ) {
      keyApi.refresh();
    }
  });

  return (
    <section className="page page--connections">
      <header className="page__header">
        <div>
          <PageTitle topic="connections">{t("nav.connections")}</PageTitle>
          <p className="page__subtitle">
            {t("connections.subtitle")}
          </p>
        </div>
        <div className="page__actions">
          <Button
            href={SETTINGS_CONNECTIONS}
            label={t("connections.sharing")}
            variant="ghost"
            size="sm"
            icon={<Icon name="settings" size={13} />}
          />
          <Button
            label={t("common.refresh")}
            variant="ghost"
            size="sm"
            icon={<Icon name="retry" size={13} />}
            onClick={() => {
              connectionsApi.refresh();
              if (project) secretsApi.refresh();
              keyApi.refresh();
            }}
          />
        </div>
      </header>

      <div className="settings-stack connections-stack">
        {keyApi.data ? (
          <SecretsKeyNotice
            status={keyApi.data}
            onChanged={(next) => {
              keyApi.setData(next);
              connectionsApi.refresh();
              if (project) secretsApi.refresh();
            }}
          />
        ) : null}
        <ConnectionsPanel
          project={project}
          connections={connectionsApi.data?.connections ?? null}
          loading={connectionsApi.loading}
          error={connectionsApi.error}
          onRetry={connectionsApi.refresh}
          onChanged={(next) =>
            connectionsApi.setData((current) => ({
              connections: mergeConnection(current?.connections ?? [], next),
            }))
          }
          onRemoved={(id) =>
            connectionsApi.setData((current) => ({
              connections: (current?.connections ?? []).filter((item) => item.id !== id),
            }))
          }
        />
        <SecretsPanel
          project={project}
          secrets={secretsApi.data?.secrets ?? null}
          shared={secretsApi.data?.shared ?? null}
          loading={secretsApi.loading}
          error={secretsApi.error}
          onRetry={secretsApi.refresh}
          onChanged={secretsApi.refresh}
        />
      </div>
    </section>
  );
}
