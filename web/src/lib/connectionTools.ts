import type { ConnectionTool, ConnectionToolList, ToolSetting, ToolSettingInput } from "./api";

/** What a person picked for a tool and has not saved, about the form they saw. */
export interface ToolEdit {
  setting: ToolSetting;
  reads: boolean;
  fingerprint: string;
}
export type ToolEdits = Readonly<Record<string, ToolEdit>>;

/**
 * What still holds of a tool's setting. A yes, or the mark for reading, was
 * given to one form of the tool; once that changed it holds no more, and the
 * tool is as undecided as a new one. An "ask" or a "refuse" stays.
 */
export function standing(tool: ConnectionTool): Pick<ToolEdit, "setting" | "reads"> {
  if (!tool.changed) return { setting: tool.setting, reads: tool.reads };
  return { setting: tool.setting === "allow" ? "" : tool.setting, reads: false };
}

const formOf = (tool: ConnectionTool): string => tool.fingerprint ?? "";

/** What a row shows: the unsaved pick when it is about this form, else what stands. */
export function shown(tool: ConnectionTool, edits: ToolEdits): Pick<ToolEdit, "setting" | "reads"> {
  const edit = edits[tool.tool];
  return edit && edit.fingerprint === formOf(tool) ? edit : standing(tool);
}

/** The edits with one tool's pick in it, or without it when it equals what stands. */
export function withEdit(edits: ToolEdits, tool: ConnectionTool, pick: Pick<ToolEdit, "setting" | "reads">): ToolEdits {
  // Read only leaves out a tool that asks or is refused, whatever its mark.
  // Nobody can say anything new about a tool that is gone, only take it back.
  const reads = pick.reads && !tool.gone && (pick.setting === "allow" || pick.setting === "");
  const next = { ...edits };
  const now = standing(tool);
  if (pick.setting === now.setting && reads === now.reads) delete next[tool.tool];
  else next[tool.tool] = { setting: pick.setting, reads, fingerprint: formOf(tool) };
  return next;
}

/** What to send: the picks about a tool as it is listed now. */
export function toolInputs(list: ConnectionToolList, edits: ToolEdits): ToolSettingInput[] {
  const tools = list.connection ? [list.connection] : list.tools;
  return tools.flatMap((tool) => {
    const edit = edits[tool.tool];
    return edit && edit.fingerprint === formOf(tool) ? [{ tool: tool.tool, ...edit }] : [];
  });
}

/**
 * The tools nobody decided about whose server says that they only read. One
 * that changed after a decision is not among them: a person looks at it.
 */
export const suggested = (list: ConnectionToolList, edits: ToolEdits): ConnectionTool[] =>
  list.tools.filter((tool) => {
    const { setting, reads } = shown(tool, edits);
    return tool.says_reads && !tool.gone && !tool.changed && setting === "" && !reads;
  });

/** How many tools stand at each setting; those the server dropped do not count. */
export function toolCounts(list: ConnectionToolList): { allow: number; ask: number; refuse: number; open: number } {
  const counts = { allow: 0, ask: 0, refuse: 0, open: 0 };
  for (const tool of list.tools) {
    if (!tool.gone) counts[standing(tool).setting || "open"] += 1;
  }
  return counts;
}
