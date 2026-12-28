import { serverText, t } from "../i18n";
import type { BakeOffContenderStatus, BakeOffProgress, BakeOffState, TaskStatus } from "./api";
import { isOpenSubtask, subtaskBreakdown } from "./subtasks";

/** Every bake-off of the project: running, ready to compare, decided. */
export const BAKE_OFFS_HREF = "/bake-offs";

/** The comparison page of a bake-off. */
export function bakeOffHref(id: string): string {
  return `/bake-offs/${encodeURIComponent(id)}`;
}

/** Bake-offs take two or three contenders. */
export const MIN_BAKE_OFF_CONTENDERS = 2;
export const MAX_BAKE_OFF_CONTENDERS = 3;

/** A contender's name in the panel's language: kind, model, effort and account. */
export function contenderLabel(contender: BakeOffContenderStatus): string {
  return serverText(contender.label_msg, contender.label);
}

export function bakeOffStateLabel(state: BakeOffState): string {
  switch (state) {
    case "running":
      return t("bakeOffs.state.running");
    case "ready":
      return t("bakeOffs.state.ready");
    case "kept":
      return t("bakeOffs.state.kept");
    case "closed":
      return t("bakeOffs.state.closed");
  }
}

/** The task aspect a bake-off's own lamp shows: colour means state. */
export function bakeOffLamp(state: BakeOffState): { status: TaskStatus; lit: boolean; hollow: boolean } {
  switch (state) {
    case "running":
      return { status: "running", lit: true, hollow: false };
    case "ready":
      return { status: "review", lit: true, hollow: false };
    case "kept":
      return { status: "done", lit: false, hollow: true };
    case "closed":
      return { status: "stopped", lit: false, hollow: false };
  }
}

/** "2 of 3 settled": how many contenders left the active states. */
export function bakeOffSettled(progress: BakeOffProgress): string {
  return t("bakeOffs.settled", { settled: progress.settled, total: progress.contenders.length });
}

/** "1 running · 2 in review": the contenders per state. */
export function bakeOffBreakdown(progress: BakeOffProgress): string {
  return subtaskBreakdown(
    progress.contenders.flatMap((contender) => (contender.status ? [{ status: contender.status }] : [])),
  );
}

/** What a bake-off's progress says in one line, whatever its state. */
export function bakeOffProgressLine(progress: BakeOffProgress): string {
  if (progress.state !== "running") return bakeOffStateLabel(progress.state);
  return t("bakeOffs.progress", {
    settled: bakeOffSettled(progress),
    breakdown: bakeOffBreakdown({
      ...progress,
      contenders: progress.contenders.filter((contender) => contender.status && isOpenSubtask(contender.status)),
    }),
  });
}
