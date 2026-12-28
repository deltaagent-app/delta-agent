import type { AgentModels, ChatChoice, ChatChoices, ChatOutcome, ChatRoom, PreferenceBlock } from "./api";
import { mockModelKey } from "./mockModelPreferences";
import { parseFamilyChoice } from "./modelChoice";
import { planBlock } from "./modelPreferences";
import { payerKey, type ChatPayer } from "./chatChoice";

/* What Agent chats run on in the demo: the server's rules from
   internal/orchestrator/thread_choice.go, without who may use an account. */

export interface MockChatAccount {
  /** "claude", or "codex", whose id is empty. */
  kind: string;
  id: string;
  label: string;
  signed_in: boolean;
  per_turn: boolean;
  /** A spend limit refuses every reply on it for now. */
  budget_reached: boolean;
  /** What its plan has left for a model; without one, any full limit counts. */
  room(model?: string): ChatRoom;
}

const EFFORTS = ["low", "medium", "high", "xhigh", "max"];
/** In what order the automatic choice tries families once the default account is blocked. */
const AUTOMATIC = ["claude-sonnet", "claude-opus", "claude-haiku"];
const NO_ACCOUNT = { problem: { code: "subscription_blocked", message: "your settings block every Claude account chat could run on" } };

export function createChatChoiceMock(deps: {
  accounts(): MockChatAccount[];
  /** A kind's menu with its families, newest versions first. */
  models(kind: string): AgentModels;
  /** The person's blocks for the chats of an agent, "" for the built-in one. */
  blocks(agentId: string): PreferenceBlock[];
}) {
  const accountOf = (payer: ChatPayer | undefined) =>
    payer && deps.accounts().find(({ kind, id }) => payerKey({ kind, account: id }) === payerKey(payer));

  /** The menu without what the person blocked, each model with the levels chat offers. */
  function open(kind: string, agentId: string) {
    const held = deps.blocks(agentId);
    return deps.models(kind).models
      .filter((model) => !held.some((block) => (model.family && block.family === model.family) || (block.model && block.model === mockModelKey(model.id))))
      .map((model) => ({ ...model, efforts: kind === "codex" ? EFFORTS.filter((level) => model.efforts?.includes(level)) : EFFORTS }));
  }

  /** What a choice comes to now. */
  function check(choice: ChatChoice, agentId: string): ChatOutcome {
    const account = accountOf(choice);
    if (!account && choice.kind === "codex") return { problem: { code: "codex_unavailable", message: "Codex cannot write replies on this server: it is turned off" } };
    if (!account) return { problem: { code: "claude_account_removed", message: "the Claude account chosen here is removed: choose another" } };
    if (planBlock(deps.blocks(agentId), { kind: account.kind, account: account.id })) {
      return { problem: { code: "subscription_blocked", message: `you blocked the account "${account.label}"` } };
    }
    // Codex always runs an exact model.
    let model = choice.model || (account.kind === "codex" ? open(account.kind, agentId)[0]?.id : undefined);
    if (model) {
      const family = parseFamilyChoice(model)?.family;
      const means = (entry: AgentModels["models"][number]) => (family ? entry.family === family : entry.id === model);
      const found = open(account.kind, agentId).find(means);
      if (!found || (choice.effort && !found.efforts.includes(choice.effort))) {
        return !found && deps.models(account.kind).models.some(means)
          ? { problem: { code: "model_blocked", message: `you blocked ${model}` } }
          : { problem: { code: "model_unavailable", message: `"${account.label}" does not offer ${model} at that effort: choose another model` } };
      }
      model = found.id;
    }
    return {
      run: {
        kind: account.kind, account: account.id, account_label: account.label,
        ...(model ? { model } : {}), ...(choice.effort ? { effort: choice.effort } : {}),
      },
      ...(account.per_turn ? { per_turn: true } : {}),
    };
  }

  function automatic(agentId: string): ChatOutcome {
    const usual = check({ kind: "claude", account: "default" }, agentId);
    if (usual.run) return usual;
    for (const account of deps.accounts()) {
      if (account.per_turn || account.kind !== "claude") continue;
      for (const family of AUTOMATIC) {
        const next = check({ kind: "claude", account: account.id, model: `${family},newest` }, agentId);
        if (next.run) return next;
      }
    }
    return NO_ACCOUNT;
  }

  /** What an agent's chats start on. Somebody else's agent cannot make this person pay per reply. */
  function start(agentId: string, choice: ChatChoice | undefined, offered: boolean): ChatOutcome {
    if (!choice) return automatic(agentId);
    if (offered && choice.kind === "codex") return { problem: { code: "codex_not_chosen", message: "this agent starts on Codex: choose Codex yourself, or something else" } };
    const outcome = check(choice, agentId);
    if (offered && outcome.per_turn && choice.account !== "default") {
      return { problem: { code: "claude_account_per_turn", message: `this agent starts on the Claude account "${outcome.run?.account_label}", which costs money per turn: choose it yourself, or another` } };
    }
    return outcome;
  }

  return {
    accountOf,
    check,
    start,
    /** A choice as the API takes it: undefined clears it, null is not a choice. */
    parse(input: unknown): ChatChoice | undefined | null {
      if (!input || typeof input !== "object" || Array.isArray(input)) return null;
      const { kind = "claude", account = "", model = "", effort = "", ...rest } = input as Record<string, unknown>;
      if (Object.keys(rest).length || (kind !== "claude" && kind !== "codex") || typeof account !== "string" || typeof model !== "string") return null;
      if (kind === "codex" ? account : !account && (model || effort)) return null;
      if (kind === "claude" && !account) return undefined;
      if (effort !== "" && !EFFORTS.includes(effort as string)) return null;
      return { kind, account, ...(model ? { model } : {}), ...(effort ? { effort: effort as string } : {}) };
    },
    choices(agentId: string, from: ChatOutcome, thread?: ChatOutcome): ChatChoices {
      const menu = (kind: string) => {
        const models = open(kind, agentId);
        const efforts = (model: (typeof models)[number]) => (kind === "codex" ? { efforts: model.efforts } : {});
        const families = (deps.models(kind).families ?? []).flatMap(({ choice, label }) => {
          const newest = models.find((model) => model.family === parseFamilyChoice(choice)?.family);
          return newest ? [{ choice, label, version: newest.version ?? "", id: newest.id, ...efforts(newest) }] : [];
        });
        return { families, models: models.map((model) => ({ id: model.id, label: model.label ?? model.id, ...efforts(model) })), efforts: models[0]?.efforts ?? [] };
      };
      return {
        accounts: deps.accounts()
          .filter((account) => !planBlock(deps.blocks(agentId), { kind: account.kind, account: account.id }))
          .map(({ id, room, ...account }) => {
            const { families, models, efforts } = menu(account.kind);
            return {
              account: id, ...account, ...room(), efforts,
              families: families.map(({ id: model, ...family }) => ({ ...family, ...room(model) })),
              models: models.map((model) => ({ ...model, ...room(model.id) })),
            };
          }),
        efforts: EFFORTS,
        automatic: automatic(agentId),
        default: from,
        ...(thread ? { thread } : {}),
      };
    },
  };
}
