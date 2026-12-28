# Secrets key

## Secrets key

The key that seals connection and secret values lives in
`<data dir>/secrets.key`. How it is stored follows `[server]`:

| Auth setting | Key file | Protected from agents |
| --- | --- | --- |
| `token_sha256` (the default) | locked with the operator token (PBKDF2-HMAC-SHA512, AES-256-GCM) | yes: nothing on disk opens it |
| user accounts, no `token_sha256` | locked with admins' passwords and passkeys alone (see [Accounts without token_sha256](/docs/user/guides/secrets-key.md#accounts-without-token_sha256)) | yes, but when every admin loses theirs, every value is lost |
| `token` (plaintext), no accounts | locked with the token in config.toml | no: an agent can read the token |
| `auth = "off"`, no accounts | 32 raw bytes | no |

With `token_sha256` the server cannot open the key until the human signs in or
sends any request with the operator token after a start (a browser that signed
in with it does so by itself; one that came in through `delta-agent token url`
cannot, because the link does not hold the token), or an admin signs in
with their password (see [Admins' passwords open the key](/docs/user/guides/secrets-key.md#admins-passwords-open-the-key))
or a passkey that opens it (see [Admins' passkeys open the key](/docs/user/guides/secrets-key.md#admins-passkeys-open-the-key));
the hash in config.toml does not open it. Until then tasks that need a secret or a loaded
connection wait in the queue, an agent's secret read gets
`503 secrets_locked`, connections cannot be edited, and transcripts of tasks
in a project with sealed values are not stored (they resume once the key
opens, so nothing is stored unmasked). A run token never opens the key. An
existing plain key is locked in place on that first request. The server also
marks itself non-dumpable, so an agent cannot read the open key from its
memory with a debugger or `/proc/<pid>/mem`.

To move an existing install to the protected setup, replace `token` with its
hash and restart; the next signed-in request locks the key:

```bash
printf %s "$TOKEN" | sha256sum | cut -d' ' -f1   # [server] token_sha256 = "<this>"
delta-agent secrets status                          # none, plain, locked or open
```

Settings › Access › New operator token changes the token while the server runs
and moves the key it holds open, without the old token. After a restart that
nobody signed in to with the token the key is locked, and the change is refused
rather than lose every value.

`delta-agent token new` (or `rotate`) changes the token and rewraps the key in one
step from a shell; the values do not change. A plain key is locked with the new token at once. A
locked one needs the current token from stdin (with a plaintext
`[server] token` it takes that one), and the command refuses without it
rather than leave the key unreadable:

```bash
printf '%s\n' "$OLD_TOKEN" | delta-agent token new --current-token-stdin
```

`delta-agent secrets relock` rewraps the key alone: stdin gives the current token
on the first line and the new one on the second (empty stores the key plain),
so neither reaches argv:

```bash
printf '%s\n%s\n' "$OLD_TOKEN" "$NEW_TOKEN" | delta-agent secrets relock
```

`delta-agent doctor` reports the key's state. `delta-agent secrets scrub
--token-stdin` reads the operator token from stdin to open a locked key.
Where an admin's password opens the key (below), `--user NAME` opens it with
that admin's password from stdin instead of the token, for `secrets scrub`,
`secrets relock` (the password replaces the current token's line) and
`delta-agent restore`, which then checks that the key opens the backup's values.
On a terminal the password is asked for without echo. The account must be an
enabled admin and the password must open their slot; nothing is printed of
either, and a key that is not locked needs no password, so `--user` is
refused there.

### Admins' passwords open the key

Once [user accounts](/docs/user/concepts/accounts.md#user-accounts-and-roles) exist, a team signs in with
passwords rather than the operator token. So that a restart does not leave
every secret locked until someone finds the token, the locked key file also
holds a **key slot** per admin: the same key wrapped again under that
admin's password (PBKDF2-HMAC-SHA512, AES-256-GCM, as for the token). After a
restart the first admin to sign in with their password opens the key, and
tasks waiting for it start. The timeline records who opened it
(`secrets.unlocked`).

- An admin's slot is added at their first password sign-in while the key is
  open (an admin created while it is open gets one at once). Operators and
  viewers never hold one.
- A browser whose sign-in outlived the restart enters the password again:
  the locked-key notice on the Connections page and under Settings offers it
  to an admin whose password opens the key
  (`POST /api/me/secrets-key/unlock`).
- Changing your own password rewraps your slot under the new one. An admin
  resetting someone's password does the same while the key is open, and
  drops the slot while it is locked; the next sign-in adds it back. Taking
  the admin role away, disabling or deleting the account drops the slot, and
  so does `delta-agent user passwd|role|disable|remove`. At every start, and
  whenever the key opens, slots of accounts that may no longer hold one go.
- The slots are in `secrets.key`, not in the database, so a database backup
  still opens nothing on its own. Anyone who can read the key file can try
  to guess an admin's password against their slot, as they can against the
  password hash in the database: choose admin passwords accordingly.
- The operator token keeps opening the key and stays the way back in.
  `delta-agent token new` and `delta-agent secrets relock` keep the slots;
  storing the key plain drops them. `delta-agent secrets status` counts them.

### Admins' passkeys open the key

An admin who signs in with a [passkey](/docs/user/concepts/accounts.md#passkeys-and-single-sign-on) alone
never types the password that opens the key, so a passkey can open it too.
Delta Agent asks the passkey for the WebAuthn **PRF** extension (`hmac-secret`):
a secret only that passkey can compute, after it checked your PIN or
biometrics. The locked key file holds a slot for it, like a password's.

- **Adding one.** Add a passkey under Settings → Your account while the key
  is locked under a token or a password and open in the server. Most devices
  give the secret only when the passkey is used, so the browser asks for it
  a second time. The passkey then shows **Opens the secrets key**. If you
  close that second prompt, or added the passkey earlier, your next passkey
  sign-in while the key is open adds the slot.
- **Opening it.** After a restart, signing in with the passkey opens the key,
  on its own or as the second step after a password. A browser that stayed
  signed in gets **Unlock with a passkey** in the locked-key notice. The
  timeline names the passkey (`secrets.unlocked`).
- **Which passkeys.** The device and the browser must both support PRF:
  current Android, iCloud Keychain, Windows Hello and most FIDO2 security
  keys do, some password managers do not. A passkey without it signs in as
  before and opens nothing. A passkey opens the key only at the address it
  was added at.
- **Keeping in step.** Removing the passkey, taking the admin role away, and
  disabling or deleting the account drop the slot. A new password leaves it.
- **A passkey never locks a key by itself.** It joins a key a password or the
  operator token locked, because a passkey can be lost with its device. The
  last passkey that opens a key no token opens cannot be removed.
- The commands that run without the server cannot ask a passkey: they need an
  admin's password or the operator token.

### Accounts without token_sha256

A team that signs in with passwords may have no operator token, or a
plaintext `[server] token` that every agent can read in config.toml. Once
user accounts exist and `token_sha256` is not set, the key is locked with
admins' key slots alone: their passwords and passkeys, and no operator-token
wrapping.

- The first admin password the server sees locks it: creating the first
  admin in Settings › Users, an admin's password sign-in, an admin's new
  password, or the password field in the key's notice (Settings ›
  Connections, the Connections page). A plain key is locked in place, so
  every value keeps opening; with no key yet one is written locked. The
  timeline records it (`secrets.locked`). Other admins get their slots as
  above.
- A key still locked under a plaintext `[server] token` loses that wrapping
  once an admin's password opens it, at once or at the next start: the token
  keeps signing in, but opens nothing that config.toml gives away.
- After a restart the key stays locked until an admin signs in with their
  password or a passkey that opens it; tasks that need a value wait as they do under `token_sha256`.
  The plaintext token never opens or locks it.
- **The risk**: only admins' passwords and passkeys open the key. If every
  admin loses theirs, the stored connection and secret values are lost for good, and a
  password reset (`delta-agent user passwd`) cannot bring them back. The
  first-admin form, `delta-agent user add`, the key's notice and `delta-agent
  doctor` say so before the key is locked, and the notice and doctor keep
  saying it afterwards. Keep more than one admin, or set `token_sha256`.
- Nothing takes away the last password or passkey that opens the key: taking
  the admin role, disabling, deleting or (while the key is locked) resetting
  the password of the only admin who opens it, or removing the only passkey
  that does, answers `409 illegal_transition` until another admin's password
  or passkey opens it too.
  `delta-agent user passwd|role|disable|remove` refuse the same without
  `--force`; even with it, and at every start, the last slot stays in the
  key file, so making that person an enabled admin again opens the key
  again.
- **The way back in** is `token_sha256`: run `delta-agent token new` (it
  leaves a key locked with passwords as it is) and restart. Once an admin's
  sign-in has opened the key, the first request with the new token wraps
  it under that token too, and from then on the key works as in the table's
  first row. With the server stopped, `delta-agent secrets relock --user NAME`
  does the wrapping instead: stdin gives that admin's password, then the
  new token; set `token_sha256` to the token's SHA-256 afterwards. Until
  then the token opens nothing, here or on the server.
- The commands that run without the server open the key with an admin's
  password: `delta-agent secrets scrub --user NAME`, `delta-agent secrets relock
  --user NAME` and `delta-agent restore --user NAME`, the password on stdin.
- After `delta-agent restore` of an older database, each admin's slot still
  opens with the password it was made with. An admin whose password changed
  after the backup sets it back to the newer one with
  `delta-agent user passwd NAME` and signs in with that.
While the key is locked, an agent's write that stores text in a project with
sealed values (an issue, a comment, a memory, an artifact) answers
`503 secrets_locked`, and that project's tracker does not sync, because the
text could not be masked.

This boundary holds only against an agent limited to your user's files and
processes. An agent that can become root (membership in the `docker` group, a
passwordless `sudo`, WSL interop with `wsl.exe -u root`) can read the open key
from the server's memory; run agents as a separate OS user to close that
(see [Agent user](/docs/user/guides/agent-user.md#agent-user)).

## Scrubbing stored text

Text stored before Delta Agent masked it (messages before masking existed,
artifacts, issues and the rest before it covered them), or before you added
the secret it holds, can still carry a value. Mask it in place with the same
rules as new text:

```bash
delta-agent secrets scrub --dry-run   # count per table and project; writes nothing
delta-agent secrets scrub             # rewrite rows and their search entries
```

With a locked secrets key, pipe the operator token in:
`printf %s "$TOKEN" | delta-agent secrets scrub --token-stdin`. Where an
admin's password opens it, as it alone does under accounts without
`token_sha256`, give the admin's name and pipe their password in instead:
`printf '%s\n' "$PASSWORD" | delta-agent secrets scrub --user ada` (on a
terminal it is asked for without echo).
`delta-agent doctor --mask-messages` is the older spelling and runs the same pass.

The server runs the same pass by itself when a secret or connection value is
added or changed, or reaches a project it did not reach before (a shared
secret or a connection shared with more projects, a connection switched on):
over the projects that value reaches only, in the background. It reads a
bounded run of rows at a time and pauses after each page and small rewrite
for at least as long as it held the database, so the API and the agents'
transcripts keep it meanwhile. Saves made while a pass runs are taken up by the next
one. Its `secrets.scrub_pass` row is marked `automatic` and names what was
saved (never a value) and the projects it covered. A restart drops a pass not
yet finished, and the server log says when one stopped or failed: run
`delta-agent secrets scrub` then. The secret and connection dialogs say what no
pass can reach: copies already sent to an issue tracker or a webhook, and
backups made before.

It covers messages, artifacts and their earlier versions, issues (with their
tracker snapshot), issue comments, memories, learning proposals, check
output, the webhook delivery log and the timeline. Each project's rows are
masked with that project's secrets, the shared secrets it gets and its loaded
connections, so a value of another project is left alone, as it is for new
text; credential shapes are masked everywhere. Rows are rewritten in place: an
artifact gets no new version and an issue is not pushed to its tracker again
(a value already pushed stays in the tracker). Each task whose rows changed
gets a `secrets.scrubbed` timeline row with the counts per table, and the pass
adds one `secrets.scrub_pass` row with the totals; neither carries a value.
Freed pages are zeroed, the old terms are taken out of the search indexes
(SQLite FTS5's `secure-delete`, for the pass's own rewrites only), and the
write-ahead log is truncated when no other process holds it. It
takes no backup, because a fresh copy would hold the values it removes:
backups and exports made before the pass still contain them, so delete or
re-protect those yourself. Running it again changes nothing. It needs no
herdr and is safe while the server runs: a row the server writes between the
pass's read and its rewrite keeps what the server wrote.
