import { useState, type ReactNode } from "react";
import { Button } from "@astryxdesign/core/Button";
import { errorMessage, updateSettings, type RuntimeHealth, type Settings } from "../lib/api";
import { toast } from "../hooks/useToasts";
import { serverText, t } from "../i18n";
import { isAdmin, useViewer } from "../lib/viewer";
import { Icon } from "./Icon";

/** The way out of a herdr that cannot be used, when the server knows why:
 *  it is not installed, or too old. Null for any other trouble. */
export function herdrProblem(runtime: RuntimeHealth | null | undefined): RuntimeHealth | null {
  return runtime && !runtime.ok && runtime.problem ? runtime : null;
}

/** What is wrong with herdr, as a title. */
export function herdrProblemTitle(runtime: RuntimeHealth): string {
  return runtime.problem === "protocol"
    ? t("herdrProblem.title.old", { version: runtime.version ?? "" })
    : t("herdrProblem.title.missing");
}

/** A link to herdr's own page on installing and updating it. */
export function HerdrInstallLink({ url, update = false }: { url: string; update?: boolean }): ReactNode {
  return (
    <a className="connector-link" href={url} target="_blank" rel="noreferrer noopener">
      {update ? t("herdrProblem.update") : t("herdrProblem.install")}
      <Icon name="external" size={12} />
    </a>
  );
}

/**
 * Moves agents to the built-in terminal host in one click. The server refuses
 * it, and says why, while a task is active.
 */
export function UseHostButton({ onSwitched }: { onSwitched: (settings: Settings) => void }): ReactNode {
  const [busy, setBusy] = useState(false);
  const run = async () => {
    if (busy) return;
    setBusy(true);
    try {
      const settings = await updateSettings({ "runtime.backend": "direct" });
      toast.success(t("setupWizard.runtime.switched", { backend: "direct" }));
      onSwitched(settings);
    } catch (failure) {
      toast.error(errorMessage(failure));
    } finally {
      setBusy(false);
    }
  };
  return (
    <Button
      label={busy ? t("setupWizard.runtime.switching") : t("setupWizard.runtime.use", { backend: "direct" })}
      variant="primary"
      size="sm"
      isDisabled={busy}
      aria-busy={busy}
      onClick={() => void run()}
    />
  );
}

/** Settings › Runtime: what is wrong with herdr and both ways out of it. */
export function HerdrProblemCallout({
  runtime,
  onSettings,
}: {
  runtime: RuntimeHealth | null | undefined;
  onSettings: (settings: Settings) => void;
}): ReactNode {
  const admin = isAdmin(useViewer().role);
  const problem = herdrProblem(runtime);
  if (!problem) return null;
  return (
    <div className="callout callout--warning host-build__callout" role="status">
      <Icon name="warning" size={15} />
      <div className="callout__body">
        <p className="callout__title">{herdrProblemTitle(problem)}</p>
        <p className="callout__text">{problem.hint ? serverText(problem.hint_msg, problem.hint) : problem.error}</p>
        <div className="herdr-problem__actions">
          {admin && problem.switch_to === "direct" ? <UseHostButton onSwitched={onSettings} /> : null}
          {problem.install_url ? (
            <HerdrInstallLink url={problem.install_url} update={problem.problem === "protocol"} />
          ) : null}
        </div>
      </div>
    </div>
  );
}
