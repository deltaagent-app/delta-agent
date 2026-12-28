import type { ReactNode } from "react";
import { CheckboxInput } from "@astryxdesign/core/CheckboxInput";
import { formatNumber } from "../lib/format";
import { TextInput } from "../lib/astryx";
import { t } from "../i18n";

export const AUTOCOMPACT_MIN = 100_000;
export const AUTOCOMPACT_MAX = 300_000;

/** The parsed window field: undefined means empty, an error is a sentence to show. */
export function parseAutocompactInput(value: string): { tokens?: number; error?: string } {
  const trimmed = value.trim();
  if (!trimmed) return {};
  if (!/^\d+$/.test(trimmed)) {
    return { error: t("contextSettings.window.errorNumber") };
  }
  const tokens = Number(trimmed);
  if (!Number.isSafeInteger(tokens) || (tokens !== 0 && (tokens < AUTOCOMPACT_MIN || tokens > AUTOCOMPACT_MAX))) {
    return {
      error: t("contextSettings.window.errorRange", {
        min: formatNumber(AUTOCOMPACT_MIN),
        max: formatNumber(AUTOCOMPACT_MAX),
      }),
    };
  }
  return { tokens };
}

/**
 * The Platform core and compaction window of New task and of a bake-off
 * contender row.
 */
export function ContextSettingsFields({
  platformCore,
  autocompactTokens,
  onPlatformCoreChange,
  onAutocompactTokensChange,
  coreLabel = t("contextSettings.core.label"),
  coreDescription = t("contextSettings.core.description"),
  windowDescription = t("contextSettings.window.description"),
  windowPlaceholder = t("contextSettings.window.placeholder"),
  disabled = false,
  className,
}: {
  platformCore: boolean;
  autocompactTokens: string;
  onPlatformCoreChange: (checked: boolean) => void;
  onAutocompactTokensChange: (value: string) => void;
  coreLabel?: string;
  coreDescription?: string;
  windowDescription?: string;
  windowPlaceholder?: string;
  disabled?: boolean;
  className?: string;
}): ReactNode {
  return (
    <div className={`form-grid context-settings ${className ?? ""}`.trim()}>
      <CheckboxInput
        size="sm"
        label={coreLabel}
        description={coreDescription}
        value={platformCore}
        onChange={onPlatformCoreChange}
        isDisabled={disabled}
        className="checkbox-row"
      />
      <TextInput
        label={t("contextSettings.window.label")}
        description={windowDescription}
        value={autocompactTokens}
        onChange={onAutocompactTokensChange}
        inputMode="numeric"
        controlClassName="input--mono"
        placeholder={windowPlaceholder}
        hasSpellCheck={false}
        autoComplete="off"
        maxLength={7}
        isDisabled={disabled}
      />
    </div>
  );
}
