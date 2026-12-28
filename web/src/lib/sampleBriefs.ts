import { t, type MessageKey } from "../i18n";
import type { Project } from "./api";

/**
 * The briefs Platform suggests on a sample project. Together they
 * walk through the main flows on code that is nobody's own: an approval
 * dialog and a question, a diff to review, a worktree branch to merge, and an
 * artifact. The prompts name files of the sample repository
 * (internal/sampleproject/repo), so a change there changes them too.
 */

export type SampleBriefKey = "fix" | "discount" | "report";

export interface SampleBrief {
  key: SampleBriefKey;
  title: MessageKey;
  prompt: MessageKey;
  /** What the task shows of Platform, in a short line. */
  shows: MessageKey;
  /** It changes code: in its own worktree, reviewed and merged. */
  worktree: boolean;
}

export const SAMPLE_BRIEFS: readonly SampleBrief[] = [
  {
    key: "fix",
    title: "sampleBriefs.fix.title",
    prompt: "sampleBriefs.fix.prompt",
    shows: "sampleBriefs.fix.shows",
    worktree: true,
  },
  {
    key: "discount",
    title: "sampleBriefs.discount.title",
    prompt: "sampleBriefs.discount.prompt",
    shows: "sampleBriefs.discount.shows",
    worktree: true,
  },
  {
    key: "report",
    title: "sampleBriefs.report.title",
    prompt: "sampleBriefs.report.prompt",
    shows: "sampleBriefs.report.shows",
    worktree: false,
  },
];

export function sampleBrief(key: SampleBriefKey): SampleBrief {
  return SAMPLE_BRIEFS.find((brief) => brief.key === key) ?? SAMPLE_BRIEFS[0];
}

/** The brief's title, prompt and line about what it shows, read at render. */
export function sampleBriefText(brief: SampleBrief): { title: string; prompt: string; shows: string } {
  return { title: t(brief.title), prompt: t(brief.prompt), shows: t(brief.shows) };
}

export function isSampleProject(project: Project | null | undefined): boolean {
  return project?.sample === true;
}
