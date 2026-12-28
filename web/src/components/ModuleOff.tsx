import type { ReactNode } from "react";
import type { ModuleKey } from "../lib/api";
import { moduleLabel, MODULES_SETTINGS_HREF } from "../lib/modules";
import { t } from "../i18n";
import { Link } from "../lib/router";
import { EmptyState } from "./EmptyState";

/**
 * The page of a module that is off in this project: what happened
 * and where to switch it back on. Nothing was deleted, so turning it on
 * shows everything again.
 */
export function ModuleOff({ module }: { module: ModuleKey }): ReactNode {
  const label = moduleLabel(module);
  return (
    <section className="page">
      <EmptyState
        headingLevel={1}
        title={t("moduleOff.title", { module: label })}
        body={t("moduleOff.body", { module: label })}
        action={
          <Link to={MODULES_SETTINGS_HREF} className="btn btn--sm">
            {t("moduleOff.action")}
          </Link>
        }
      />
    </section>
  );
}
