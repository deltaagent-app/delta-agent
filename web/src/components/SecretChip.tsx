import type { ReactNode } from "react";
import { t } from "../i18n";
import { Icon } from "./Icon";

/**
 * The agent asked to use one or more always-ask secrets and is waiting for
 * the human to allow or deny them in the task. Renders nothing at zero.
 */
export function SecretChip({ count }: { count?: number }): ReactNode {
  if (!count) return null;
  return (
    <span
      className="waiting-chip"
      title={t("secretChip.title", { count })}
    >
      <Icon name="key" size={11} />
      {t("secretChip.label")}
    </span>
  );
}
