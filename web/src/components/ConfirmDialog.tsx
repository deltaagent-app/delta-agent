import type { ReactNode } from "react";
import { Banner } from "@astryxdesign/core/Banner";
import { Button } from "@astryxdesign/core/Button";
import { VStack } from "@astryxdesign/core/VStack";
import { Dialog } from "./Dialog";
import { t } from "../i18n";

/**
 * A yes/no question with a consequence: Cancel and one action. A "danger"
 * tone is Astryx's destructive button (the red outline); otherwise the
 * action is the view's proceed face. `children` adds detail under the
 * description (a list of what goes, a checkbox); `error` shows why the last
 * try failed.
 */
export function ConfirmDialog({
  open,
  title,
  description,
  children,
  confirmLabel,
  busyLabel = t("confirmDialog.working"),
  tone = "primary",
  busy = false,
  error,
  onConfirm,
  onClose,
}: {
  open: boolean;
  title: string;
  description?: string;
  children?: ReactNode;
  confirmLabel: string;
  busyLabel?: string;
  tone?: "primary" | "danger";
  busy?: boolean;
  error?: string | null;
  onConfirm: () => void;
  onClose: () => void;
}): ReactNode {
  if (!open) return null;

  const body =
    children || error ? (
      <VStack gap={4}>
        {children}
        {error ? <Banner status="error" title={error} /> : null}
      </VStack>
    ) : null;

  return (
    <Dialog
      open={open}
      onClose={onClose}
      title={title}
      description={description}
      width={480}
      purpose="info"
      footer={
        <>
          <Button label={t("common.cancel")} variant="ghost" onClick={onClose} isDisabled={busy} />
          <Button
            label={busy ? busyLabel : confirmLabel}
            variant={tone === "danger" ? "destructive" : "primary"}
            onClick={onConfirm}
            isLoading={busy}
          />
        </>
      }
    >
      {body}
    </Dialog>
  );
}
