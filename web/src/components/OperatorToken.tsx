import { useState, type ReactNode } from "react";
import { Button } from "@astryxdesign/core/Button";
import { errorMessage, newOperatorToken } from "../lib/api";
import { t, tRich } from "../i18n";
import { CopyButton } from "./CopyButton";
import { Dialog } from "./Dialog";

/**
 * The operator token with its copy button and what it is for. The server
 * keeps only its SHA-256, so this is the one time it is on a screen.
 */
export function OperatorTokenValue({ token }: { token: string }): ReactNode {
  return (
    <div className="operator-token">
      <p className="operator-token__label">{t("operatorToken.label")}</p>
      <div className="operator-token__value">
        <code className="mono">{token}</code>
        <CopyButton value={token} label={t("operatorToken.copy")} />
      </div>
      <p className="operator-token__note">
        {tRich("operatorToken.note", {
          command: <code className="code-inline">delta-agent token url</code>,
        })}
      </p>
    </div>
  );
}

/**
 * Makes a new operator token, or the first one, which turns sign-in on. It
 * asks first, then shows the token once; onDone runs after the token was made
 * and the dialog closed.
 */
export function NewOperatorTokenDialog({
  replaces,
  onClose,
  onDone,
}: {
  /** An operator token is configured now, and stops working. */
  replaces: boolean;
  onClose: () => void;
  onDone: () => void;
}): ReactNode {
  const [token, setToken] = useState<string | null>(null);
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState<string | null>(null);

  const make = async () => {
    if (busy) return;
    setBusy(true);
    setError(null);
    try {
      setToken((await newOperatorToken()).token);
    } catch (failure) {
      setError(errorMessage(failure));
    } finally {
      setBusy(false);
    }
  };

  if (token) {
    return (
      <Dialog
        open
        onClose={onDone}
        purpose="required"
        title={t("operatorToken.shown.title")}
        description={t("operatorToken.shown.description")}
        width={620}
        footer={<Button label={t("operatorToken.saved")} variant="primary" onClick={onDone} />}
      >
        <OperatorTokenValue token={token} />
      </Dialog>
    );
  }
  return (
    <Dialog
      open
      onClose={onClose}
      title={replaces ? t("operatorToken.replace.title") : t("operatorToken.first.title")}
      width={560}
      footer={
        <>
          <Button label={t("common.cancel")} variant="ghost" isDisabled={busy} onClick={onClose} />
          <Button
            label={replaces ? t("operatorToken.replace.submit") : t("operatorToken.first.submit")}
            variant="primary"
            isLoading={busy}
            isDisabled={busy}
            onClick={() => void make()}
          />
        </>
      }
    >
      <p className="operator-token__text">
        {replaces ? t("operatorToken.replace.text") : t("operatorToken.first.text")}
      </p>
      {error ? (
        <div className="form-error-banner" role="alert">
          {error}
        </div>
      ) : null}
    </Dialog>
  );
}
