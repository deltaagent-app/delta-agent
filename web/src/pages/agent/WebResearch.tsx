import { useCallback, useMemo, useRef, useState, type ReactNode } from "react";
import { Button } from "@astryxdesign/core/Button";
import { usePhone } from "../../hooks/usePhone";
import { Icon } from "../../components/Icon";
import { toast } from "../../hooks/useToasts";
import { t } from "../../i18n";
import { errorMessage, updateThread, type AgentThread, type ResearchPage, type TurnResearch } from "../../lib/api";
import { pageHost } from "../../lib/agentChat";
import { formatList } from "../../lib/format";

/* Web research: a private thread's switch that lets its turns search and
   read the public web. The server searches and reads; this is the
   switch, the sign that it is on and what a turn did with it. */

/** What the composer shows for web research, and how a send waits for it. */
export interface WebResearchSlots {
  /** The sign that it is on, with a way to turn it off, for the drawer. */
  drawer?: ReactNode;
  /** The switch, for the composer's footer. */
  button: ReactNode;
  /**
   * Resolves once a change still on the wire is saved, false when it was
   * not: a message sent right after the switch must not go out under the
   * other setting.
   */
  settled: () => Promise<boolean>;
}

/** The switch by the composer. A new chat keeps the choice until its thread exists. */
export function useWebResearch({
  threadId,
  on,
  onPending,
  onSaved,
  disabled,
}: {
  threadId?: string;
  on: boolean;
  onPending: (on: boolean) => void;
  onSaved: (thread: AgentThread) => void;
  disabled?: boolean;
}): WebResearchSlots {
  const [busy, setBusy] = useState(false);
  const saving = useRef<Promise<boolean>>(Promise.resolve(true));
  const settled = useCallback(() => saving.current, []);
  const set = (next: boolean) => {
    if (!threadId) {
      onPending(next);
      return;
    }
    setBusy(true);
    saving.current = updateThread(threadId, { research: next }).then(
      (thread) => {
        onSaved(thread);
        return true;
      },
      (error) => {
        toast.error(errorMessage(error));
        return false;
      },
    ).finally(() => {
      setBusy(false);
      saving.current = Promise.resolve(true);
    });
  };
  const phone = usePhone();
  const button = (
    <Button
      className="agent-research__switch"
      label={t("webResearch.label")}
      tooltip={on ? t("webResearch.turnOff") : t("webResearch.turnOn")}
      aria-pressed={on}
      size="sm"
      variant="ghost"
      icon={<Icon name="globe" size={13} />}
      isIconOnly={phone}
      isDisabled={disabled || busy}
      onClick={() => set(!on)}
    />
  );
  const drawer = on ? (
    <div className="agent-worksources" role="group" aria-label={t("webResearch.label")}>
      <span className="tag-chip agent-worksources__chip" data-access="ok">
        <Icon name="globe" size={12} />
        <span className="agent-worksources__name">{t("webResearch.on")}</span>
        <button
          type="button"
          className="agent-worksources__remove"
          aria-label={t("webResearch.turnOff")}
          title={t("webResearch.turnOff")}
          disabled={disabled || busy}
          onClick={() => set(false)}
        >
          <Icon name="close" size={11} />
        </button>
      </span>
      <p className="agent-worksources__hint agent-research__hint">{t("webResearch.hint")}</p>
    </div>
  ) : undefined;
  return { button, drawer, settled };
}

/** What a pending turn's research is doing, in place of "Thinking…". */
export function researchProgress(research: TurnResearch | undefined): string {
  if (research?.phase === "searching") {
    const query = research.queries?.at(-1);
    return query ? t("webResearch.searchingFor", { query }) : t("webResearch.searching");
  }
  if (research?.phase === "reading") return t("webResearch.reading", { count: research.pages?.length ?? 0 });
  return t("agentChat.thinking");
}

function pageReason(page: ResearchPage): string {
  switch (page.reason) {
    case "private_address":
      return t("webResearch.reason.private");
    case "unsupported_url":
      return t("webResearch.reason.url");
    case "timeout":
      return t("webResearch.reason.timeout");
    case "http_status":
      return t("webResearch.reason.status", { status: String(page.status ?? 0) });
    case "unsupported_type":
      return t("webResearch.reason.type");
    case "too_many_redirects":
      return t("webResearch.reason.redirects");
    case "no_text":
      return t("webResearch.reason.empty");
    default:
      return t("webResearch.reason.unreachable");
  }
}

/** Under a reply: what its web research searched for and read, and what it could not. */
export function ResearchNote({ research }: { research?: TurnResearch }): ReactNode {
  const pages = useMemo(() => research?.pages ?? [], [research]);
  const hosts = useMemo(
    () => [...new Set(pages.filter((page) => page.state === "read").map((page) => pageHost(page.url)))],
    [pages],
  );
  if (!research) return null;
  const read = pages.filter((page) => page.state === "read");
  const queries = research.queries ?? [];
  const flags: string[] = [];
  if (queries.length) {
    flags.push(t("webResearch.used.queries", { queries: formatList(queries.map((query) => `“${query}”`), { type: "conjunction" }) }));
  }
  if (research.problem === "search_timeout") flags.push(t("webResearch.problem.timeout"));
  else if (research.problem === "search_unavailable") flags.push(t("webResearch.problem.unavailable"));
  else if (research.problem) flags.push(t("webResearch.problem.failed"));
  for (const page of pages) {
    const host = pageHost(page.url);
    if (page.state === "refused") flags.push(t("webResearch.used.refused", { host, reason: pageReason(page) }));
    else if (page.state === "failed") flags.push(t("webResearch.used.failed", { host, reason: pageReason(page) }));
    else if (page.truncated) flags.push(t("webResearch.used.truncated", { host }));
  }
  const idle = !queries.length && !pages.length && !research.problem;
  return (
    <section className="agent-worksources-used" aria-label={t("webResearch.label")}>
      <p className="agent-worksources-used__line">
        <Icon name="globe" size={12} />
        <span>
          {idle
            ? t("webResearch.used.notNeeded")
            : read.length
              ? t("webResearch.used.read", { count: read.length, hosts: formatList(hosts, { type: "conjunction" }) })
              : t("webResearch.used.none")}
        </span>
      </p>
      {flags.length ? (
        <ul className="agent-worksources-used__flags">
          {flags.map((flag, index) => (
            <li key={`${index}:${flag}`}>{flag}</li>
          ))}
        </ul>
      ) : null}
    </section>
  );
}
