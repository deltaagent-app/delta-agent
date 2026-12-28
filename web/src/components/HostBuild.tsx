import type { ReactNode } from "react";
import type { RuntimeHealth } from "../lib/api";
import { formatDateTime } from "../lib/format";
import { t, tRich } from "../i18n";
import { Icon } from "./Icon";

/** The host's build when the direct backend is live and answering. */
function liveHost(runtime: RuntimeHealth | null | undefined) {
  if (!runtime?.ok || runtime.backend !== "direct" || !runtime.host) return null;
  return runtime.host;
}

/** Settings › Runtime row: the build the terminal host runs and since when. */
export function HostBuildRow({ runtime }: { runtime: RuntimeHealth | null | undefined }): ReactNode {
  const host = liveHost(runtime);
  if (!runtime || !host) return null;
  const meta = t("hostBuild.row.meta", {
    hasStarted: host.started ? "yes" : "no",
    started: host.started ? formatDateTime(host.started) : "",
    relation: host.status === "current" ? "current" : host.status === "older" ? "older" : "other",
    version: host.server_version,
  });
  return (
    <div className="settings-row">
      <dt>{t("hostBuild.row.label")}</dt>
      <dd className="settings-row__stack settings-row__stack--wrap">
        <span className="mono">{runtime.version ?? t("hostBuild.unknown")}</span>
        <span className="host-build__meta">{meta}</span>
      </dd>
    </div>
  );
}

/**
 * The caution Settings shows while the terminal host runs other code than
 * the server. A running host keeps the binary it started from and stopping
 * it ends every agent in it, so this says both, and whether the server can
 * replace it on its own once it runs nothing.
 */
export function HostBuildCallout({ runtime }: { runtime: RuntimeHealth | null | undefined }): ReactNode {
  const host = liveHost(runtime);
  if (!runtime || !host || host.status === "current") return null;
  const older = host.status === "older";
  return (
    <div className="callout callout--warning host-build__callout" role="status">
      <Icon name="warning" size={15} />
      <div className="callout__body">
        <p className="callout__title">
          {older ? t("hostBuild.callout.titleOlder") : t("hostBuild.callout.titleOther")}
        </p>
        <p className="callout__text">
          {tRich("hostBuild.callout.body", {
            build: <span className="mono">{runtime.version ?? t("hostBuild.callout.unknownBuild")}</span>,
            hasStarted: host.started ? "yes" : "no",
            started: host.started ? formatDateTime(host.started) : "",
            server: <span className="mono">{host.server_version}</span>,
            tail: !older ? "none" : host.started ? "replaces" : "predates",
            code: (chunks) => <code className="code-inline">{chunks}</code>,
          })}
        </p>
      </div>
    </div>
  );
}
