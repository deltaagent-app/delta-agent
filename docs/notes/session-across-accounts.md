# Can a session go on under another account of the same agent?

Tested on 2 January 2027 with Claude Code 2.1.358 and codex-cli 0.180.0.

| Agent | Answer | In Delta Agent |
| --- | --- | --- |
| Claude Code | Yes, with the session's log in the other account's folder. Claude Code asks the person first | A person can keep the session in a switch (`task_switch_session.go`) |
| Codex | The CLI resumes it. Whether OpenAI's server accepts the saved reasoning under another account is not known | A switch starts a new session; there is one Codex account |

## Claude Code

Tested with two real accounts of different organisations. A session is its log,
`<config folder>/projects/<folder>/<session>.jsonl`, with a folder of the same
name for long tool results.

| What was done | Result |
| --- | --- |
| Resume on B without the log | "No conversation found with session ID" |
| Log copied, `-p --resume` | Refused: the session was started with another account |
| Log copied, `-p --resume --allow-account-switch` | Goes on with the same id. The flag works only with `--print` |
| Log copied, in the terminal | Asks "This session belongs to another account": exit, change login, or copy to the account and go on; then asks once more. The default is no, both times |
| The same with `--fork-session --session-id <new>` | Asks the same; after a yes the session goes on under the chosen id, owned by B, and knows what was said before |
| A log without a `session-owner` record, `-p --resume --fork-session --session-id <new>` | Goes on without a question |

Claude Code writes `session-owner` for a signed-in account. With a sign-in that
Delta Agent holds (`CLAUDE_CODE_OAUTH_TOKEN`) the log has none, so nothing asks.
That is why Delta Agent's own dialog says what goes to the other account. Delta
Agent copies the record as it is, never adds `--allow-account-switch` and never
answers the question.

B cannot use A's thinking when the organisations differ; Claude Code leaves it
out and says so. Messages and tool results stay.

The whole switch was run on a throwaway server with both accounts, once on herdr
0.9.5 and once on the built-in terminal host. The agent read a word from a file,
the file was deleted, and after the switch the agent still knew the word. With
"Exit Claude Code" instead, the run failed and **Retry** started a new session.

Not tested: the terminal with a log that has no owner, a switch between two
sign-ins that Delta Agent holds, and a remote runner.

## Codex

Tested with the real program, two stand-in ChatGPT sign-ins and a stand-in
server, so this shows what the CLI does and not what OpenAI's server does.

| What was done | Result |
| --- | --- |
| Resume on B, nothing shared | Exits; no request |
| The rollout file copied, B's own SQLite data | Goes on: sends the full history, with A's encrypted reasoning, as B |
| `sessions` linked to one folder, each its own SQLite data | Goes on |
| `sessions` linked, one `CODEX_SQLITE_HOME` for both | Goes on |
| Back on A afterwards | Goes on with the full history |
| `features.cli_resume_account_check=true` | Refused: the thread was created with a different account. Off by default, under development |
| The server answers `invalid_encrypted_content` | The turn fails and the CLI does not recover |

People report the last case when they go from a ChatGPT sign-in to an API key
([1](https://community.openai.com/t/codex-app-cannot-resume-session-after-api-key-switch-encrypted-content-organization-id-mismatch/1374803),
[2](https://community.openai.com/t/unable-to-use-apikey-to-resume-a-session-that-was-chatgpt/1361697)).
It may happen between two ChatGPT accounts too.

To settle it: sign in a second ChatGPT account in a folder of its own
(`CODEX_HOME=<folder> codex login`), copy a rollout file of the first account
there, and run `codex exec resume <session>` with that `CODEX_HOME`. Keeping the
session then also needs more than one Codex account in Delta Agent, and a new
session when the first turn is refused.

## A home folder for each task

Sharing a session fits that. With one home for the task and the sign-in kept
outside it, every account finds the log where it is, and nothing is copied. It
is so today for an agent user and in a container (`agentReadHome`).
