import type { AgentVersionRange } from "./api";

/**
 * The versions an agent CLI was tested with as people write them
 * ("2.1.0–2.1.x"), the way the server and doctor print the range
 * (agentcheck.Range.String).
 */
export function testedRange(range: AgentVersionRange | undefined): string {
  if (!range?.min || !range.verified) return "";
  return `${range.min}–${range.verified}.x`;
}
