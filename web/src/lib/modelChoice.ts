/**
 * A stored model choice (agent_model) is a model id, an alias the agent's CLI
 * understands, or a family whose newest version is wanted. A family is written
 * <family>,newest behind its models' provider prefix ("claude-opus,newest",
 * "opencode-go/glm,newest"); no model id holds a comma. The server's
 * internal/modelcatalog reads and names it the same way, and its
 * testdata/labels.json holds both to it (scripts/modelChoice.test.mjs).
 */
export interface FamilyChoice {
  /** The provider prefix ("opencode-go"); "" for the platform's own models. */
  provider: string;
  /** The family's key ("claude-opus"). */
  family: string;
  /** The family's name ("Opus"). */
  label: string;
}

const NEWEST = ",newest";
const KEY_RE = /^[a-z][a-z0-9]*(?:-[a-z0-9]+)*$/;

/** Spellings a family's key does not show. */
const BRAND_WORDS: Record<string, string> = {
  deepseek: "DeepSeek",
  glm: "GLM",
  gpt: "GPT",
  longcat: "LongCat",
  mimo: "MiMo",
  minimax: "MiniMax",
};

function familyLabel(family: string): string {
  return family
    .replace(/^claude-/, "")
    .split("-")
    .map((word) => BRAND_WORDS[word] ?? word.charAt(0).toUpperCase() + word.slice(1))
    .join(" ");
}

/** The family a stored choice names, or null for a model id or an alias. */
export function parseFamilyChoice(value: string | undefined): FamilyChoice | null {
  const choice = value?.trim() ?? "";
  if (choice.length > 160 || !choice.endsWith(NEWEST)) return null;
  const key = choice.slice(0, -NEWEST.length);
  const slash = key.indexOf("/");
  const provider = slash < 0 ? "" : key.slice(0, slash);
  const family = key.slice(slash + 1);
  if ((slash >= 0 && !KEY_RE.test(provider)) || !KEY_RE.test(family)) return null;
  return { provider, family, label: familyLabel(family) };
}
