/*
 * Mock of the server's one rule for which usage windows apply to a model
 * (limits.Provider.WindowsForModel): the mock's queue, switch options and
 * choice take their windows from here.
 */
import type { LimitWindow, ProviderLimits } from "./api";

const CLAUDE_LINES = ["opus", "sonnet", "haiku", "fable"];

/** The Claude lines a stored model may run; none when it does not say. */
function claudeLines(model: string): string[] {
  const id = model.trim().toLowerCase();
  if (id === "opusplan") return ["opus", "sonnet"];
  return id.split(/[^a-z]+/).filter((word) => CLAUDE_LINES.includes(word));
}

/** The windows work on model draws on. In doubt a window counts. */
export function mockWindowsForModel(
  provider: Pick<ProviderLimits, "kind" | "windows" | "default_model">,
  model = "",
): LimitWindow[] {
  if (provider.kind === "agy") {
    const id = (model.trim() || provider.default_model || "").toLowerCase();
    const group = /^(gemini|orchestrator)/.test(id) ? "gemini-" : /^(claude|gpt)/.test(id) ? "3p-" : "";
    return provider.windows.filter((window) => window.key.startsWith(group));
  }
  if (provider.kind !== "claude") return provider.windows;
  const lines = claudeLines(model);
  return provider.windows.filter((window) => {
    const line = /^weekly-(.+)$/.exec(window.key)?.[1];
    return !line || !lines.length || !CLAUDE_LINES.includes(line) || lines.includes(line);
  });
}
