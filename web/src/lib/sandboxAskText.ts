import { t } from "../i18n";
import type { SandboxQuestion } from "./api";
import { askedHost } from "./sandboxAsk";

/** What a sandboxed task asks, in one line of a list or an alert. */
export function sandboxAskLine(question: SandboxQuestion): string {
  switch (question.kind) {
    case "push": return t("waitingOnMe.sandbox.push", { branch: question.branch ?? "" });
    case "tool": return t("waitingOnMe.sandbox.tool", { tool: question.tool ?? "", connection: question.connection ?? "" });
    case "connection": return t("waitingOnMe.sandbox.connection", { connection: question.connection ?? "" });
    case "host": return t("waitingOnMe.sandbox.host", { host: askedHost(question) });
  }
  return question.kind;
}
