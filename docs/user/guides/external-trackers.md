# External issue trackers

Delta Agent's issues live in Delta Agent by default. A project can also mirror
them with **GitHub Issues**, **GitLab issues**, **Linear** or **Jira Cloud**. Open
**Issues → Tracker**, pick the provider and name the repository
(`owner/name`), GitLab project path (`group/name`, plus the base URL of a
self-hosted instance), Linear team key or Jira project key (`ENG`).

For **Jira Cloud**, enter your site root (`https://example.atlassian.net`).
Save your Atlassian email and an [API token without scopes](https://support.atlassian.com/atlassian-account/docs/manage-api-tokens-for-your-atlassian-account/)
together as one project secret in the form `email:API_TOKEN`. Select the
secret by name. Use an account with access to the project and permission
to create and edit issues, transition them and post comments as needed.
Scoped tokens use a different gateway, which this integration does not use.

Jira exports create **Task** issues. The project must allow that issue type
with the standard fields. Delta Agent treats Jira's Done category as closed and
uses a direct workflow transition to close or reopen an issue. Priority and
finer workflow states stay separate. Descriptions and comments sync as plain
text. Editing a description in Delta Agent replaces its Jira formatting.
Group- or role-restricted comments and comments marked internal are skipped.

- **Credentials.** Store a token as a [secret](/docs/user/concepts/connections.md) and name it in
  the tracker settings; Delta Agent opens it only to call the tracker and never
  shows or logs it. GitHub and GitLab can instead borrow the `gh` or `glab`
  login on this machine (leave the secret empty). Linear needs a personal API
  key. **Test** checks the settings without changing anything.
- **Import** (on by default) files the tracker's open issues in Delta Agent,
  in the backlog (or triage or to-do, as you choose; Linear keeps its own
  states), and keeps importing new ones.
- **Export** (off by default) creates a tracker issue for every issue you
  file, or accept from triage, from then on. Agent and trigger proposals
  wait in triage as before and are never sent until you accept them. An
  older issue goes over with **Send to tracker** on its page, and **Link**
  attaches an issue to one that already exists there (`#12`, `ENG-42`).
- **Agent briefs go without images.** The description of an issue filed from
  an Agent thread reaches the tracker with images as links and diagrams as
  source, so opening it there does not load them from an outside address. The
  description in Delta Agent keeps them. See [Privacy](/docs/privacy.md).
- **Both ways.** Title, description, labels and status sync (priority too
  for Linear) as a three-way merge: whichever side changed a field since the
  last sync wins that field, so an edit is not lost to the other side.
  Changes in Delta Agent go out within moments, including the status an issue
  takes from its tasks; the tracker is read every 5
  minutes or when you press **Sync now**. GitHub and GitLab only know open
  and closed, so an open issue keeps Delta Agent's finer status. Closing an issue
  in the tracker closes it in Delta Agent: that is a person's decision there.
- **Agent mode asks first.** Before an [agent in Agent mode](/docs/user/concepts/agent-mode.md#what-an-agent-may-do-in-work)
  changes, comments on, closes or accepts an issue in a way that reaches the
  tracker, it shows you a card that says so. Only an agent on **Autopilot**
  does it without asking. That includes closing the issue of a step in a
  [plan you approved](/docs/user/concepts/agent-mode.md#turn-a-conversation-into-a-plan).
  An agent that you let
  [close issues it judges done](/docs/user/concepts/agent-mode.md#let-an-agent-close-issues-it-judges-done)
  closes them in the tracker too, without a card and on every level.
- **Agent edits wait for you.** When a task's agent changes a linked issue's
  title, description, labels or priority, the change stays in Delta Agent:
  the tracker would show it as written by the token's account. The issue's
  tracker panel lists the held fields; **Send changes** sends them. Status
  moves from task activity still go out on their own.
- **Comments.** A comment written in the tracker shows up in the issue's
  activity in Delta Agent with the next sync, and a comment you write on the
  issue page is posted there too (with the tracker token, so it appears as
  that account's). The fix of a task you mark done goes to a linked issue as
  a comment instead of into its description. Linking or importing an issue
  brings its earlier comments once; a comment that could not be posted is
  retried with every sync.
- Each issue shows its tracker key and link. Pausing the tracker keeps the
  links; removing it, or switching to another repository, clears them. No
  issue is ever deleted in either place.
