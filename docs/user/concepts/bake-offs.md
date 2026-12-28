# Bake-offs

A **bake-off** sends one brief to two or three agent configurations (another
account, agent platform, model, effort or context setting) and lets you
compare the results before you keep one or close without a winner. In **New
task**, tick **Bake-off** under the account and platform pickers: your picks
above are the first contender, and each extra row chooses another account,
agent platform, model and effort (*Add a third contender* for three). The
configurations must differ. Contenders may also differ only in their Delta Agent
core or compaction window (`platform_core`, `autocompact_tokens`, under
**More options** for contender 1 and on each contender row).

- **Each contender is an ordinary task** titled `<title> · <configuration>`,
  with its own conversation, timeline, checks and rubric. It always runs in
  its own git worktree, even when `[git] worktrees` is off, so the folder
  must be a git repository with a commit; anything else is refused before a
  task is created. Attached images are copied privately for every contender,
  so deleting one does not remove the others' images. A linked issue covers
  every contender.
- **Queue**: contenders are admitted independently and count against
  `max_concurrent` and `max_per_repo` like any task, so with
  `max_per_repo = 1` they run one after the other. The limit-aware queue can
  hold one contender while another runs (shown in the comparison). Durations
  start at each contender's own
  first run, so waiting in the queue does not count against it.
- **Find it again**: **Bake-offs**, folded under **Tasks** in the rail (`g c`),
  lists every bake-off of the project: ready to compare, running, and kept or
  closed, each with its brief and a lamp per contender. The undecided ones also
  sit under that rail item on every page (lamps and how many have settled, such
  as `2/3`) and in the dashboard's **Bake-offs** section, live. Each contender's
  row in Tasks has a **Compare bake-off** link.
- **Ready to compare**: once every contender has left the active states
  (queued, starting, running, needs input, waiting) for 5 seconds, Delta Agent
  sends one `bake_off_ready` [notification](/docs/user/concepts/notifications.md) that opens the
  comparison. It goes out once per bake-off, even when you send a contender
  back to work and it settles again. With [user accounts](/docs/user/concepts/accounts.md#user-accounts-and-roles)
  it reaches the person who started the bake-off and whoever watches a
  contender, and the bake-off is listed in their **Waiting on me** until they
  decide.
- **Compare** (`/bake-offs/{id}`, linked from all of the above): per
  contender the status, queue hold, cost, tokens, wall-clock and active time,
  time spent waiting on you, the changed files with the full diff on demand,
  checks and rubric, and the final reply. Columns sit side by side on a wide
  window and become tabs below 860 px.
- **Keep this one** asks first and lists exactly what goes: each other
  contender is stopped and its worktree folder deleted with any uncommitted
  changes (branches are kept). You choose to merge the kept branch into your
  checkout now (the usual merge refusals apply, and a refused merge changes
  nothing) or to leave its worktree for a later merge or pull request. The
  decision is recorded on the bake-off and on every contender's timeline.
  Nothing picks a winner for you, and the kept task stays in review until you
  mark it done.
- **Close without a winner** is available while the bake-off is undecided. It
  asks first and lists which contenders will be stopped and which worktree
  folders will be deleted with their uncommitted changes (branches are kept).
  Closing is explicit: the API requires `{"close": true}`, and an empty or
  malformed keep request is refused without changing anything. The comparison
  then shows **Closed without a winner**, with no kept task and the decision
  time when available (older decisions may have no timestamp). The timestamped
  decision is recorded on the bake-off and every contender's timeline. Nothing
  is marked done.
- A contender's brief cannot be edited (start a new bake-off), and it cannot
  drop its worktree. Deleting a contender keeps its column, marked deleted;
  the bake-off goes with its last contender.

## From a chat

An agent in [Agent mode](/docs/user/concepts/agent-mode.md) can run a bake-off
for you. Ask for one, for example "Run a bake-off for this with Sonnet and Opus".

1. The card **Start this bake-off?** shows how many tasks start and the model,
   effort and subscription of each. An agent that may start work without asking
   does not show it, unless one of its limits is reached. The limits count every
   contender.
2. The agent tells you in the same chat once all of them have finished, a failed
   one included.
3. Ask which to keep. The agent compares them and puts its recommendation, with
   reasons, on a card. This card always needs you. It can also propose to merge
   the kept branch, or to close the bake-off without a winner. **Reject** changes
   nothing.

When a contender changes while the card waits, accepting shows the card again
with the new facts.
