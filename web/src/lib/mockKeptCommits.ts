import type { CommitLine, DiffResult, KeptCommit, KeptCommits } from "./api";

type Answer = { status: number; body: unknown };

/**
 * The preview's commits that were kept apart: the agent of one task amended
 * its commit, and left another on a branch of its own.
 */
export function createKeptCommitsMock<T>(deps: {
  taskId: string;
  branch: string;
  minutesAgo(minutes: number): string;
  /** Whether the task's agent is at work. */
  busy(): boolean;
  /** Says what became of a commit in the conversation, and returns the task's view. */
  settled(text: string): T;
}) {
  const line = (id: string, subject: string, minutes: number): CommitLine => ({
    id, subject, author: "Claude", at: deps.minutesAgo(minutes),
  });
  const before = line("3c9d17e5a04b62f8d1e7c35a90b4f6821de07a59", "Close idle database connections after 5 minutes", 41);
  const amended = line("a7e42f90c16d853bb2940fe61c7d5a38e90b12f4", "Close idle database connections after 5 minutes, with a test", 27);
  const spike = line("5f0b6ad2e983c7714d26b09f8ae15c43d7720e6b", "Try one pool per tenant", 25);
  let tip = before;
  let commits: KeptCommit[] = [
    {
      commit: amended.id, ref: `refs/delta-agent/kept/${deps.taskId}/${amended.id.slice(0, 12)}`, reason: "rewritten", waiting: true,
      subject: amended.subject, author: amended.author, at: amended.at,
      gains: [amended], gain_count: 1, loses: [before], lose_count: 1, push_refused: true,
    },
    {
      commit: spike.id, ref: `refs/delta-agent/kept/${deps.taskId}/${spike.id.slice(0, 12)}`, reason: "elsewhere", branch: "pool-per-tenant", waiting: true,
      subject: spike.subject, author: spike.author, at: spike.at,
      gains: [spike], gain_count: 1, loses: [before], lose_count: 1,
    },
  ];
  const diffs: Record<string, Pick<DiffResult, "files" | "patch">> = {
    [amended.id]: {
      files: [
        { path: "internal/db/pool.go", status: "M", additions: 2, deletions: 1, binary: false },
        { path: "internal/db/pool_test.go", status: "A", additions: 9, deletions: 0, binary: false },
      ],
      patch: `diff --git a/internal/db/pool.go b/internal/db/pool.go
index 4d1c2ab..9e07f13 100644
--- a/internal/db/pool.go
+++ b/internal/db/pool.go
@@ -12,4 +12,5 @@ func Open(dsn string) (*sql.DB, error) {
 		return nil, err
 	}
-	db.SetConnMaxIdleTime(5 * time.Minute)
+	// The database server drops a connection after 10 minutes.
+	db.SetConnMaxIdleTime(maxIdle)
 	return db, nil
diff --git a/internal/db/pool_test.go b/internal/db/pool_test.go
new file mode 100644
index 0000000..c3aa1f0
--- /dev/null
+++ b/internal/db/pool_test.go
@@ -0,0 +1,9 @@
+package db
+
+import "testing"
+
+func TestMaxIdle(t *testing.T) {
+	if maxIdle >= serverIdle {
+		t.Fatal("the server closes a connection before the pool does")
+	}
+}
`,
    },
    [spike.id]: {
      files: [{ path: "internal/db/pool.go", status: "M", additions: 1, deletions: 2, binary: false }],
      patch: `diff --git a/internal/db/pool.go b/internal/db/pool.go
index 4d1c2ab..77b0e5d 100644
--- a/internal/db/pool.go
+++ b/internal/db/pool.go
@@ -12,4 +12,3 @@ func Open(dsn string) (*sql.DB, error) {
 		return nil, err
 	}
-	db.SetConnMaxIdleTime(5 * time.Minute)
-	return db, nil
+	return perTenant(db), nil
`,
    },
  };
  const fail = (status: number, code: string, message: string): Answer => ({ status, body: { error: { code, message } } });
  const moved = () => fail(409, "kept_commit_changed", "the commits changed since you looked at them");
  return {
    taskFields: (taskId: string) => ({ kept_commits: (taskId === deps.taskId && commits.length > 0) || undefined }),
    route(method: string, pathname: string, body: unknown, query: URLSearchParams): Answer | null {
      const match = pathname.match(/^\/api\/tasks\/([^/]+)\/kept-commits(?:\/([^/]+)(\/diff)?)?$/);
      if (!match) return null;
      const own = decodeURIComponent(match[1]) === deps.taskId;
      if (!match[2]) {
        if (method !== "GET") return null;
        const list: KeptCommits = own
          ? { branch: deps.branch, tip: tip.id, commits: structuredClone(commits), busy: deps.busy() || undefined }
          : { commits: [] };
        return { status: 200, body: list };
      }
      const kept = own ? commits.find(({ commit }) => commit === match[2]) : undefined;
      if (method === "GET" && match[3]) {
        if (!kept || query.get("tip") !== tip.id) return moved();
        const diff: DiffResult = { mode: "commits", base_commit: tip.id, branch: deps.branch, worktree_path: "", ...diffs[kept.commit] };
        return { status: 200, body: diff };
      }
      if (method !== "POST" || match[3]) return null;
      const input = body as { action?: unknown; branch?: unknown; tip?: unknown } | null;
      if (input?.action !== "use" && input?.action !== "drop") return fail(400, "invalid", "action must be use or drop");
      if (deps.busy()) return fail(409, "illegal_transition", "the agent is at work; choose when its turn has ended, or stop it first");
      if (!kept || input.tip !== tip.id || input.branch !== deps.branch) return moved();
      commits = commits.filter((other) => other !== kept);
      const short = kept.commit.slice(0, 8);
      if (input.action === "drop") {
        return { status: 200, body: deps.settled(`The agent's commit ${short} was dropped. ${deps.branch} stays on ${tip.id.slice(0, 8)}.`) };
      }
      const from = tip;
      tip = kept.gains[0];
      commits = commits.map((other) => ({ ...other, loses: [tip], lose_count: 1 }));
      return {
        status: 200,
        body: deps.settled(`${deps.branch} is now on the agent's commit ${short}. It was on ${from.id.slice(0, 8)}, and 1 commit is no longer on it.`),
      };
    },
  };
}
