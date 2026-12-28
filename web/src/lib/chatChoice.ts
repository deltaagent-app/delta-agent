import type { ChatAccount, ChatChoice, ChatChoicePatch, ChatChoices, ChatRoom } from "./api";
import { parseFamilyChoice } from "./modelChoice";

/* What an Agent chat runs on: no React, no i18n, so node --test can import it
   (scripts/chatChoice.test.mjs). Who may use what is the server's to decide
   (internal/orchestrator/thread_choice.go). */

/** Why the server refuses a choice, as an error's code and as a skipped scheduled run's. */
export const CHOICE_PROBLEMS = [
  "subscription_blocked",
  "model_blocked",
  "claude_account_removed",
  "claude_account_not_allowed",
  "claude_account_per_turn",
  "model_unavailable",
  "codex_not_chosen",
  "codex_not_allowed",
  "codex_unavailable",
  "model_unpriced",
] as const;

/** A refused request says only that something of the choice is blocked. */
const BLOCKED = "blocked_by_preferences";

export type ChoiceProblem = (typeof CHOICE_PROBLEMS)[number] | typeof BLOCKED;

/** The refusal a code names, if it is one. */
export function choiceProblem(code: string | null | undefined): ChoiceProblem | null {
  if (code === BLOCKED) return code;
  return CHOICE_PROBLEMS.find((problem) => problem === code) ?? null;
}

/** What pays for a reply: a Claude account, or Codex. */
export type ChatPayer = Pick<ChatChoice, "kind" | "account">;

/** One value per payer: Codex has no account of its own. */
export function payerKey(payer: ChatPayer): string {
  return `${payer.kind}:${payer.account}`;
}

/** The listed account a choice or a run is on. */
export function payerOf(accounts: readonly ChatAccount[], payer: ChatPayer | undefined): ChatAccount | undefined {
  return payer && accounts.find((entry) => payerKey(entry) === payerKey(payer));
}

/** "Opus 5.6" for "claude-opus-5-6", "GPT-6.2 Sol" for "gpt-6.2-sol"; an id of another shape is its own name. */
export function chatModelName(id: string): string {
  const gpt = /^gpt-(\d+(?:\.\d+)?)(?:-([a-z]+))?$/.exec(id);
  if (gpt) return `GPT-${gpt[1]}${gpt[2] ? ` ${gpt[2][0].toUpperCase()}${gpt[2].slice(1)}` : ""}`;
  const parts = /^claude-([a-z]+)-(\d{1,2})(?:-(\d{1,2}))?(?:-\d{8})?(?:\[[^\]]*\])?$/.exec(id);
  if (!parts) return id;
  const [, family, major, minor] = parts;
  return `${family[0].toUpperCase()}${family.slice(1)} ${minor ? `${major}.${minor}` : major}`;
}

/** The name of what a choice means now, a family by its newest version; "" for the CLI's own default. */
export function choiceModelName(choice: ChatChoice, accounts: readonly ChatAccount[]): string {
  if (!choice.model) return "";
  const family = parseFamilyChoice(choice.model);
  if (!family) return chatModelName(choice.model);
  const listed = payerOf(accounts, choice)?.families.find((entry) => entry.choice === choice.model);
  return listed ? `${listed.label} ${listed.version}` : family.label;
}

function offers(account: ChatAccount, model: string): boolean {
  return account.families.some((family) => family.choice === model) || account.models.some((entry) => entry.id === model);
}

/** The levels a model of an account takes; without a model, those of its default. */
export function effortsOf(account: ChatAccount, model: string | undefined): string[] {
  const listed = account.families.find((family) => family.choice === model) ?? account.models.find((entry) => entry.id === model);
  return listed?.efforts ?? account.efforts;
}

/** The same model and effort on another account; one it does not offer becomes its default. */
export function onAccount(account: ChatAccount, choice: ChatChoice | undefined): ChatChoice {
  const model = choice?.model && offers(account, choice.model) ? choice.model : "";
  const effort = choice?.effort && effortsOf(account, model).includes(choice.effort) ? choice.effort : "";
  return {
    kind: account.kind, account: account.account,
    ...(model ? { model } : {}), ...(effort ? { effort } : {}),
  };
}

/** The room an account's plan has for what a choice runs there: a full limit of another line of models does not count. */
export function roomOn(account: ChatAccount, choice: ChatChoice | undefined): ChatRoom {
  const { model } = onAccount(account, choice);
  return account.families.find((family) => family.choice === model) ?? account.models.find((entry) => entry.id === model) ?? account;
}

/** The accounts a turn on this choice could move to now, those that cost nothing extra first. */
export function otherAccounts(choices: ChatChoices | null, not: ChatPayer | undefined, choice?: ChatChoice): ChatAccount[] {
  return (choices?.accounts ?? [])
    .filter((entry) => !(not && payerKey(entry) === payerKey(not)) && !entry.unavailable && entry.signed_in && !entry.budget_reached && !roomOn(entry, choice).full)
    .sort((a, b) => Number(a.per_turn) - Number(b.per_turn));
}

/** As the API takes a choice: none is an empty object. */
export function choicePatch(choice: ChatChoice | undefined): ChatChoicePatch {
  return choice ?? {};
}

export function sameChoice(a: ChatChoice | undefined, b: ChatChoice | undefined): boolean {
  // Without an account it is no choice, but for Codex, which has none to name.
  const kind = (choice: ChatChoice | undefined) => (choice?.account || choice?.kind === "codex" ? choice.kind : "");
  return kind(a) === kind(b) && (a?.account ?? "") === (b?.account ?? "") && (a?.model ?? "") === (b?.model ?? "") && (a?.effort ?? "") === (b?.effort ?? "");
}
