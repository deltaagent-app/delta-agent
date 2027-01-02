import { useEffect, useRef, useState, type ReactNode } from "react";
import { Button } from "@astryxdesign/core/Button";
import {
  errorMessage,
  listClaudeAccounts,
  listProfiles,
  type AgentProfile,
  type ClaudeAccount,
} from "../lib/api";
import { t, tRich } from "../i18n";
import { useApi } from "../hooks/useApi";
import { formatDateTime } from "../lib/format";
import { agentSetupHref, keptFromAgent } from "../lib/namedAgents";
import { useProject } from "../lib/project";
import { Link, useLocation } from "../lib/router";
import { useViewer, canOperate } from "../lib/viewer";
import { AgentBadge } from "../components/AgentBadge";
import { agentModelSummary } from "../components/AgentModelFields";
import { claudeAccountDefaultStatus, claudeAccountLabel } from "../components/ClaudeAccountField";
import { EmptyState } from "../components/EmptyState";
import { Icon } from "../components/Icon";
import { KeptFact, KeptFacts } from "../components/KeptSettings";
import { PageTitle } from "../components/PageHelp";
import { PermissionModeName, useProjectSandboxed } from "../components/PermissionModeField";
import { ProfileAvatar } from "../components/ProfileAvatar";
import { SkeletonRows } from "../components/Skeleton";

/**
 * The named agents Work had, to read: nothing can use, change or restore one.
 * Their instructions are here to copy into an agent in Agent mode.
 */
export function ArchivedAgents(): ReactNode {
  const { project } = useProject();
  const operates = canOperate(useViewer().role);
  const { hash } = useLocation();
  const api = useApi((signal) => listProfiles(true, undefined, signal), [project?.id]);
  const accounts = useApi((signal) => listClaudeAccounts(signal), []);
  const agents = api.data?.profiles ?? [];
  let linked = hash.slice(1);
  try {
    linked = decodeURIComponent(linked);
  } catch {
    // Keep the raw fragment if it is not valid percent-encoding.
  }

  return (
    <section className="page page--archived-agents">
      <Link to="/settings" className="agent-back">
        <Icon name="arrow-left" size={13} />
        {t("nav.settings")}
      </Link>
      <header className="page__header">
        <div>
          <PageTitle topic="archived-agent">{t("nav.archivedAgents")}</PageTitle>
          <p className="page__subtitle">{t("archivedAgents.lede")}</p>
        </div>
        {project ? (
          <Button
            label={operates ? t("archivedAgents.setUp") : t("archivedAgents.openAgentMode")}
            size="sm"
            variant="primary"
            href={operates ? agentSetupHref(project.id) : "/agent"}
          />
        ) : null}
      </header>
      {api.loading && !api.data ? (
        <SkeletonRows rows={4} height={56} />
      ) : api.error && !api.data ? (
        <EmptyState
          title={t("archivedAgents.error")}
          body={errorMessage(api.error)}
          action={<Button label={t("common.tryAgain")} size="sm" onClick={api.refresh} />}
        />
      ) : agents.length ? (
        <ul className="archived-agents">
          {agents.map((agent) => (
            <ArchivedAgent
              key={agent.id}
              agent={agent}
              accounts={accounts.data?.accounts}
              linked={linked === agent.id}
              startOpen={agents.length === 1}
            />
          ))}
        </ul>
      ) : (
        <EmptyState title={t("archivedAgents.empty")} body={t("archivedAgents.empty.body")} />
      )}
    </section>
  );
}

function ArchivedAgent({
  agent,
  accounts,
  linked,
  startOpen,
}: {
  agent: AgentProfile;
  accounts: ClaudeAccount[] | undefined;
  /** The page was opened at this agent. */
  linked: boolean;
  startOpen: boolean;
}): ReactNode {
  const [open, setOpen] = useState(startOpen || linked);
  const summary = useRef<HTMLElement>(null);
  const sandboxed = useProjectSandboxed();
  useEffect(() => {
    if (!linked) return;
    setOpen(true);
    summary.current?.scrollIntoView({ block: "start" });
    summary.current?.focus({ preventScroll: true });
  }, [linked]);
  const model = agentModelSummary(agent.agent_model, agent.agent_effort);
  const account = claudeAccountDefaultStatus(agent.agent_account, accounts);
  return (
    <li className="panel archived-agent" id={agent.id}>
      <details open={open} onToggle={(event) => setOpen(event.currentTarget.open)}>
        <summary ref={summary} className="archived-agent__head">
          <Icon name="chevron-right" size={13} className="archived-agent__chevron" />
          <ProfileAvatar emoji={agent.emoji} accent={agent.accent} name={agent.name} size="md" />
          <span className="archived-agent__id">
            <span className="archived-agent__name">{agent.name}</span>
            {agent.role ? <span className="archived-agent__role">{agent.role}</span> : null}
          </span>
        </summary>
        {/* Its names are read only when somebody opens it. */}
        {open ? (
          <div className="archived-agent__body">
            <dl className="kept-facts">
              <KeptFacts kept={{ ...keptFromAgent(agent), role: undefined }} />
              <KeptFact label={t("archivedAgents.platform")}>
                {agent.agent_kind ? <AgentBadge kind={agent.agent_kind} /> : null}
              </KeptFact>
              <KeptFact label={t("archivedAgents.model")}>{model}</KeptFact>
              <KeptFact label={t("archivedAgents.account")}>
                {account.state === "inherit" ? null : claudeAccountLabel(account)}
              </KeptFact>
              <KeptFact label={t("archivedAgents.checkout")}>
                {agent.worktree ? t("archivedAgents.checkout.worktree") : t("archivedAgents.checkout.folder")}
              </KeptFact>
              <KeptFact label={t("archivedAgents.permissions")}>
                {agent.permission_mode ? <PermissionModeName mode={agent.permission_mode} sandboxed={sandboxed} /> : null}
              </KeptFact>
              <KeptFact label={t("archivedAgents.created")}>{formatDateTime(agent.created_at)}</KeptFact>
            </dl>
            <p className="archived-agent__links">
              {tRich("archivedAgents.links", {
                tasks: (chunks) => <Link to={`/tasks?profile=${encodeURIComponent(agent.id)}`}>{chunks}</Link>,
                memories: (chunks) => <Link to="/library?tab=memories&scope=profile">{chunks}</Link>,
                hasMemories: agent.memory_ids.length ? "yes" : "no",
              })}
            </p>
          </div>
        ) : null}
      </details>
    </li>
  );
}
