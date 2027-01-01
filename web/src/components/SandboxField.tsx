import { CheckboxInput } from "@astryxdesign/core/CheckboxInput";
import type { ReactNode } from "react";
import { useApi } from "../hooks/useApi";
import { t } from "../i18n";
import { getProjectContainerImage } from "../lib/api";
import { isAdmin, useViewer } from "../lib/viewer";

/**
 * Whether the project's new tasks run in the sandbox. An admin switches it;
 * everyone else reads it. It needs containers, and a start without them
 * fails, so the field says when the server has them off.
 */
export function SandboxField({ projectId, value, onChange, disabled }: {
  projectId: string;
  value: boolean;
  onChange: (value: boolean) => void;
  disabled: boolean;
}): ReactNode {
  const admin = isAdmin(useViewer().role);
  const image = useApi((signal) => getProjectContainerImage(projectId, signal), [], {
    enabled: value,
    scope: projectId,
  });
  return (
    <div className="sandbox-field">
      <CheckboxInput
        size="sm"
        label={t("sandboxField.label")}
        description={admin ? t("sandboxField.description") : t("sandboxField.descriptionAdmin")}
        value={value}
        onChange={onChange}
        isDisabled={disabled || !admin}
        className="checkbox-row"
      />
      <div aria-live="polite">
        {value && image.data && !image.data.enabled ? (
          <p className="sandbox-field__warning">{t("sandboxField.noContainers")}</p>
        ) : null}
      </div>
    </div>
  );
}
