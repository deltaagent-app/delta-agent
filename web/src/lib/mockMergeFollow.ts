import type { MergeFollow, MergedTasks, Project, ProjectInput, Task, TaskMerge } from "./api";

/*
 * Marking tasks done after their merge in the demo: which tasks in review a
 * person merged on the Git host, and what the setting makes of them. Behaves
 * as internal/orchestrator/merged_done.go.
 */

export function createMergeFollowMock(deps: {
  nowIso(): string;
  /** The tasks of a project that are in review. */
  inReview(projectId: string): Task[];
  /** Marks a task done for its merge. */
  done(id: string, merge: TaskMerge): void;
  changed(id: string): void;
  seed: Record<string, MergeFollow>;
}) {
  const known = new Map(Object.entries(deps.seed));
  const closable = (projectId: string) =>
    deps.inReview(projectId).filter(({ id }) => {
      const follow = known.get(id);
      return follow?.merge && !follow.held && !follow.keep_open;
    });
  return {
    of: (id: string): MergeFollow | undefined => known.get(id),
    keepOpen(id: string, keep: boolean) {
      const { held: _held, what: _what, ...rest } = known.get(id) ?? {};
      known.set(id, { ...rest, keep_open: keep });
      deps.changed(id);
    },
    preview(projectId: string): MergedTasks {
      return {
        tasks: closable(projectId).map(({ id, title }) => ({ id, title, merge: known.get(id)?.merge as TaskMerge })),
        held: deps.inReview(projectId).filter(({ id }) => known.get(id)?.merge && known.get(id)?.held).length,
        unread: 0,
      };
    },
    /** Applies what Project settings sent. */
    set(project: Project, input: ProjectInput) {
      if (input.close_merged_tasks === undefined) return;
      const was = project.close_merged_tasks;
      project.close_merged_tasks = input.close_merged_tasks;
      if (!input.close_merged_tasks || input.close_merged_existing) delete project.close_merged_since;
      else if (!was) project.close_merged_since = deps.nowIso();
      if (input.close_merged_tasks && input.close_merged_existing) {
        for (const { id } of closable(project.id)) deps.done(id, known.get(id)?.merge as TaskMerge);
      }
    },
  };
}
