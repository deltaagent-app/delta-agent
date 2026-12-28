import { useId, useState, type ReactNode } from "react";
import { describeError, errorDetailFor } from "../lib/api";
import { PlainButton } from "../lib/astryx";
import { t } from "../i18n";
import { CopyButton } from "./CopyButton";

/**
 * The raw error behind a plain-words message, behind a Details toggle. It
 * renders nothing when there is no detail.
 */
export function ErrorDetails({ detail }: { detail?: string | null }): ReactNode {
  const [open, setOpen] = useState(false);
  const id = useId();
  if (!detail) return null;
  return (
    <span className="error-details" data-open={open}>
      <PlainButton
        className="error-details__toggle"
        label={open ? t("errorDetails.hide") : t("errorDetails.show")}
        aria-expanded={open}
        aria-controls={id}
        onClick={() => setOpen((value) => !value)}
      >
        {open ? t("errorDetails.hide") : t("errorDetails.show")}
      </PlainButton>
      {open ? (
        <span className="error-details__body" id={id}>
          <code className="error-details__raw">{detail}</code>
          <CopyButton value={detail} label={t("errorDetails.copy")} />
        </span>
      ) : null}
    </span>
  );
}

/**
 * A failure in plain words. Pass the error itself, or a message an earlier
 * errorMessage call produced; either way a raw error it replaced is offered
 * behind Details.
 */
export function ErrorText({
  error,
  message,
  prefix,
}: {
  error?: unknown;
  message?: string | null;
  /** Words before the message, such as "Refresh failed: ". */
  prefix?: ReactNode;
}): ReactNode {
  const described = error !== undefined ? describeError(error) : { message: message ?? "", detail: errorDetailFor(message) };
  return (
    <span className="error-text">
      <span className="error-text__message">
        {prefix}
        {described.message}
      </span>
      <ErrorDetails detail={described.detail} />
    </span>
  );
}
