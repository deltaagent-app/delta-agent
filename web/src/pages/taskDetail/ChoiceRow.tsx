import type { ReactNode } from "react";
import type { TaskChoice } from "../../lib/api";
import { formatDateTime, formatList, formatPercent } from "../../lib/format";
import { choiceRoom, choiceWindow } from "../../lib/taskChoice";
import { t } from "../../i18n";

/** "Opus 5.6, high": the model and effort Delta Agent chose. */
export function chosenModel(choice: TaskChoice): string {
  return t("taskDetail.choice.model", {
    model: choice.model_label || choice.agent_model,
    hasEffort: choice.agent_effort ? "yes" : "no",
    effort: choice.agent_effort,
  });
}

/** "Opus 5.6, high: hard task, 62% of the weekly limit left". */
function choiceSentence(choice: TaskChoice): string {
  const { limit } = choice;
  return t("taskDetail.choice.sentence", {
    chosen: chosenModel(choice),
    difficulty: choice.difficulty,
    room: choiceRoom(choice),
    percent: limit ? formatPercent(Math.floor(limit.percent_left)) : "",
    limit: limit ? t("taskDetail.choice.limit", { window: choiceWindow(limit), label: limit.label }) : "",
    count: choice.open_tasks,
  });
}

/** Why the task runs on this model: the choice, the reason given for it, and what was asked for by name. */
export function ChoiceRow({ choice }: { choice: TaskChoice }): ReactNode {
  const named = choice.named.map((part) => t("taskDetail.choice.namedPart", { part }));
  return (
    <div className="meta-row meta-row--text">
      <span className="meta-row__label">{t("taskDetail.choice.label")}</span>
      <div className="meta-row__lines" title={t("taskDetail.choice.at", { time: formatDateTime(choice.chosen_at) })}>
        <p>{choiceSentence(choice)}</p>
        <p className="meta-row__note">{t("taskDetail.choice.reason", { reason: choice.reason })}</p>
        {named.length ? (
          <p className="meta-row__note">{t("taskDetail.choice.named", { parts: formatList(named) })}</p>
        ) : null}
      </div>
    </div>
  );
}
