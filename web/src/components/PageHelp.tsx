import type { ReactNode } from "react";
import { IconButton } from "@astryxdesign/core/IconButton";
import { glossaryEntry, helpName } from "../lib/glossary";
import { useHelp } from "../lib/help";
import { t } from "../i18n";
import { Icon } from "./Icon";

/**
 * The help button beside a page's title: opens Help at the page's glossary
 * entry, with the definition of every term it names underneath.
 */
export function PageHelp({ topic, className }: { topic: string; className?: string }): ReactNode {
  const showHelp = useHelp();
  const entry = glossaryEntry(topic);
  if (!entry) return null;
  // The glossary names the entry: a translation as it says, English by its
  // own rule (helpName).
  const name = helpName(entry);
  return (
    <IconButton
      label={"page" in name ? t("pageHelp.page.label", name) : t("pageHelp.term.label", name)}
      tooltip={"page" in name ? t("pageHelp.page.tooltip", name) : t("pageHelp.term.tooltip", name)}
      icon={<Icon name="help" size={15} />}
      variant="ghost"
      size="sm"
      className={`page-help ${className ?? ""}`.trim()}
      data-tour="help"
      onClick={() => showHelp(topic, "glossary")}
    />
  );
}

/**
 * A page's h1 with its help button. The button sits beside the heading, not
 * in it, so the heading's accessible name stays the title.
 */
export function PageTitle({
  topic,
  className,
  children,
}: {
  topic: string;
  className?: string;
  children: ReactNode;
}): ReactNode {
  return (
    <div className="page__title-row">
      <h1 className={`page__title ${className ?? ""}`.trim()}>{children}</h1>
      <PageHelp topic={topic} />
    </div>
  );
}
