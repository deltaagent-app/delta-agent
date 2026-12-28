import type { ReactNode } from "react";
import { Button } from "@astryxdesign/core/Button";
import { t } from "../i18n";
import { SAMPLE_BRIEFS, sampleBriefText } from "../lib/sampleBriefs";

/**
 * The practice briefs on a sample project's dashboard: each one
 * opens the New task dialog with its brief, which starts it in a worktree of
 * its own where worktrees are on.
 */
export function SampleBriefs({
  onNewTask,
}: {
  onNewTask: (prompt?: string) => void;
}): ReactNode {
  return (
    <section className="section board__section sample-briefs" aria-labelledby="sample-briefs-title">
      <div className="section__head">
        <h2 className="section__title" id="sample-briefs-title">
          {t("sampleBriefs.title")}
        </h2>
      </div>
      <p className="sample-briefs__lede">{t("sampleBriefs.lede")}</p>
      <ul className="sample-briefs__list">
        {SAMPLE_BRIEFS.map((brief) => {
          const text = sampleBriefText(brief);
          return (
            <li key={brief.key} className="sample-briefs__item">
              <div className="sample-briefs__text">
                <p className="sample-briefs__name">{text.title}</p>
                <p className="sample-briefs__shows">{text.shows}</p>
              </div>
              <Button
                label={t("sampleBriefs.use")}
                size="sm"
                aria-label={t("sampleBriefs.useLabel", { brief: text.title })}
                onClick={() => onNewTask(text.prompt)}
              />
            </li>
          );
        })}
      </ul>
    </section>
  );
}
