-- Push devices, their VAPID key, and held notifications.
--
-- Additive, in-place upgrade: three new tables, nothing existing changes. A
-- database upgraded from an older version has no push device, no key (one is
-- created on first use) and nothing held.
--
-- push_device is one browser's Web Push subscription: a phone's home-screen
-- app or a desktop browser. endpoint, p256dh and auth are the subscription;
-- they are never returned by the API (only the endpoint's scheme and host).
-- Its deliveries go through the webhook delivery log with the device id as
-- the destination and the format "webpush".
--   * events and projects are JSON string lists: the events it receives and
--     the project ids it is limited to ([] = every project).
--   * digest is "" (send at once) or an interval such as "1h".
--   * ignore_quiet_hours sends during quiet hours too.
--   * origin is the page origin it subscribed from.
--   * last_success_at, last_error and last_error_at describe its last push.
--
-- push_key holds the one VAPID key pair (RFC 8292) the server signs pushes
-- with: the P-256 private scalar and the uncompressed public point, both
-- base64url. A subscription is bound to the public key, so losing the row
-- means every device subscribes again.
--
-- notification_hold is a notification quiet hours or a digest held back
-- from one channel (a destination name or a push device id). When the
-- channel's digest interval has passed since its oldest row, and no quiet
-- time is on for it, every row of the channel goes out as one digest
-- delivery and is deleted. title, summary and path are masked like a
-- delivery payload; path is relative to Platform's origin.

CREATE TABLE IF NOT EXISTS push_device (
  id                 TEXT PRIMARY KEY,
  endpoint           TEXT NOT NULL UNIQUE,
  p256dh             TEXT NOT NULL,
  auth               TEXT NOT NULL,
  label              TEXT NOT NULL DEFAULT '',
  origin             TEXT NOT NULL DEFAULT '',
  events             TEXT NOT NULL DEFAULT '[]',
  projects           TEXT NOT NULL DEFAULT '[]',
  digest             TEXT NOT NULL DEFAULT '',
  ignore_quiet_hours INTEGER NOT NULL DEFAULT 0,
  created_at         INTEGER NOT NULL,
  updated_at         INTEGER NOT NULL,
  last_success_at    INTEGER,
  last_error         TEXT NOT NULL DEFAULT '',
  last_error_at      INTEGER
);

CREATE TABLE IF NOT EXISTS push_key (
  id          INTEGER PRIMARY KEY CHECK (id = 1),
  private_key TEXT NOT NULL,
  public_key  TEXT NOT NULL,
  created_at  INTEGER NOT NULL
);

CREATE TABLE IF NOT EXISTS notification_hold (
  id         TEXT PRIMARY KEY,
  channel    TEXT NOT NULL,
  project_id TEXT,
  event      TEXT NOT NULL,
  task_id    TEXT NOT NULL DEFAULT '',
  run_id     TEXT NOT NULL DEFAULT '',
  title      TEXT NOT NULL DEFAULT '',
  summary    TEXT NOT NULL DEFAULT '',
  path       TEXT NOT NULL DEFAULT '',
  reason     TEXT NOT NULL,
  created_at INTEGER NOT NULL
);

CREATE INDEX IF NOT EXISTS idx_notification_hold_channel ON notification_hold(channel, created_at);
