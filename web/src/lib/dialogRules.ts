import type { DialogRequest, DialogRule } from "./api";
import { t } from "../i18n";

/**
 * Auto-answer rules in the browser: the shapes a rule takes, and a
 * preview of whether a pattern covers a waiting request, so the approval bar
 * can offer a rule made from the dialog. The server decides; these
 * mirror its matching in internal/orchestrator/dialog_rules.go (commandAllowed,
 * workdirPath, globMatch, domainAllowed, toolAllowed) without the symlink
 * check, which only it can make, and without the agent's log, which names a
 * command drawn on several lines, splits OpenCode's
 * "<server>_<tool>" and names the tool of Claude's MCP approval.
 * No rule allows a command that spans several lines.
 */

export type RuleShape = "command:exact" | "command:prefix" | "edit:path" | "fetch:domain" | "tool:server";

/** Shell operators a prefix rule never allows, as shown in its description. */
const OPERATOR_TEXT = "; & | ` $ < > ( ) \\";

/**
 * The shapes a rule takes. The texts are read when a form renders (the
 * getters call t() then), never when the module loads.
 */
export const RULE_SHAPES: {
  value: RuleShape;
  label: string;
  description: string;
  placeholder: string;
}[] = [
  {
    value: "command:exact",
    get label() {
      return t("dialogRules.shape.commandExact.label");
    },
    get description() {
      return t("dialogRules.shape.commandExact.description");
    },
    placeholder: "go test ./...",
  },
  {
    value: "command:prefix",
    get label() {
      return t("dialogRules.shape.commandPrefix.label");
    },
    get description() {
      return t("dialogRules.shape.commandPrefix.description", { operators: OPERATOR_TEXT });
    },
    placeholder: "go test",
  },
  {
    value: "edit:path",
    get label() {
      return t("dialogRules.shape.editPath.label");
    },
    get description() {
      return t("dialogRules.shape.editPath.description");
    },
    placeholder: "docs/",
  },
  {
    value: "fetch:domain",
    get label() {
      return t("dialogRules.shape.fetchDomain.label");
    },
    get description() {
      return t("dialogRules.shape.fetchDomain.description");
    },
    placeholder: "docs.example.org",
  },
  {
    value: "tool:server",
    get label() {
      return t("dialogRules.shape.toolServer.label");
    },
    get description() {
      return t("dialogRules.shape.toolServer.description");
    },
    placeholder: "github/get_*",
  },
];

/** The text field's label for a shape (read at render, through getters). */
export const FIELD_LABELS: Record<RuleShape, string> = {
  get "command:exact"() {
    return t("dialogRules.field.command");
  },
  get "command:prefix"() {
    return t("dialogRules.field.prefix");
  },
  get "edit:path"() {
    return t("dialogRules.field.files");
  },
  get "fetch:domain"() {
    return t("dialogRules.field.host");
  },
  get "tool:server"() {
    return t("dialogRules.field.server");
  },
};

/** What a form asks for when the field is empty (read at render, through getters). */
export const MISSING_PATTERN: Record<RuleShape, string> = {
  get "command:exact"() {
    return t("dialogRules.missing.command");
  },
  get "command:prefix"() {
    return t("dialogRules.missing.command");
  },
  get "edit:path"() {
    return t("dialogRules.missing.files");
  },
  get "fetch:domain"() {
    return t("dialogRules.missing.host");
  },
  get "tool:server"() {
    return t("dialogRules.missing.server");
  },
};

/** The shape a rule is shown and edited as. */
export function shapeOfRule(rule: Pick<DialogRule, "kind" | "match">): RuleShape {
  if (rule.kind === "edit") return "edit:path";
  if (rule.kind === "fetch") return "fetch:domain";
  if (rule.kind === "tool") return "tool:server";
  return rule.match === "prefix" ? "command:prefix" : "command:exact";
}

/**
 * The host a fetch URL reads, lower-cased without a trailing dot, as the
 * server's prompt.FetchHost: "" for anything but an http or https URL with a
 * host name (credentials or an IP address never match a rule).
 */
export function fetchHost(raw: string | undefined): string {
  if (!raw || /\s/.test(raw)) return "";
  let url: URL;
  try {
    url = new URL(raw);
  } catch {
    return "";
  }
  if ((url.protocol !== "http:" && url.protocol !== "https:") || url.username || url.password) return "";
  const host = url.hostname.toLowerCase().replace(/\.$/, "");
  if (!host || /[%[\]:]/.test(host) || /^[\d.]+$/.test(host)) return "";
  return host;
}

/** A fetch rule's host as the server stores and checks it. */
const HOST_PATTERN = /^(\*\.)?([a-z0-9]([a-z0-9-]*[a-z0-9])?\.)+[a-z0-9-]*[a-z][a-z0-9-]*$/;

/** An MCP server name a tool rule can hold. */
const SERVER_NAME = /^[A-Za-z0-9][A-Za-z0-9_.-]*$/;

/**
 * The tool rule to offer for an MCP request: its server, and its tool when
 * the dialog or the agent's log names one. OpenCode's "<server>_<tool>" is
 * not guessed at: only its log, or the run's configured MCP servers, tell
 * where the server ends.
 */
export function suggestToolRule(request: DialogRequest): string {
  if (unconfirmedTool(request)) {
    // One "_" can only part the server from the tool; with more, the person
    // says where the server ends.
    const parts = (request.name ?? "").split("_");
    return parts.length === 2 && parts[0] && parts[1] ? `${parts[0]}/${parts[1]}` : "";
  }
  if (!request.server) return "";
  return request.tool ? `${request.server}/${request.tool}` : request.server;
}

/** A command drawn on several lines whose command the agent's log has not named yet. */
export function unconfirmedCommand(request: DialogRequest): boolean {
  return request.kind === "command" && !request.command && (request.lines?.length ?? 0) > 0;
}

/** An OpenCode MCP tool, "<server>_<tool>", that the agent's log (or the run's MCP servers) has not split yet. */
export function unconfirmedTool(request: DialogRequest): boolean {
  return request.kind === "tool" && Boolean(request.name) && !request.server;
}

/** Claude's MCP approval, which shows the tool's title: only the record of the call names the tool. */
export function untitledTool(request: DialogRequest): boolean {
  return request.kind === "tool" && Boolean(request.title) && !request.tool;
}

export function ruleShape(shape: RuleShape): (typeof RULE_SHAPES)[number] {
  return RULE_SHAPES.find((item) => item.value === shape) ?? RULE_SHAPES[0];
}

/** The kind and match a shape is sent as. */
export function shapeParts(shape: RuleShape): { kind: DialogRule["kind"]; match: DialogRule["match"] } {
  const [kind, match] = shape.split(":") as [DialogRule["kind"], DialogRule["match"]];
  return { kind, match };
}

/** What a prefix rule refuses after its pattern, as the server does. */
const OPERATORS = /[;&|`$<>()\\\n\r]/;

/**
 * Why no rule holds a line break: a command that spans several lines
 * always waits for a person, so a pasted script is refused, not joined.
 */
export function ruleOneLine(): string {
  return t("dialogRules.oneLine");
}

/** Whether pasted text holds a line break that is not just at its ends. */
export function spansLines(text: string): boolean {
  return /[\r\n]/.test(text.trim());
}

/**
 * A prefix to offer for command: its program, and the subcommand after it
 * when the second word is a plain word ("go test", "npm run", "ls"). It stops
 * at the first shell operator, which a prefix never allows.
 */
export function suggestPrefix(command: string): string {
  const head = command.trim().split(OPERATORS)[0] ?? "";
  const words = head.trim().split(/\s+/).filter(Boolean);
  if (!words.length) return "";
  const [first, second] = words;
  return second && /^[A-Za-z][\w:-]*$/.test(second) ? `${first} ${second}` : first;
}

/** "a/./b/../c" → "a/c"; null when ".." climbs above the start. */
function cleanSegments(path: string): string[] | null {
  const out: string[] = [];
  for (const segment of path.split("/")) {
    if (segment === "" || segment === ".") continue;
    if (segment === "..") {
      if (!out.length) return null;
      out.pop();
      continue;
    }
    out.push(segment);
  }
  return out;
}

/**
 * path relative to the task's working folder, slash-separated, as a rule sees
 * it: null for the folder itself, a path outside it, one under .git or one
 * starting with ~. A dialog names a file relative to the agent's folder or
 * absolutely.
 */
export function relativePath(path: string, workdir: string): string | null {
  const slashed = path.replaceAll("\\", "/");
  if (!slashed || slashed.startsWith("~")) return null;
  let segments: string[] | null;
  if (slashed.startsWith("/")) {
    const root = cleanSegments(workdir.replaceAll("\\", "/"));
    const full = cleanSegments(slashed);
    if (!workdir || !root || !full || full.length <= root.length) return null;
    if (root.some((segment, index) => full[index] !== segment)) return null;
    segments = full.slice(root.length);
  } else {
    segments = cleanSegments(slashed);
  }
  if (!segments?.length || segments.includes(".git")) return null;
  return segments.join("/");
}

/**
 * A glob to offer for the files of an edit: the one file; several files of
 * one folder that share an extension as "folder/*.ext"; else the folder they
 * share, with a trailing "/". A file outside the task's folder is offered as
 * the dialog names it, which the preview then says no rule can cover.
 */
export function suggestGlob(paths: string[], workdir: string): string {
  const relative = paths.map((path) => relativePath(path, workdir));
  if (!relative.length) return "";
  if (relative.some((path) => path === null)) return paths[0] ?? "";
  const rel = relative as string[];
  if (rel.length === 1) return rel[0];
  const folders = rel.map((path) => path.split("/").slice(0, -1));
  const names = rel.map((path) => path.split("/").at(-1) ?? "");
  const oneFolder = folders.every((folder) => folder.join("/") === folders[0].join("/"));
  const extension = (name: string) => (/\.[^.]+$/.exec(name)?.[0] ?? "");
  const ext = extension(names[0]);
  if (oneFolder && ext && names.every((name) => extension(name) === ext)) {
    return [...folders[0], `*${ext}`].join("/");
  }
  const shared: string[] = [];
  for (let index = 0; index < folders[0].length; index += 1) {
    const segment = folders[0][index];
    if (!folders.every((folder) => folder[index] === segment)) break;
    shared.push(segment);
  }
  return shared.length ? `${shared.join("/")}/` : rel[0];
}

/** One path segment against one glob segment, as Go's path.Match. */
function segmentMatch(pattern: string, name: string): boolean | null {
  let source = "";
  for (let index = 0; index < pattern.length; index += 1) {
    const char = pattern[index];
    if (char === "*") source += "[^/]*";
    else if (char === "?") source += "[^/]";
    else if (char === "[") {
      const end = pattern.indexOf("]", index + 2);
      if (end < 0) return null;
      let body = pattern.slice(index + 1, end);
      const negated = body.startsWith("^");
      if (negated) body = body.slice(1);
      if (!body) return null;
      source += `[${negated ? "^" : ""}${body.replace(/[\\\]]/g, "\\$&")}]`;
      index = end;
    } else source += char.replace(/[.*+?^${}()|[\]\\]/g, "\\$&");
  }
  try {
    return new RegExp(`^${source}$`).test(name);
  } catch {
    return null;
  }
}

function matchSegments(pattern: string[], segments: string[]): boolean | null {
  if (!pattern.length) return segments.length === 0;
  if (pattern[0] === "**") {
    if (pattern.length === 1) return segments.length > 0;
    for (let index = 0; index <= segments.length; index += 1) {
      const result = matchSegments(pattern.slice(1), segments.slice(index));
      if (result !== false) return result;
    }
    return false;
  }
  if (!segments.length) return false;
  const head = segmentMatch(pattern[0], segments[0]);
  if (head !== true) return head;
  return matchSegments(pattern.slice(1), segments.slice(1));
}

/** Whether a rule's glob matches a relative path; null for an invalid glob. */
export function globMatch(pattern: string, path: string): boolean | null {
  let glob = pattern.replaceAll("\\", "/").replace(/^\.\//, "");
  if (glob.endsWith("/")) glob += "**";
  return matchSegments(glob.split("/"), path.split("/"));
}

/** A prefix as the server stores it: "go test *" and "go test:*" are "go test". */
export function normalizePrefix(pattern: string): string {
  let out = pattern.trim();
  for (const star of [":*", " *"]) {
    if (out.endsWith(star)) out = out.slice(0, -star.length).trim();
  }
  return out;
}

export type Coverage = { covers: true } | { covers: false; reason: string };

/**
 * Whether a rule of shape with pattern would answer request, for a task
 * working in workdir; null while the pattern is empty.
 */
export function ruleCoverage(
  shape: RuleShape,
  pattern: string,
  request: DialogRequest,
  workdir: string,
): Coverage | null {
  const value = pattern.trim();
  if (!value) return null;
  const [kind] = shape.split(":");
  if (request.kind !== kind) {
    return {
      covers: false,
      reason: t("dialogRules.coverage.wrongKind", { asked: request.kind, wanted: kind }),
    };
  }
  if (shape === "fetch:domain") {
    const rule = value.toLowerCase().replace(/\.$/, "");
    if (!HOST_PATTERN.test(rule)) {
      return { covers: false, reason: t("dialogRules.coverage.fetchShape") };
    }
    const host = fetchHost(request.url);
    if (!host) return { covers: false, reason: t("dialogRules.coverage.fetchNoHost") };
    const covers = rule.startsWith("*.") ? host.endsWith(rule.slice(1)) : host === rule;
    return covers ? { covers: true } : { covers: false, reason: t("dialogRules.coverage.notHost", { host }) };
  }
  if (shape === "tool:server") {
    const [server, glob, extra] = value.split("/");
    if (!SERVER_NAME.test(server) || glob === "" || extra !== undefined) {
      return { covers: false, reason: t("dialogRules.coverage.toolShape") };
    }
    if (unconfirmedTool(request)) {
      const name = request.name ?? "";
      if (!name.startsWith(`${server}_`)) {
        return { covers: false, reason: t("dialogRules.coverage.openCodeName", { name }) };
      }
      const tool = name.slice(server.length + 1);
      if (glob !== undefined) {
        const matched = segmentMatch(glob, tool);
        if (matched === null) return { covers: false, reason: t("dialogRules.coverage.invalidGlob") };
        if (!matched) return { covers: false, reason: t("dialogRules.coverage.notToolOf", { tool, server }) };
      }
      return {
        covers: false,
        reason: t("dialogRules.coverage.openCodeJoined", { name, server }),
      };
    }
    if (server !== request.server) return { covers: false, reason: t("dialogRules.coverage.notServer", { server: request.server ?? "" }) };
    if (glob === undefined) return { covers: true };
    if (untitledTool(request)) {
      if (segmentMatch(glob, "x") === null) return { covers: false, reason: t("dialogRules.coverage.invalidGlob") };
      return { covers: false, reason: t("dialogRules.coverage.claudeTitle", { title: request.title ?? "" }) };
    }
    if (!request.tool) {
      return { covers: false, reason: t("dialogRules.coverage.serverOnly") };
    }
    const matched = segmentMatch(glob, request.tool);
    if (matched === null) return { covers: false, reason: t("dialogRules.coverage.invalidGlob") };
    return matched ? { covers: true } : { covers: false, reason: t("dialogRules.coverage.notTool", { tool: request.tool }) };
  }
  if (shape === "edit:path") {
    if (value.startsWith("/") || value.startsWith("~")) {
      return { covers: false, reason: t("dialogRules.coverage.pathRelative") };
    }
    const paths = request.paths ?? [];
    if (!paths.length) return { covers: false, reason: t("dialogRules.coverage.noFile") };
    for (const path of paths) {
      const rel = relativePath(path, workdir);
      if (rel === null) {
        return { covers: false, reason: t("dialogRules.coverage.outside", { path }) };
      }
      const matched = globMatch(value, rel);
      if (matched === null) return { covers: false, reason: t("dialogRules.coverage.invalidGlob") };
      if (!matched) return { covers: false, reason: t("dialogRules.coverage.notPath", { path: rel }) };
    }
    return { covers: true };
  }
  if (unconfirmedCommand(request)) {
    return {
      covers: false,
      reason: t("dialogRules.coverage.multiline"),
    };
  }
  const command = (request.command ?? "").trim();
  if (/[\r\n]/.test(command)) {
    return { covers: false, reason: t("dialogRules.coverage.multilineCommand") };
  }
  if (shape === "command:exact") {
    return command === value
      ? { covers: true }
      : { covers: false, reason: t("dialogRules.coverage.differentCommand") };
  }
  const prefix = normalizePrefix(value);
  if (!prefix || prefix === "*") return { covers: false, reason: t("dialogRules.coverage.prefixEmpty") };
  if (OPERATORS.test(prefix)) {
    return { covers: false, reason: t("dialogRules.coverage.prefixOperators") };
  }
  if (command === prefix) return { covers: true };
  if (!command.startsWith(`${prefix} `)) {
    return { covers: false, reason: t("dialogRules.coverage.notPrefix") };
  }
  if (OPERATORS.test(command.slice(prefix.length + 1))) {
    return {
      covers: false,
      reason: t("dialogRules.coverage.chains"),
    };
  }
  return { covers: true };
}
