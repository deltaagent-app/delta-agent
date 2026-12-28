import { Button } from "@astryxdesign/core/Button";
import { Collapsible } from "@astryxdesign/core/Collapsible";
import { IconButton } from "@astryxdesign/core/IconButton";
import { Selector } from "@astryxdesign/core/Selector";
import { Switch } from "@astryxdesign/core/Switch";
import { useId, useMemo, useRef, useState, type FormEvent, type ReactNode } from "react";
import {
  agentSupportsModel,
  errorMessage,
  getAgentModels,
  getLimits,
  getModelPreferences,
  listThreadAgents,
  setModelPreferences,
  type AgentInfo,
  type AgentModels,
  type ModelPreferences,
  type ModelPreferencesView,
  type PreferenceScope,
  type PreferenceSubscription,
  type ProviderLimits,
} from "../lib/api";
import { agentAccountLabel, agentAccountRefLabel } from "../lib/agentAccounts";
import { TextInput } from "../lib/astryx";
import { agentLabel, formatList, formatPercent, formatRelative } from "../lib/format";
import { parseFamilyChoice } from "../lib/modelChoice";
import {
  blockState,
  EVERYWHERE,
  freshReading,
  MODEL_PREFERENCES_SECTION,
  modelsOf,
  moved,
  orderIn,
  parseScopeKey,
  planKey,
  scopeKey,
  settingsIn,
  toggled,
  type ModelFamily,
} from "../lib/modelPreferences";
import { useProject } from "../lib/project";
import { useServerEvents } from "../lib/serverEvents";
import { useViewer } from "../lib/viewer";
import { useApi } from "../hooks/useApi";
import { useNow } from "../hooks/useNow";
import { t } from "../i18n";
import { AgentBadge } from "./AgentBadge";
import { ErrorText } from "./ErrorText";
import { Icon } from "./Icon";
import { SkeletonRows } from "./Skeleton";
import { usageChip, UsageChip } from "./UsageLimits";

/*
 * Settings › Subscriptions and models: which subscriptions and model families
 * the signed-in person prefers, in order, and what must not be used for their
 * work. One scope at a time: all their work, a project or an agent of Agent
 * mode. A change saves at once. Nobody else's work changes with it.
 */

type Change = (patch: Partial<ModelPreferences>) => void;

const nameOf = (entry: string) => entry;

/**
 * The person's settings with their latest edits on top. One save runs at a
 * time and the next one sends the newest state, so moving a row three places
 * quickly loses nothing.
 */
function usePreferences(userId: string) {
  const api = useApi((signal) => getModelPreferences(signal), [userId], { scope: userId });
  const { refresh, setData } = api;
  const [edits, setEdits] = useState<Record<string, ModelPreferences>>({});
  const editsRef = useRef(edits);
  const saving = useRef(false);
  const [error, setError] = useState<string | null>(null);

  useServerEvents((event) => {
    if (event.type === "settings.updated" || event.type === "resync" || event.type === "thread.updated") refresh();
  });

  const setEdit = (key: string, next: ModelPreferences | null) => {
    const { [key]: _, ...rest } = editsRef.current;
    editsRef.current = next ? { ...rest, [key]: next } : rest;
    setEdits(editsRef.current);
  };

  const flush = async () => {
    if (saving.current) return;
    saving.current = true;
    try {
      for (;;) {
        const [key, wanted] = Object.entries(editsRef.current)[0] ?? [];
        if (!key || !wanted) break;
        const saved = await setModelPreferences(wanted);
        const newer = editsRef.current[key];
        if (newer && newer !== wanted) {
          setEdit(key, { ...newer, revision: saved.revision });
          continue;
        }
        setData((current) =>
          current && {
            ...current,
            settings: [...current.settings.filter((settings) => scopeKey(settings) !== key), saved],
          },
        );
        setEdit(key, null);
      }
    } catch (failure) {
      // What was not saved is dropped: the page shows what the server holds.
      editsRef.current = {};
      setEdits({});
      setError(errorMessage(failure));
      refresh();
    } finally {
      saving.current = false;
    }
  };

  const merged = (extra: Record<string, ModelPreferences>): ModelPreferencesView | null =>
    api.data && {
      ...api.data,
      settings: [
        ...api.data.settings.filter((settings) => !extra[scopeKey(settings)]),
        ...Object.values(extra),
      ],
    };

  const change = (scope: PreferenceScope, patch: Partial<ModelPreferences>) => {
    const now = merged(editsRef.current);
    if (!now) return;
    setError(null);
    setEdit(scopeKey(scope), { ...settingsIn(now, scope), ...patch });
    void flush();
  };

  return { view: merged(edits), loadError: api.error, error, change };
}

/** Who a block or an order is for, as the messages select on it. */
function BlockLine({ state, scope }: { state: { here: boolean; wider: boolean }; scope: PreferenceScope }): ReactNode {
  if (!state.here && !state.wider) return null;
  return (
    <span className="preference-row__blocked">
      {t("modelPreferences.blocked.where", {
        scope: state.wider ? "everywhere" : scope.scope,
        also: state.wider && state.here ? scope.scope : "none",
      })}
    </span>
  );
}

function BlockSwitch({
  name,
  state,
  onChange,
}: {
  name: string;
  state: { here: boolean; wider: boolean };
  onChange: (on: boolean) => void;
}): ReactNode {
  return (
    <div className="preference-row__block">
      <span aria-hidden="true">{t("modelPreferences.block.short")}</span>
      <Switch
        label={t("modelPreferences.block.label", { name })}
        isLabelHidden
        size="sm"
        value={state.here || state.wider}
        isDisabled={state.wider}
        disabledMessage={t("modelPreferences.block.wider")}
        onChange={onChange}
      />
    </div>
  );
}

/** A row's place in the order, and the buttons that change it. */
function OrderControls({
  name,
  place,
  count,
  onMove,
  onRank,
}: {
  name: string;
  /** From 0; -1 when it is not in the order. */
  place: number;
  count: number;
  onMove: (delta: 1 | -1) => void;
  onRank: (on: boolean) => void;
}): ReactNode {
  if (place < 0) {
    return (
      <div className="preference-row__order">
        <Button
          label={t("modelPreferences.order.addLabel", { name })}
          variant="ghost"
          size="sm"
          icon={<Icon name="plus" size={12} />}
          onClick={() => onRank(true)}
        >
          {t("modelPreferences.order.add")}
        </Button>
      </div>
    );
  }
  return (
    <div className="preference-row__order">
      <IconButton
        label={t("modelPreferences.order.up", { name })}
        tooltip={t("rubricDialog.moveUp.tooltip")}
        icon={<Icon name="chevron-up" size={13} />}
        variant="ghost"
        size="sm"
        isDisabled={place === 0}
        onClick={() => onMove(-1)}
      />
      <IconButton
        label={t("modelPreferences.order.down", { name })}
        tooltip={t("rubricDialog.moveDown.tooltip")}
        icon={<Icon name="chevron-down" size={13} />}
        variant="ghost"
        size="sm"
        isDisabled={place === count - 1}
        onClick={() => onMove(1)}
      />
      <IconButton
        label={t("modelPreferences.order.remove", { name })}
        tooltip={t("modelPreferences.order.removeTip")}
        icon={<Icon name="close" size={12} />}
        variant="ghost"
        size="sm"
        onClick={() => onRank(false)}
      />
    </div>
  );
}

/** Says whose order a list shows, and starts or drops this scope's own. */
function OrderNote({
  scope,
  own,
  empty,
  onOwn,
}: {
  scope: PreferenceScope;
  own: boolean;
  empty: boolean;
  onOwn: (own: boolean) => void;
}): ReactNode {
  const text = t("modelPreferences.order.note", {
    scope: scope.scope,
    own: own ? "yes" : "no",
    empty: empty ? "yes" : "no",
  });
  return (
    <div className="preference-order">
      <p className="settings-note settings-note--inline">{text}</p>
      {scope.scope === "everywhere" ? null : (
        <Button
          label={own ? t("modelPreferences.order.useWider") : t("modelPreferences.order.useOwn", { scope: scope.scope })}
          variant="ghost"
          size="sm"
          onClick={() => onOwn(!own)}
        />
      )}
    </div>
  );
}

/** How much of a subscription is used. A figure that is missing, old or from
 *  before its window reset says nothing about what is left. */
function PlanUsage({ provider, now }: { provider: ProviderLimits | undefined; now: number }): ReactNode {
  const chip = provider && usageChip(provider);
  if (chip?.window && freshReading(provider?.updated_at, chip.window.resets_at, now)) {
    return <UsageChip chip={chip} now={now} withReset withName={false} />;
  }
  return (
    <span className="preference-row__meta" title={provider?.reason}>
      {chip?.window && provider?.updated_at
        ? t("modelPreferences.usage.old", {
            percent: formatPercent(Math.round(chip.window.percent)),
            when: formatRelative(provider.updated_at, now),
          })
        : t("modelPreferences.usage.unknown")}
    </span>
  );
}

interface ListProps {
  view: ModelPreferencesView;
  scope: PreferenceScope;
  change: Change;
  /** Tells a screen reader where a row went. */
  announce: (text: string) => void;
}

function Subscriptions({ view, scope, change, announce }: ListProps): ReactNode {
  const now = useNow(30_000);
  const limits = useApi((signal) => getLimits(signal), [], { pollMs: 60_000 });
  const settings = settingsIn(view, scope);
  const { own, order } = orderIn(view, scope, "plans");
  const known = new Map(view.subscriptions.map((plan) => [planKey(plan), plan]));
  // What was set for an account that is gone stays here to be taken away.
  const rows: (PreferenceSubscription & { gone?: boolean })[] = [];
  for (const plan of [
    ...order,
    ...view.subscriptions,
    ...settingsIn(view, EVERYWHERE).blocked_plans,
    ...settings.blocked_plans,
  ]) {
    if (rows.some((row) => planKey(row) === planKey(plan))) continue;
    rows.push(known.get(planKey(plan)) ?? { ...plan, label: "", gone: true });
  }
  const place = (key: string) => order.findIndex((plan) => planKey(plan) === key);
  return (
    <>
      <OrderNote
        scope={scope}
        own={own}
        empty={!order.length}
        onOwn={(next) => change({ plans: next ? order : null })}
      />
      {rows.length ? null : <p className="settings-empty">{t("modelPreferences.empty")}</p>}
      <ol className="preference-list">
        {rows.map((row) => {
          const key = planKey(row);
          const name = row.gone ? agentAccountRefLabel(row) : agentAccountLabel(row);
          const at = place(key);
          const state = blockState(view, scope, "blocked_plans", key);
          return (
            <li className="preference-row" key={key} data-blocked={state.here || state.wider || undefined}>
              <span className="preference-row__place tabular">{at < 0 ? null : at + 1}</span>
              <div className="preference-row__main">
                <AgentBadge kind={row.kind} label={name} />
                {row.gone ? (
                  <span className="preference-row__meta">{t("modelPreferences.subscription.gone")}</span>
                ) : (
                  <PlanUsage
                    provider={limits.data?.providers.find((provider) => planKey(provider) === key)}
                    now={now}
                  />
                )}
                <BlockLine state={state} scope={scope} />
              </div>
              {own ? (
                <OrderControls
                  name={name}
                  place={at}
                  count={order.length}
                  onMove={(delta) => {
                    change({ plans: moved(order, at, delta) });
                    announce(t("modelPreferences.order.moved", { name, place: at + delta + 1, count: order.length }));
                  }}
                  onRank={(on) => change({ plans: toggled(order, { kind: row.kind, account: row.account }, on, planKey) })}
                />
              ) : null}
              <BlockSwitch
                name={name}
                state={state}
                onChange={(on) =>
                  change({
                    blocked_plans: toggled(settings.blocked_plans, { kind: row.kind, account: row.account }, on, planKey),
                  })
                }
              />
            </li>
          );
        })}
      </ol>
    </>
  );
}

function Families({
  view,
  scope,
  change,
  announce,
  families,
}: ListProps & { families: ModelFamily[] }): ReactNode {
  const settings = settingsIn(view, scope);
  const { own, order } = orderIn(view, scope, "families");
  const rows: ModelFamily[] = [];
  for (const key of [
    ...order,
    ...families.map((family) => family.key),
    ...settingsIn(view, EVERYWHERE).blocked_families,
    ...settings.blocked_families,
  ]) {
    if (rows.some((row) => row.key === key)) continue;
    rows.push(
      families.find((family) => family.key === key) ?? {
        key,
        label: parseFamilyChoice(`${key},newest`)?.label ?? key,
        platforms: [],
        versions: [],
      },
    );
  }
  return (
    <>
      <OrderNote
        scope={scope}
        own={own}
        empty={!order.length}
        onOwn={(next) => change({ families: next ? order : null })}
      />
      {rows.length ? null : <p className="settings-empty">{t("modelPreferences.empty")}</p>}
      <ol className="preference-list">
        {rows.map((family) => {
          const at = order.indexOf(family.key);
          const state = blockState(view, scope, "blocked_families", family.key);
          const versions = family.versions.map((version) => ({
            ...version,
            state: blockState(view, scope, "blocked_models", version.key),
          }));
          const blocked = versions.filter((version) => version.state.here || version.state.wider).length;
          const newest = versions.findIndex((version) => !version.state.here && !version.state.wider);
          return (
            <li className="preference-row" key={family.key} data-blocked={state.here || state.wider || undefined}>
              <span className="preference-row__place tabular">{at < 0 ? null : at + 1}</span>
              <div className="preference-row__main">
                <span className="preference-row__name">{family.label}</span>
                <span className="preference-row__meta">
                  {!family.platforms.length
                    ? t("modelPreferences.family.notOffered")
                    : t("modelPreferences.family.offered", {
                        version: versions[newest]?.version ?? "",
                        newest: !versions.length ? "alias" : newest < 0 ? "none" : newest > 0 ? "older" : "first",
                        platforms: formatList(family.platforms.map(agentLabel)),
                      })}
                </span>
                <BlockLine state={state} scope={scope} />
              </div>
              {own ? (
                <OrderControls
                  name={family.label}
                  place={at}
                  count={order.length}
                  onMove={(delta) => {
                    change({ families: moved(order, at, delta) });
                    announce(
                      t("modelPreferences.order.moved", { name: family.label, place: at + delta + 1, count: order.length }),
                    );
                  }}
                  onRank={(on) => change({ families: toggled(order, family.key, on, nameOf) })}
                />
              ) : null}
              <BlockSwitch
                name={family.label}
                state={state}
                onChange={(on) => change({ blocked_families: toggled(settings.blocked_families, family.key, on, nameOf) })}
              />
              {versions.length ? (
                <Collapsible
                  className="preference-row__versions"
                  defaultIsOpen={false}
                  chevronPosition="start"
                  trigger={t("modelPreferences.family.versions", { family: family.label, count: versions.length, blocked })}
                >
                  <ul className="preference-versions">
                    {versions.map((version) => (
                      <ModelRow
                        key={version.key}
                        name={version.key}
                        state={version.state}
                        scope={scope}
                        onChange={(on) =>
                          change({ blocked_models: toggled(settings.blocked_models, version.key, on, nameOf) })
                        }
                      />
                    ))}
                  </ul>
                </Collapsible>
              ) : null}
            </li>
          );
        })}
      </ol>
    </>
  );
}

function ModelRow({
  name,
  state,
  scope,
  onChange,
}: {
  name: string;
  state: { here: boolean; wider: boolean };
  scope: PreferenceScope;
  onChange: (on: boolean) => void;
}): ReactNode {
  return (
    <li className="preference-version" data-blocked={state.here || state.wider || undefined}>
      <span className="mono preference-version__name">{name}</span>
      <BlockLine state={state} scope={scope} />
      <BlockSwitch name={name} state={state} onChange={onChange} />
    </li>
  );
}

/** Exact models outside the families above: blocked by their id alone. */
function OtherModels({
  view,
  scope,
  change,
  families,
  others,
}: ListProps & { families: ModelFamily[]; others: string[] }): ReactNode {
  const listId = useId();
  const [id, setId] = useState("");
  const settings = settingsIn(view, scope);
  const listed = new Set(families.flatMap((family) => family.versions.map((version) => version.key)));
  const rows = [...new Set([...settingsIn(view, EVERYWHERE).blocked_models, ...settings.blocked_models])].filter(
    (model) => !listed.has(model),
  );
  const add = (event: FormEvent) => {
    event.preventDefault();
    const model = id.trim();
    if (!model) return;
    change({ blocked_models: toggled(settings.blocked_models, model, true, nameOf) });
    setId("");
  };
  return (
    <>
      <p className="settings-note settings-note--inline">{t("modelPreferences.others.note")}</p>
      {rows.length ? (
        <ul className="preference-versions preference-versions--others">
          {rows.map((model) => (
            <ModelRow
              key={model}
              name={model}
              state={blockState(view, scope, "blocked_models", model)}
              scope={scope}
              onChange={(on) => change({ blocked_models: toggled(settings.blocked_models, model, on, nameOf) })}
            />
          ))}
        </ul>
      ) : null}
      <form className="preference-add" onSubmit={add}>
        <TextInput
          label={t("modelPreferences.others.label")}
          isLabelHidden
          controlClassName="input--mono"
          placeholder={t("modelPreferences.others.placeholder")}
          value={id}
          onChange={setId}
          list={listId}
          maxLength={160}
          hasSpellCheck={false}
          autoCapitalize="off"
          autoComplete="off"
        />
        <datalist id={listId}>
          {others.map((model) => (
            <option key={model} value={model} />
          ))}
        </datalist>
        <Button label={t("modelPreferences.others.add")} type="submit" isDisabled={!id.trim()} />
      </form>
    </>
  );
}

export function ModelPreferenceSettings({
  heading,
  agents,
}: {
  heading: (title: string, tag?: string) => ReactNode;
  /** GET /api/agents: whose model menus list the families. */
  agents: AgentInfo[];
}): ReactNode {
  const { user, accounts } = useViewer();
  const { projects } = useProject();
  const { view, loadError, error, change } = usePreferences(user?.id ?? "");
  const [chosen, setChosen] = useState(scopeKey(EVERYWHERE));
  const [moveText, setMoveText] = useState("");
  const threadAgents = useApi((signal) => listThreadAgents(signal), [user?.id]);

  const kinds = agents.filter((agent) => agent.installed && agentSupportsModel(agent)).map((agent) => agent.kind);
  const menus = useApi(async () => {
    const results = await Promise.allSettled(kinds.map((kind) => getAgentModels(kind)));
    const read: AgentModels[] = [];
    const failed: string[] = [];
    results.forEach((result, index) => {
      if (result.status === "fulfilled") read.push(result.value);
      if (result.status === "rejected" || result.value.error) failed.push(kinds[index]);
    });
    return { read, failed };
  }, [kinds.join(",")]);
  const { families, others } = useMemo(() => modelsOf(menus.data?.read ?? []), [menus.data]);

  const isSet = (key: string) => Boolean(view?.settings.some((settings) => scopeKey(settings) === key));
  const named = (key: string, name: string) => ({
    value: key,
    label: isSet(key) ? t("modelPreferences.scope.set", { name }) : name,
  });
  const projectOptions = projects
    .map((project) => ({ key: scopeKey({ scope: "project", scope_id: project.id }), project }))
    .filter(({ key, project }) => !project.archived || isSet(key))
    .map(({ key, project }) => named(key, project.name));
  const agentOptions = (threadAgents.data?.agents ?? []).map((agent) =>
    named(
      scopeKey({ scope: "agent", scope_id: agent.id }),
      agent.owner ? t("agentGroups.agents.shared", { name: agent.name, owner: agent.owner }) : agent.name,
    ),
  );
  // A project or agent that went away meanwhile leaves nothing to edit.
  const listed = [...projectOptions, ...agentOptions].some((option) => option.value === chosen);
  const scope = listed ? parseScopeKey(chosen) : EVERYWHERE;
  const list = view && { view, scope, announce: setMoveText, change: (patch: Partial<ModelPreferences>) => change(scope, patch) };

  return (
    <section
      className="settings-panel"
      id={MODEL_PREFERENCES_SECTION}
      aria-labelledby={`settings-${MODEL_PREFERENCES_SECTION}`}
    >
      {heading(t("modelPreferences.title"), accounts ? t("modelPreferences.tag") : undefined)}
      <p className="settings-note settings-note--lead">{t("modelPreferences.lede")}</p>
      {!list ? (
        loadError ? (
          <p className="settings-empty"><ErrorText error={loadError} /></p>
        ) : (
          <SkeletonRows />
        )
      ) : (
        <>
          <div className="preference-scope">
            <Selector
              label={t("modelPreferences.scope.label")}
              description={t("modelPreferences.scope.description", { scope: scope.scope })}
              value={scopeKey(scope)}
              onChange={setChosen}
              options={[
                named(scopeKey(EVERYWHERE), t("modelPreferences.scope.everywhere")),
                ...(projectOptions.length
                  ? [{ type: "section" as const, title: t("modelPreferences.scope.projects"), options: projectOptions }]
                  : []),
                ...(agentOptions.length
                  ? [{ type: "section" as const, title: t("modelPreferences.scope.agents"), options: agentOptions }]
                  : []),
              ]}
            />
          </div>
          {error ? (
            <p className="field-error" role="alert"><ErrorText message={error} /></p>
          ) : null}
          <p className="sr-only" role="status">{moveText}</p>

          <h3 className="settings-subhead">{t("modelPreferences.subscriptions.title")}</h3>
          <Subscriptions {...list} />

          <h3 className="settings-subhead">{t("modelPreferences.families.title")}</h3>
          {menus.loading && !menus.data ? <SkeletonRows /> : <Families {...list} families={families} />}
          {menus.data?.failed.length ? (
            <p className="settings-note">
              {t("modelPreferences.families.failed", { platforms: formatList(menus.data.failed.map(agentLabel)) })}
            </p>
          ) : null}

          <h3 className="settings-subhead">{t("modelPreferences.others.title")}</h3>
          <OtherModels {...list} families={families} others={others.map((model) => model.key)} />
          <p className="settings-note">{t("modelPreferences.note")}</p>
        </>
      )}
    </section>
  );
}
