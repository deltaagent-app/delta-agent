import type { ReactNode } from "react";
import { Icon } from "../../components/Icon";
import { ExceptionFacts } from "../../components/SandboxMoveDialog";
import { sandboxAnswerText } from "../../components/SandboxQuestions";
import { PermissionModeName } from "../../components/PermissionModeField";
import { t } from "../../i18n";
import type { SandboxException, SandboxQuestion, SandboxRecipe, SandboxRule } from "../../lib/api";
import { agentLabel, formatList, formatNumber } from "../../lib/format";
import { askedSubject } from "../../lib/sandboxAsk";
import { sandboxLevelText } from "../../lib/sandbox";

/*
 * What a run's sandbox recipe says, in words. A rule shows what holds for this
 * run; one the sandbox does not enforce yet also says what the mode asks for,
 * marked as not enforced, so nothing reads as a limit that is not there. A
 * word of a newer server is shown as it is.
 */

function commitsText(rule: string): string {
  switch (rule) {
    case "none": return t("sandbox.commits.none");
    case "own_branch": return t("sandbox.commits.ownBranch");
    case "any_branch": return t("sandbox.commits.anyBranch");
  }
  return rule;
}

function pushText(rule: string): string {
  switch (rule) {
    case "none": return t("sandbox.push.none");
    case "ask": return t("sandbox.push.ask");
    case "own_branch": return t("sandbox.push.ownBranch");
    case "agent": return t("sandbox.push.agent");
  }
  return rule;
}

function otherHostsText(rule: string): string {
  switch (rule) {
    case "refuse": return t("sandbox.otherHosts.refuse");
    case "ask": return t("sandbox.otherHosts.ask");
    case "public": return t("sandbox.otherHosts.public");
    case "any": return t("sandbox.otherHosts.any");
  }
  return rule;
}

function webSearchText(rule: string): string {
  switch (rule) {
    case "none": return t("sandbox.webSearch.none");
    case "provider": return t("sandbox.webSearch.provider");
  }
  return rule;
}

function secretsText(rule: string): string {
  switch (rule) {
    case "none": return t("sandbox.secrets.none");
    case "ask": return t("sandbox.secrets.ask");
    case "refuse": return t("sandbox.secrets.refuse");
  }
  return rule;
}

function toolsText(rule: string): string {
  switch (rule) {
    case "read": return t("sandbox.tools.read");
    case "allowed_ask": return t("sandbox.tools.allowedAsk");
    case "allowed": return t("sandbox.tools.allowed");
    case "all_but_ask": return t("sandbox.tools.allButAsk");
    case "agent": return t("sandbox.tools.agent");
  }
  return rule;
}

function apiText(rule: string): string {
  switch (rule) {
    case "read": return t("sandbox.api.read");
    case "task": return t("sandbox.api.task");
  }
  return rule;
}

/** A value with where it comes from, which older runs do not say. */
function withLevel(value: string, level: string | undefined): string {
  return level ? t("sandbox.from.value", { value, from: sandboxLevelText(level) }) : value;
}

function limitLines({ limits, from }: SandboxRecipe): string[] {
  const lines = [
    ...(limits.cpus ? [withLevel(t("sandbox.limits.cpus", { cpus: limits.cpus }), from?.cpus)] : []),
    ...(limits.memory_max ? [withLevel(t("sandbox.limits.memory", { memory: limits.memory_max }), from?.memory)] : []),
  ];
  return lines.length ? lines : [t("sandbox.limits.none")];
}

function credentialsText(recipe: SandboxRecipe): string {
  return formatList(
    recipe.credentials.map(({ kind, name }) => {
      switch (kind) {
        case "sign_in": return t("sandbox.credentials.signIn", { agent: agentLabel(name ?? "") });
        case "run_token": return t("sandbox.credentials.runToken");
        case "connection": return t("sandbox.credentials.connection", { name: name ?? "" });
        case "service": return t("sandbox.credentials.service", { name: name ?? "" });
      }
      return name || kind;
    }),
  );
}

function Row({ label, children }: { label: string; children: ReactNode }): ReactNode {
  return (
    <div className="meta-row meta-row--text">
      <dt className="meta-row__label">{label}</dt>
      <dd className="meta-row__lines">{children}</dd>
    </div>
  );
}

function RuleRow({ label, rule, text }: {
  label: string;
  rule: SandboxRule;
  text: (rule: string) => string;
}): ReactNode {
  return (
    <Row label={label}>
      <p>{text(rule.now)}</p>
      {rule.want !== rule.now ? (
        <p className="meta-row__note">{t("sandbox.notEnforced", { rule: text(rule.want) })}</p>
      ) : null}
    </Row>
  );
}

/** That an admin lets the task work outside the sandbox, and why. */
export function OutsideSandboxPanel({ exception }: { exception?: SandboxException }): ReactNode {
  return (
    <section className="rail-panel">
      <h2 className="rail-panel__title">{t("sandboxMove.state.outside")}</h2>
      <p className="rail-panel__empty">{t("sandboxMove.outside.task")}</p>
      {exception ? <p className="sandbox-outside"><ExceptionFacts exception={exception} /></p> : null}
    </section>
  );
}

/** The sandbox recipe the task's run started from, and what a person was asked since. */
export function SandboxPanel({ recipe, questions }: { recipe: SandboxRecipe; questions?: SandboxQuestion[] }): ReactNode {
  // A recipe the server could not read back.
  if (!recipe.version) {
    return (
      <section className="rail-panel">
        <h2 className="rail-panel__title">{t("sandbox.title")}</h2>
        <p className="rail-panel__empty">{t("sandbox.unreadable")}</p>
      </section>
    );
  }
  const access = (part: string) => recipe.mounts.find((mount) => mount.part === part)?.access;
  const shared = recipe.mounts.filter((mount) => mount.shared).map((mount) => mount.part);
  // A run from before agents had homes of their own shared it with all tasks.
  const agentHome = recipe.mounts.some((mount) => mount.part === "home" && mount.shared === "agent");
  const direct = recipe.network === "direct";
  const waiting = [
    ...(direct ? [] : [recipe.hosts.other]), recipe.commits, recipe.push, recipe.ask_secrets, recipe.tools, recipe.api,
  ].filter((rule) => rule.want !== rule.now).length;
  return (
    <section className="rail-panel">
      <h2 className="rail-panel__title">{t("sandbox.title")}</h2>
      <p className="rail-panel__empty">
        {t("sandbox.intro")} {waiting ? t("sandbox.waiting", { count: waiting }) : null}
      </p>
      <dl className="meta-list sandbox-rules">
        <Row label={t("sandbox.mode.label")}>
          <p><PermissionModeName mode={recipe.mode} sandboxed /></p>
          {recipe.task_mode ? <p className="meta-row__note">{t("sandbox.mode.follows")}</p> : null}
        </Row>
        <Row label={t("sandbox.workspace.label")}>
          <p>
            {access("workspace") === "write"
              ? t("sandbox.workspace.write")
              : access("artifacts") === "write"
                ? t("sandbox.workspace.readArtifacts")
                : t("sandbox.workspace.read")}
          </p>
        </Row>
        {direct ? (
          <Row label={t("sandbox.otherHosts.label")}>
            <p>{t("sandbox.otherHosts.direct")}</p>
            <p className="meta-row__note">{t("sandbox.otherHosts.directNote")}</p>
          </Row>
        ) : (
          <RuleRow
            label={t("sandbox.otherHosts.label")}
            rule={recipe.hosts.other}
            text={otherHostsText}
          />
        )}
        {recipe.web_search ? (
          // The one rule a setting of the agent's own program holds: what it
          // asks for is what the start asked of the agent.
          <Row label={t("sandbox.webSearch.label")}>
            <p>{webSearchText(recipe.web_search.want)}</p>
            {recipe.web_search.now === "agent" ? (
              <p className="meta-row__note">{t("sandbox.webSearch.agentNote")}</p>
            ) : null}
          </Row>
        ) : null}
        <RuleRow label={t("sandbox.commits.label")} rule={recipe.commits} text={commitsText} />
        <RuleRow label={t("sandbox.push.label")} rule={recipe.push} text={pushText} />
        <RuleRow label={t("sandbox.secrets.label")} rule={recipe.ask_secrets} text={secretsText} />
        <RuleRow label={t("sandbox.tools.label")} rule={recipe.tools} text={toolsText} />
        <RuleRow label={t("sandbox.api.label")} rule={recipe.api} text={apiText} />
        {questions?.length ? (
          <Row label={t("sandbox.asked.label")}>
            {questions.map((question) => (
              <p key={question.id}>
                <bdi className="mono">
                  {askedSubject(question)}
                </bdi>{" "}
                <span className="meta-row__note">{sandboxAnswerText(question)}</span>
              </p>
            ))}
          </Row>
        ) : null}
        <Row label={t("sandbox.limits.label")}>
          {limitLines(recipe).map((line) => <p key={line}>{line}</p>)}
        </Row>
      </dl>
      <details className="rail-ids">
        <summary className="rail-ids__summary">
          <Icon name="chevron-right" size={12} className="rail-ids__chevron" />
          {t("sandbox.more.title")}
          <span className="rail-ids__hint">
            {t("sandbox.more.hint", { hosts: formatNumber(recipe.hosts.model.length + recipe.hosts.list.length) })}
          </span>
        </summary>
        <dl className="meta-list sandbox-rules">
          <Row label={t("sandbox.hosts.model")}>
            <p className="mono">{recipe.hosts.model.join(", ") || t("sandbox.hosts.none")}</p>
            {recipe.hosts.own_model?.length ? (
              <p className="meta-row__note">
                {t("sandbox.hosts.ownModel", { hosts: recipe.hosts.own_model.join(", ") })}
              </p>
            ) : null}
          </Row>
          <Row label={t("sandbox.hosts.list")}>
            {recipe.hosts.list.length ? (
              recipe.hosts.list.map((host) => (
                <p key={host}>
                  <span className="mono">{host}</span>
                  {recipe.from?.hosts?.[host] ? (
                    <span className="meta-row__note"> {sandboxLevelText(recipe.from.hosts[host])}</span>
                  ) : null}
                </p>
              ))
            ) : (
              <p>{t("sandbox.hosts.none")}</p>
            )}
            {direct ? <p className="meta-row__note">{t("sandbox.hosts.directNote")}</p> : null}
          </Row>
          <Row label={t("sandbox.credentials.label")}><p>{credentialsText(recipe)}</p></Row>
          {access("personal") ? (
            <Row label={t("sandbox.personal.label")}><p>{t("sandbox.personal.read")}</p></Row>
          ) : null}
          {shared.length ? (
            <Row label={t("sandbox.shared.label")}>
              {shared.includes("git") ? <p>{t("sandbox.shared.git")}</p> : null}
              {shared.includes("home") ? <p>{t(agentHome ? "sandbox.shared.agentHome" : "sandbox.shared.home")}</p> : null}
              {shared.includes("sign_in") ? <p>{t("sandbox.shared.signIn")}</p> : null}
            </Row>
          ) : null}
        </dl>
      </details>
    </section>
  );
}
