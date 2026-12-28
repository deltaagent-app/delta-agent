/*
 * What the task view says about a choice Delta Agent made (Task.choice): the
 * values the sentence in en.json is built from.
 */
import type { TaskChoice, TaskChoiceLimit } from "./api";

/** Which of the plan's limits it was; "other" is named by its own label. */
export function choiceWindow(limit: TaskChoiceLimit): "session" | "weekly" | "monthly" | "other" {
  return limit.key === "session" || limit.key === "weekly" || limit.key === "monthly" ? limit.key : "other";
}

/** What the sentence says of the subscription's room. */
export function choiceRoom(
  choice: TaskChoice,
): "left" | "crowded" | "apiKey" | "extraUsage" | "full" | "unknown" {
  switch (choice.headroom) {
    case "api_key":
      return "apiKey";
    case "extra_usage":
      return "extraUsage";
    case "full":
      return "full";
    case "crowded":
      return choice.limit ? "crowded" : "unknown";
    case "room":
    case "tight":
      return choice.limit ? "left" : "unknown";
    default:
      return "unknown";
  }
}
