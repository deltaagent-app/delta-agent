import { lazy, useCallback, useEffect, useRef, useState, type ReactNode, type Ref } from "react";
import { Button } from "@astryxdesign/core/Button";
import { PlainButton, TextInput } from "../lib/astryx";
import {
  PAGES_GROUP,
  glossaryEntry,
  glossaryFile,
  glossaryGroups,
  relatedEntries,
  searchGlossary,
  type GlossaryEntry,
} from "../lib/glossary";
import type { HelpTab } from "../lib/help";
import { useReportProblem } from "../lib/reportProblem";
import { t, tRich } from "../i18n";
import { Dialog } from "./Dialog";
import { Icon } from "./Icon";
import { LazyContent } from "./LazyContent";
import { PanelTabs, Tab } from "./PanelTabs";
import { ShortcutsSheet } from "./ShortcutsSheet";

// The Markdown renderer (react-markdown, remark, highlight.js) is heavy and
// only Help needs it when its glossary tab shows; keep it out of the entry
// graph until then.
const Markdown = lazy(() => import("./Markdown").then(({ Markdown }) => ({ default: Markdown })));

/**
 * Help: what every term means (docs/glossary.md, or its translation) and
 * the keyboard shortcuts.
 * It opens at a glossary entry when a page asked, with the definitions of
 * every term that entry links to underneath, so a page's concepts are one
 * click from its title. A link inside a definition moves to that entry, and
 * Back walks the way you came.
 */
export function HelpPanel({
  open,
  request,
  tab: initialTab,
  topic: initialTopic,
  onClose,
}: {
  open: boolean;
  /** Changes on every open, so a second open starts where it was asked to. */
  request: number;
  tab: HelpTab;
  topic: string | null;
  onClose: () => void;
}): ReactNode {
  const [tab, setTab] = useState<HelpTab>(initialTab);
  const [topic, setTopic] = useState<string | null>(initialTopic);
  const [history, setHistory] = useState<(string | null)[]>([]);
  const [query, setQuery] = useState("");
  const headingRef = useRef<HTMLHeadingElement | null>(null);
  const topRef = useRef<HTMLDivElement | null>(null);
  // Focus moves to the entry a link opened, not to one Help opened at.
  const moved = useRef(false);

  useEffect(() => {
    if (!open) return;
    setTab(initialTab);
    setTopic(glossaryEntry(initialTopic) ? initialTopic : null);
    setHistory([]);
    setQuery("");
    moved.current = false;
    // Every open is a fresh request (`request`), even when the props match
    // the last one; the initial props are read only then.
  }, [open, request]);

  const go = useCallback(
    (id: string | null) => {
      if (id === topic) {
        // Already open (perhaps under a search): show it again, no new step
        // for Back.
        setQuery("");
        window.requestAnimationFrame(() => {
          topRef.current?.scrollIntoView({ block: "start" });
          headingRef.current?.focus({ preventScroll: true });
        });
        return;
      }
      setHistory((current) => [...current, topic]);
      setTopic(id);
      setQuery("");
      moved.current = true;
    },
    [topic],
  );

  const back = () => {
    setTopic(history[history.length - 1] ?? null);
    setHistory(history.slice(0, -1));
    moved.current = true;
  };

  useEffect(() => {
    if (!moved.current) return;
    moved.current = false;
    topRef.current?.scrollIntoView({ block: "start" });
    headingRef.current?.focus({ preventScroll: true });
  }, [topic]);

  const renderLink = useCallback(
    (href: string | undefined, children: ReactNode): ReactNode | undefined => {
      if (!href) return undefined;
      if (href.startsWith("#")) {
        const entry = glossaryEntry(href.slice(1));
        if (!entry) return <span>{children}</span>;
        return (
          <a
            href={`#glossary-${entry.id}`}
            className="glossary-link"
            onClick={(event) => {
              event.preventDefault();
              go(entry.id);
            }}
          >
            {children}
          </a>
        );
      }
      // Documentation pages are in the repository, not served here: name
      // the page rather than link nowhere.
      if (/\.md(#|$)/.test(href) && !/^[a-z][a-z0-9+.-]*:/i.test(href)) {
        return (
          <span className="glossary-ref">
            <Icon name="book" size={12} />
            <span>{children}</span>
          </span>
        );
      }
      return undefined;
    },
    [go],
  );

  const current = glossaryEntry(topic);
  const reportProblem = useReportProblem();

  return (
    <Dialog
      open={open}
      onClose={onClose}
      title={t("helpPanel.title")}
      description={t("helpPanel.description")}
      width={760}
      purpose="info"
      className="help-dialog"
      footerNote={
        <span className="help-dialog__source">
          {tRich("helpPanel.source", { file: <span className="mono">{glossaryFile()}</span> })}
        </span>
      }
      footer={
        reportProblem ? (
          <Button
            label={t("reportProblem.open")}
            variant="ghost"
            size="sm"
            icon={<Icon name="warning" size={13} />}
            onClick={() => reportProblem()}
          />
        ) : undefined
      }
    >
      <div className="help" ref={topRef}>
        <PanelTabs
          label={t("helpPanel.tabs")}
          className="help__tabs"
          hasDivider
          value={tab}
          onChange={(value) => setTab(value === "shortcuts" ? "shortcuts" : "glossary")}
        >
          <Tab value="glossary" id="help-tab-glossary" panelId="help-panel" label={t("helpPanel.tab.glossary")} />
          <Tab
            value="shortcuts"
            id="help-tab-shortcuts"
            panelId="help-panel"
            label={t("helpPanel.tab.shortcuts")}
          />
        </PanelTabs>

        <div id="help-panel" role="tabpanel" aria-labelledby={`help-tab-${tab}`} className="help__panel">
          {tab === "shortcuts" ? (
            <ShortcutsSheet />
          ) : (
            <>
              <div className="help__bar">
                <TextInput
                  label={t("helpPanel.search.label")}
                  isLabelHidden
                  containerClassName="filter-search help__search"
                  startIcon={<Icon name="search" size={14} />}
                  hasClear
                  value={query}
                  onChange={(value) => setQuery(value)}
                  placeholder={t("helpPanel.search.placeholder")}
                />
                {current || query ? (
                  <div className="help__nav">
                    {history.length && !query ? (
                      <Button
                        label={t("common.back")}
                        variant="ghost"
                        icon={<Icon name="arrow-left" size={13} />}
                        onClick={back}
                      />
                    ) : null}
                    <Button
                      label={t("helpPanel.allTerms")}
                      variant="ghost"
                      onClick={() => (query ? setQuery("") : go(null))}
                    />
                  </div>
                ) : null}
              </div>

              <LazyContent pending={<p role="status" className="glossary__none">{t("helpPanel.loading")}</p>}>
                {query.trim() ? (
                  <SearchResults query={query} renderLink={renderLink} onOpen={go} />
                ) : current ? (
                  <Topic entry={current} headingRef={headingRef} renderLink={renderLink} onOpen={go} />
                ) : (
                  <Browse headingRef={headingRef} renderLink={renderLink} onOpen={go} />
                )}
              </LazyContent>
            </>
          )}
        </div>
      </div>
    </Dialog>
  );
}

type LinkRenderer = (href: string | undefined, children: ReactNode) => ReactNode | undefined;

function Entry({
  entry,
  renderLink,
  onOpen,
  lead = false,
  headingRef,
}: {
  entry: GlossaryEntry;
  renderLink: LinkRenderer;
  onOpen?: (id: string) => void;
  /** The entry Help opened at: a larger heading that takes focus. */
  lead?: boolean;
  headingRef?: Ref<HTMLHeadingElement>;
}): ReactNode {
  const Heading = lead ? "h3" : "h4";
  return (
    <article className="glossary-entry" data-lead={lead} aria-labelledby={`glossary-${entry.id}`}>
      <Heading
        className="glossary-entry__term"
        id={`glossary-${entry.id}`}
        ref={headingRef}
        tabIndex={lead ? -1 : undefined}
      >
        {onOpen && !lead ? (
          <PlainButton
            className="glossary-entry__open"
            label={entry.term}
            tooltip={t("helpPanel.entry.open", { term: entry.term })}
            onClick={() => onOpen(entry.id)}
          >
            {entry.term}
          </PlainButton>
        ) : (
          entry.term
        )}
        {entry.groupId === PAGES_GROUP ? <span className="glossary-entry__kind">{t("helpPanel.entry.page")}</span> : null}
      </Heading>
      <Markdown content={entry.body} className="glossary-entry__body" renderLink={renderLink} />
    </article>
  );
}

function Topic({
  entry,
  headingRef,
  renderLink,
  onOpen,
}: {
  entry: GlossaryEntry;
  headingRef: Ref<HTMLHeadingElement>;
  renderLink: LinkRenderer;
  onOpen: (id: string) => void;
}): ReactNode {
  const related = relatedEntries(entry);
  return (
    <div className="glossary">
      <Entry entry={entry} lead headingRef={headingRef} renderLink={renderLink} />
      {related.length ? (
        <section className="glossary__group" aria-labelledby="glossary-related">
          <h3 className="glossary__group-title" id="glossary-related">
            {entry.groupId === PAGES_GROUP ? t("helpPanel.related.page") : t("helpPanel.related.term")}
          </h3>
          {related.map((item) => (
            <Entry key={item.id} entry={item} renderLink={renderLink} onOpen={onOpen} />
          ))}
        </section>
      ) : null}
    </div>
  );
}

function Browse({
  headingRef,
  renderLink,
  onOpen,
}: {
  headingRef: Ref<HTMLHeadingElement>;
  renderLink: LinkRenderer;
  onOpen: (id: string) => void;
}): ReactNode {
  // Concepts first: the pages explain themselves from their own help button.
  const all = glossaryGroups();
  const groups = [
    ...all.filter((group) => group.id !== PAGES_GROUP),
    ...all.filter((group) => group.id === PAGES_GROUP),
  ];
  return (
    <div className="glossary">
      <h3 className="sr-only" ref={headingRef} tabIndex={-1}>
        {t("helpPanel.allTerms")}
      </h3>
      <nav className="glossary__index" aria-label={t("helpPanel.groups")}>
        {groups.map((group) => (
          <a
            key={group.id}
            href={`#glossary-group-${group.id}`}
            className="glossary__index-link"
            onClick={(event) => {
              event.preventDefault();
              document
                .getElementById(`glossary-group-${group.id}`)
                ?.scrollIntoView({ block: "start", behavior: "smooth" });
            }}
          >
            {group.title}
          </a>
        ))}
      </nav>
      {groups.map((group) => (
        <section
          key={group.id}
          className="glossary__group"
          aria-labelledby={`glossary-group-${group.id}`}
        >
          <h3 className="glossary__group-title" id={`glossary-group-${group.id}`}>
            {group.title}
          </h3>
          {group.entries.map((entry) => (
            <Entry key={entry.id} entry={entry} renderLink={renderLink} onOpen={onOpen} />
          ))}
        </section>
      ))}
    </div>
  );
}

function SearchResults({
  query,
  renderLink,
  onOpen,
}: {
  query: string;
  renderLink: LinkRenderer;
  onOpen: (id: string) => void;
}): ReactNode {
  const results = searchGlossary(query);
  return (
    <div className="glossary" role="region" aria-label={t("helpPanel.results")} aria-live="polite">
      {results.length ? (
        results.map((entry) => (
          <Entry key={entry.id} entry={entry} renderLink={renderLink} onOpen={onOpen} />
        ))
      ) : (
        <p className="glossary__none">
          {t("helpPanel.noResults", { query: query.trim() })}
        </p>
      )}
    </div>
  );
}
