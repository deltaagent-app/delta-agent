/** OpenCode's Claude Agent provider: its models run the installed Claude Code. */
const CLAUDE_AGENT_PREFIX = "claude-agent/";

/**
 * Whether a task of kind on model runs on a Claude account: Claude Code, or
 * OpenCode on a Claude Agent model (claude-agent/…), whose Claude Code signs
 * in to the account. Only those take an account. Mirrors the server's
 * runsOnClaudeAccount.
 */
export function runsOnClaudeAccount(kind: string | undefined, model?: string | null): boolean {
  if (kind === "claude") return true;
  const value = (model ?? "").trim();
  return kind === "opencode" && value.startsWith(CLAUDE_AGENT_PREFIX) && value.length > CLAUDE_AGENT_PREFIX.length;
}
