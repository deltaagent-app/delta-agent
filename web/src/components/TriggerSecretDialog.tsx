import type { ReactNode } from "react";
import { t, tRich } from "../i18n";
import { triggerFireUrl, type TriggerWithSecret } from "../lib/api";
import { CopyButton } from "./CopyButton";
import { Dialog } from "./Dialog";
import { Button } from "@astryxdesign/core/Button";
import { TextInput } from "../lib/astryx";
import { VStack } from "@astryxdesign/core/VStack";

const PLACEHOLDER = /\{\{\s*payload((?:\.[^\s.{}]+)*)\s*\}\}/g;

function shellQuote(value: string): string {
  return `'${value.replace(/'/g, `'\\''`)}'`;
}

/** A body shaped like the prompt's placeholders, so the example fills them. */
function exampleBody(prompt: string): { json: boolean; body: string } {
  const paths = [...prompt.matchAll(PLACEHOLDER)].map((match) => match[1]).filter(Boolean);
  if (!paths.length) {
    if (/\{\{\s*payload\s*\}\}/.test(prompt)) return { json: false, body: "v1.4.0" };
    return { json: true, body: JSON.stringify({ ref: "main" }) };
  }
  const root: Record<string, unknown> = {};
  for (const path of paths) {
    const segments = path.split(".").filter(Boolean);
    let node: Record<string, unknown> = root;
    segments.forEach((segment, index) => {
      if (index === segments.length - 1) {
        if (!(segment in node)) node[segment] = `<${segments.join(".")}>`;
        return;
      }
      const next = node[segment];
      if (next && typeof next === "object") {
        node = next as Record<string, unknown>;
      } else if (next === undefined) {
        const child: Record<string, unknown> = {};
        node[segment] = child;
        node = child;
      }
    });
  }
  return { json: true, body: JSON.stringify(root) };
}

function triggerCurlExample(trigger: TriggerWithSecret): string {
  const example = exampleBody(trigger.prompt);
  return [
    `curl --fail ${shellQuote(triggerFireUrl(trigger.id))} \\`,
    `  -H ${shellQuote(`X-Platform-Trigger-Secret: ${trigger.secret}`)} \\`,
    `  -H ${shellQuote(`Content-Type: ${example.json ? "application/json" : "text/plain"}`)} \\`,
    `  --data-binary ${shellQuote(example.body)}`,
  ].join("\n");
}

/**
 * Shows a trigger's secret right after create or rotate. Platform keeps only
 * a hash, so closing this dialog is the last chance to copy it.
 */
export function TriggerSecretDialog({
  trigger,
  rotated,
  onClose,
}: {
  trigger: TriggerWithSecret;
  rotated: boolean;
  onClose: () => void;
}): ReactNode {
  const curl = triggerCurlExample(trigger);
  return (
    <Dialog
      open
      onClose={onClose}
      title={
        rotated
          ? t("triggerSecretDialog.title.rotated", { name: trigger.name })
          : t("triggerSecretDialog.title.created", { name: trigger.name })
      }
      description={t("triggerSecretDialog.description")}
      width={680}
      className="trigger-secret-dialog"
      footerNote={t("triggerSecretDialog.footerNote")}
      footer={<Button label={t("triggerSecretDialog.done")} variant="primary" onClick={onClose} />}
    >
      <VStack gap={5}>
        <div className="form-field">
          {/* The field's own label is hidden so the copy button lines up with the box. */}
          <span className="form-label" aria-hidden="true">
            {t("triggerSecretDialog.secret")}
          </span>
          <div className="trigger-secret__value">
            <TextInput
              label={t("triggerSecretDialog.secret")}
              isLabelHidden
              isReadOnly
              hasAutoFocus
              containerClassName="trigger-secret__field"
              controlClassName="input--mono"
              value={trigger.secret}
              hasSpellCheck={false}
              autoComplete="off"
              onFocus={(event) => (event.currentTarget as HTMLInputElement).select()}
            />
            <CopyButton value={trigger.secret} label={t("triggerSecretDialog.copySecret")} />
          </div>
          {rotated ? (
            <span className="form-hint">{t("triggerSecretDialog.rotatedNote")}</span>
          ) : null}
        </div>

        <div className="code-block trigger-secret__curl">
          <div className="code-block__head">
            <span className="code-block__lang">curl</span>
            <CopyButton value={curl} label={t("triggerSecretDialog.copyCurl")} />
          </div>
          <pre tabIndex={0} aria-label={t("triggerSecretDialog.exampleCall")}>
            <code>{curl}</code>
          </pre>
        </div>

        <ul className="trigger-secret__notes">
          <li>
            {tRich("triggerSecretDialog.notes.header", {
              code: (chunks) => <code>{chunks}</code>,
            })}
          </li>
          <li>
            {tRich("triggerSecretDialog.notes.body", {
              placeholder: <code>{"{{payload.…}}"}</code>,
            })}
          </li>
          <li>
            {tRich("triggerSecretDialog.notes.idempotency", {
              header: <code>-H &apos;Idempotency-Key: &lt;build id&gt;&apos;</code>,
            })}
          </li>
          <li>
            {tRich("triggerSecretDialog.notes.hosts", {
              setting: <code>[server] allowed_hosts</code>,
            })}
          </li>
        </ul>
      </VStack>
    </Dialog>
  );
}
