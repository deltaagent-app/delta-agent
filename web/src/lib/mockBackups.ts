/*
 * Mock of Settings › Data (GET /api/admin/backups, POST /api/admin/backup,
 * DELETE /api/admin/backups/{name}). The fixture shows each kind of copy:
 * manual, daily and weekly scheduled copies, the one taken before an upgrade,
 * the one a restore set aside, a legacy raw .db copy, an unreadable file and
 * one a newer build wrote. Downloads need the server; the panel disables them
 * here.
 */
import type { Backup, BackupList } from "./api";
import type { MockResponse } from "./mock";

const DIR = "/home/dev/.local/share/delta-agent/backups";
const SCHEMA = 54;

function stamp(date: Date): string {
  const pad = (n: number) => String(n).padStart(2, "0");
  return (
    `${date.getUTCFullYear()}${pad(date.getUTCMonth() + 1)}${pad(date.getUTCDate())}-` +
    `${pad(date.getUTCHours())}${pad(date.getUTCMinutes())}${pad(date.getUTCSeconds())}`
  );
}

function copy(hoursAgo: number, suffix: string, fields: Partial<Backup>): Backup {
  const at = new Date(Date.now() - hoursAgo * 3_600_000);
  const compressed = fields.compressed ?? true;
  const name = `delta-agent-${stamp(at)}${suffix ? `-${suffix}` : ""}.db${compressed ? ".zst" : ""}`;
  return {
    name,
    path: `${DIR}/${name}`,
    bytes: 64_000_000,
    modified_at: at.toISOString(),
    kind: "manual",
    compressed,
    schema_version: SCHEMA,
    restorable: true,
    ...fields,
  };
}

function nextBackupAt(): string {
  const at = new Date();
  at.setDate(at.getDate() + 1);
  at.setHours(3, 0, 0, 0);
  return at.toISOString();
}

export interface BackupsMock {
  route(method: string, pathname: string): MockResponse | null;
}

export function createBackupsMock(): BackupsMock {
  const backups: Backup[] = [
    copy(9, "daily", { kind: "daily", bytes: 63_200_000 }),
    copy(5, "", { bytes: 64_100_000 }),
    copy(33, "weekly", { kind: "weekly", bytes: 61_400_000 }),
    copy(30, `migrate-v${SCHEMA - 1}-to-v${SCHEMA}`, {
      kind: "migration",
      schema_version: SCHEMA - 1,
      migrated_to: SCHEMA,
      bytes: 62_500_000,
    }),
    copy(54, "before-restore", { kind: "restore", bytes: 60_800_000 }),
    copy(170, "before-fix-usage", { kind: "other", compressed: false, schema_version: SCHEMA - 4, bytes: 388_000_000 }),
    copy(400, "", { compressed: false, schema_version: SCHEMA + 1, restorable: false, bytes: 1_790_000_000 }),
    {
      name: "copied-by-hand.db",
      path: `${DIR}/copied-by-hand.db`,
      bytes: 4096,
      modified_at: new Date(Date.now() - 900 * 3_600_000).toISOString(),
      kind: "other",
      compressed: false,
      schema_version: 0,
      restorable: false,
      error: "not a Delta Agent database: it has no schema_migrations table",
    },
  ];

  const list = (): BackupList => ({
    dir: DIR,
    db: "/home/dev/.local/share/delta-agent/delta-agent.db",
    db_bytes: 284_000_000,
    db_free_bytes: 96_000_000,
    schema_version: SCHEMA,
    keep_migration_backups: 1,
    keep_manual_backups: 5,
    backup_time: "03:00",
    keep_daily_backups: 7,
    keep_weekly_backups: 4,
    next_backup_at: nextBackupAt(),
    secrets_key: "/home/dev/.local/share/delta-agent/secrets.key",
    backups: backups.map((b) => ({ ...b })),
  });

  return {
    route(method, pathname) {
      if (method === "GET" && pathname === "/api/admin/backups") {
        return { status: 200, body: list() };
      }
      if (method === "POST" && pathname === "/api/admin/backup") {
        const made = copy(0, "", { bytes: 64_300_000 });
        backups.unshift(made);
        return { status: 200, body: { ...made } };
      }
      const prefix = "/api/admin/backups/";
      if (method === "DELETE" && pathname.startsWith(prefix)) {
        const name = decodeURIComponent(pathname.slice(prefix.length));
        const index = backups.findIndex((b) => b.name === name);
        if (index < 0) {
          return {
            status: 404,
            body: { error: { code: "not_found", message: "backup not found" } },
          };
        }
        backups.splice(index, 1);
        return { status: 200, body: { deleted: true, name } };
      }
      return null;
    },
  };
}
