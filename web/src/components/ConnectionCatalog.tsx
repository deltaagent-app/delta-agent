import {
  useEffect,
  useId,
  useMemo,
  useRef,
  useState,
  type FormEvent,
  type ReactNode,
} from "react";
import { createPortal } from "react-dom";
import {
  ApiError,
  createConnectionFromTemplate,
  errorMessage,
  type Connection,
  type ConnectionCatalog,
  type ConnectorField,
  type ConnectorMethod,
  type ConnectorSetup,
  type ConnectorTemplate,
  type ShareScope,
} from "../lib/api";
import {
  CONNECTION_NAME,
  defaultMethod,
  defaultValues,
  fieldLabel,
  fieldProblem,
  fieldRefs,
  previewMethod,
  stepLink,
} from "../lib/connectors";
import { toast } from "../hooks/useToasts";
import { agentLabel, formatList } from "../lib/format";
import { serverText, t, tRich } from "../i18n";
import type { MessageKey } from "../i18n";
import { useProject } from "../lib/project";
import { Dialog } from "./Dialog";
import { Icon } from "./Icon";
import { ServiceIcon } from "./ServiceIcon";
import { ShareField, shareInput } from "./ShareField";
import { Skeleton } from "./Skeleton";
import { Button } from "@astryxdesign/core/Button";
import { PlainButton, TextInput } from "../lib/astryx";
import { TextArea } from "@astryxdesign/core/TextArea";
import { CheckboxInput } from "@astryxdesign/core/CheckboxInput";
import { RadioList, RadioListItem } from "@astryxdesign/core/RadioList";
import { Selector } from "@astryxdesign/core/Selector";
import { VStack } from "@astryxdesign/core/VStack";
import { ErrorText } from "./ErrorText";

/*
 * Adding a connection: a catalogue of standard services, each with a guided
 * setup, and a way out to a custom connection. Picking a service opens a
 * short wizard (overview and method, credentials, name and sharing, review);
 * the server renders the chosen method into an ordinary connection. Values
 * typed here are sent once and never shown again.
 */

const ALL_AGENTS = ["claude", "codex", "opencode"];

/** A connection's kind as the rows label it. */
function methodKind(method: Pick<ConnectorMethod, "kind" | "transport">): string {
  if (method.kind === "api") return "API";
  return `MCP · ${method.transport ?? "stdio"}`;
}

/** The first free name: base, then base-2, base-3, … */
function freeName(base: string, connections: Connection[]): string {
  const taken = new Set(connections.map((connection) => connection.name));
  if (!taken.has(base)) return base;
  for (let i = 2; i < 100; i += 1) {
    const suffix = `-${i}`;
    const name = base.slice(0, 40 - suffix.length) + suffix;
    if (!taken.has(name)) return name;
  }
  return base;
}

function Mark({
  template,
  plus = false,
}: {
  template?: ConnectorTemplate;
  plus?: boolean;
}): ReactNode {
  return (
    <span className="connector-mark" aria-hidden="true">
      {plus ? (
        <Icon name="plus" size={16} />
      ) : template ? (
        <ServiceIcon id={template.id} mark={template.mark} />
      ) : null}
    </span>
  );
}

function ExternalLink({ href, children }: { href: string; children: ReactNode }): ReactNode {
  return (
    <a className="connector-link" href={href} target="_blank" rel="noreferrer noopener">
      {children}
      <Icon name="external" size={12} />
    </a>
  );
}

/**
 * The "Add a connection" dialog: the catalogue, then the chosen service's
 * setup. A custom connection hands over to the hand-written connection form.
 */
export function ConnectionCatalogDialog({
  catalog,
  loading,
  error,
  onRetry,
  connections,
  onClose,
  onCustom,
  onCreated,
}: {
  catalog: ConnectionCatalog | null;
  loading: boolean;
  error: unknown;
  onRetry: () => void;
  connections: Connection[];
  onClose: () => void;
  onCustom: () => void;
  onCreated: (connection: Connection) => void;
}): ReactNode {
  const [selected, setSelected] = useState<ConnectorTemplate | null>(null);
  const [busy, setBusy] = useState(false);
  // The wizard's buttons depend on its step, so it draws them itself, into
  // this slot in the dialog's footer.
  const [footerSlot, setFooterSlot] = useState<HTMLElement | null>(null);

  return (
    <Dialog
      open
      onClose={() => {
        if (!busy) onClose();
      }}
      title={
        selected
          ? t("connectionCatalog.dialog.connect", { service: selected.name })
          : t("connectionCatalog.dialog.title")
      }
      description={
        selected
          ? t("connectionCatalog.dialog.wizardDescription")
          : t("connectionCatalog.dialog.description")
      }
      width={selected ? 680 : 760}
      className="connector-dialog"
      footer={
        selected ? <span ref={setFooterSlot} className="connector-dialog__actions" /> : undefined
      }
    >
      {selected ? (
        <ConnectorWizard
          key={selected.id}
          template={selected}
          connections={connections}
          busy={busy}
          setBusy={setBusy}
          footerSlot={footerSlot}
          onBack={() => setSelected(null)}
          onCreated={onCreated}
        />
      ) : (
        <CatalogBrowser
          catalog={catalog}
          loading={loading}
          error={error}
          onRetry={onRetry}
          connections={connections}
          onPick={setSelected}
          onCustom={onCustom}
        />
      )}
    </Dialog>
  );
}

/* ── Browsing the catalogue ────────────────────────────────────────────── */

function CatalogBrowser({
  catalog,
  loading,
  error,
  onRetry,
  connections,
  onPick,
  onCustom,
}: {
  catalog: ConnectionCatalog | null;
  loading: boolean;
  error: unknown;
  onRetry: () => void;
  connections: Connection[];
  onPick: (template: ConnectorTemplate) => void;
  onCustom: () => void;
}): ReactNode {
  const [query, setQuery] = useState("");
  const [category, setCategory] = useState("");
  const added = useMemo(() => {
    const counts = new Map<string, number>();
    for (const connection of connections) {
      if (connection.template) {
        counts.set(connection.template, (counts.get(connection.template) ?? 0) + 1);
      }
    }
    return counts;
  }, [connections]);

  const needle = query.trim().toLowerCase();
  // Search reads the panel's wording and the server's English alike.
  const matches = (template: ConnectorTemplate) =>
    !needle ||
    [
      template.name,
      template.id,
      template.summary,
      serverText(template.summary_msg, template.summary),
      template.category,
      serverText(template.category_msg, template.category),
      ...template.methods.flatMap((method) => [method.label, serverText(method.label_msg, method.label)]),
    ].some((text) => text.toLowerCase().includes(needle));
  const all = catalog?.templates ?? [];
  // Search looks across every category; the chips narrow the grid otherwise.
  const templates = needle
    ? all.filter(matches)
    : all.filter((template) => !category || template.category === category);
  const categories = (catalog?.categories ?? []).filter((name) =>
    all.some((template) => template.category === name),
  );
  // Chips filter on the English category and show its wording, which the
  // templates carry.
  const categoryText = new Map(
    all.map((template) => [template.category, serverText(template.category_msg, template.category)]),
  );

  const card = (template: ConnectorTemplate) => {
    const count = added.get(template.id) ?? 0;
    const kinds = [...new Set(template.methods.map((method) => (method.kind === "api" ? "API" : "MCP")))];
    return (
      <li key={template.id}>
        <PlainButton className="connector-card" onClick={() => onPick(template)}>
          <Mark template={template} />
          <span className="connector-card__body">
            <span className="connector-card__head">
              <span className="connector-card__name">{template.name}</span>
              {count ? (
                <span className="tag-chip connector-card__added">
                  <Icon name="check" size={12} />
                  {t("connectionCatalog.card.added", { count })}
                </span>
              ) : null}
            </span>
            <span className="connector-card__summary">
              {serverText(template.summary_msg, template.summary)}
            </span>
            <span className="connector-card__kinds">
              {formatList(kinds, { type: "disjunction" })}
            </span>
          </span>
        </PlainButton>
      </li>
    );
  };

  return (
    <VStack gap={5} className="connector-browser">
      <TextInput
        label={t("connectionCatalog.search.label")}
        isLabelHidden
        hasAutoFocus
        startIcon={<Icon name="search" size={14} />}
        hasClear
        containerClassName="connector-browser__search"
        value={query}
        onChange={(value) => setQuery(value)}
        placeholder={t("connectionCatalog.search.placeholder")}
        hasSpellCheck={false}
        autoComplete="off"
      />

      {error && !catalog ? (
        <div className="inline-banner inline-banner--error" role="status">
          <Icon name="warning" size={14} />
          <span className="error-sentence">
            {tRich("connectionCatalog.unavailable", { error: <ErrorText error={error} /> })}
          </span>
          <PlainButton label={t("common.retry")} className="link-button" onClick={onRetry} />
        </div>
      ) : !catalog && loading ? (
        <div className="connector-grid" aria-hidden="true">
          {[0, 1, 2, 3, 4, 5].map((index) => (
            <Skeleton key={index} width="100%" height={92} />
          ))}
        </div>
      ) : (
        <>
          {!needle ? (
            <div className="connector-filters" role="group" aria-label={t("connectionCatalog.category")}>
              {["", ...categories].map((name) => (
                <PlainButton
                  key={name || "all"}
                  className="connector-filter"
                  aria-pressed={category === name}
                  onClick={() => setCategory(name)}
                >
                  {name ? (categoryText.get(name) ?? name) : t("connectionCatalog.categoryAll")}
                </PlainButton>
              ))}
            </div>
          ) : null}
          <ul className="connector-grid" aria-label={
              needle ? t("connectionCatalog.matching") : t("connectionCatalog.services")
            }>
            {templates.map(card)}
            <li>
              <PlainButton className="connector-card" onClick={onCustom}>
                <Mark plus />
                <span className="connector-card__body">
                  <span className="connector-card__head">
                    <span className="connector-card__name">{t("connectionCatalog.custom.name")}</span>
                  </span>
                  <span className="connector-card__summary">
                    {t("connectionCatalog.custom.summary")}
                  </span>
                  <span className="connector-card__kinds">{t("connectionCatalog.custom.kinds")}</span>
                </span>
              </PlainButton>
            </li>
          </ul>
          {needle && !templates.length ? (
            <p className="connector-browser__none">
              {t("connectionCatalog.noMatch", { query: query.trim() })}
            </p>
          ) : null}
        </>
      )}
    </VStack>
  );
}

/* ── The setup wizard ──────────────────────────────────────────────────── */

type StepId = "overview" | "credentials" | "access" | "review";

const STEP_LABELS: Record<StepId, MessageKey> = {
  overview: "connectionCatalog.step.overview",
  credentials: "connectionCatalog.step.credentials",
  access: "connectionCatalog.step.access",
  review: "connectionCatalog.step.review",
};

function ConnectorWizard({
  template,
  connections,
  busy,
  setBusy,
  footerSlot,
  onBack,
  onCreated,
}: {
  template: ConnectorTemplate;
  connections: Connection[];
  busy: boolean;
  setBusy: (busy: boolean) => void;
  /** Where the step buttons go: a slot in the dialog's footer. */
  footerSlot: HTMLElement | null;
  onBack: () => void;
  onCreated: (connection: Connection) => void;
}): ReactNode {
  const { projects } = useProject();
  const [methodId, setMethodId] = useState(() => defaultMethod(template)?.id ?? "");
  const method = template.methods.find((item) => item.id === methodId) ?? template.methods[0];
  const [valuesByMethod, setValuesByMethod] = useState<Record<string, Record<string, string>>>(
    () => Object.fromEntries(template.methods.map((item) => [item.id, defaultValues(item)])),
  );
  const values = valuesByMethod[method.id] ?? {};
  const [name, setName] = useState(() => freeName(template.connection_name, connections));
  const [description, setDescription] = useState<string | null>(null);
  const [autoApprove, setAutoApprove] = useState(false);
  const [enabled, setEnabled] = useState(true);
  const [scope, setScope] = useState<ShareScope>("all");
  const [shareProjects, setShareProjects] = useState<string[]>([]);
  const [stepIndex, setStepIndex] = useState(0);
  const [error, setError] = useState<string | null>(null);
  const [invalidField, setInvalidField] = useState<string | null>(null);
  const bodyRef = useRef<HTMLElement | null>(null);
  const formId = useId();

  const steps: StepId[] = [
    "overview",
    ...(method.fields.length || method.steps.length ? (["credentials"] as StepId[]) : []),
    "access",
    "review",
  ];
  const step = steps[Math.min(stepIndex, steps.length - 1)];
  const preview = previewMethod(method, values);
  const shownDescription = description ?? preview.description;

  /** Puts focus on the step's first control, or on the next-step button. */
  const focusStep = () => {
    const body = bodyRef.current;
    if (!body) return;
    // The dialog's content region scrolls the step.
    body.closest<HTMLElement>(".astryx-layout-content")?.scrollTo({ top: 0 });
    const first =
      body.querySelector<HTMLElement>(
        "input:not([type=radio]):not([type=hidden]), textarea, select, [role=combobox], input[type=radio]:checked",
      ) ?? document.querySelector<HTMLElement>(`button[type=submit][form="${formId}"]`);
    first?.focus({ preventScroll: true });
  };

  // Opening the wizard replaces the card that had focus.
  useEffect(() => {
    requestAnimationFrame(focusStep);
  }, []);

  const goTo = (index: number) => {
    setError(null);
    setInvalidField(null);
    setStepIndex(index);
    requestAnimationFrame(focusStep);
  };

  /** The problem that keeps a step from moving on, or null. */
  const check = (id: StepId): { message: string; field?: string } | null => {
    if (id === "credentials") {
      for (const field of method.fields) {
        const problem = fieldProblem(field, values[field.key]);
        if (problem) return { message: problem, field: field.key };
      }
    }
    if (id === "access") {
      if (!CONNECTION_NAME.test(name.trim())) {
        return {
          message: t("credentials.dialog.invalidName"),
          field: "name",
        };
      }
      const share = shareInput(scope, shareProjects);
      if (share.error) return { message: share.error };
    }
    return null;
  };

  const submit = async () => {
    for (const id of steps) {
      const problem = check(id);
      if (problem) {
        setStepIndex(steps.indexOf(id));
        setError(problem.message);
        setInvalidField(problem.field ?? null);
        return;
      }
    }
    const share = shareInput(scope, shareProjects);
    const setup: ConnectorSetup = {
      method: method.id,
      values: Object.fromEntries(
        method.fields.map((field) => [field.key, values[field.key] ?? ""]),
      ),
      name: name.trim(),
      enabled,
      ...share.input,
    };
    if (description !== null) setup.description = description.trim();
    if (method.kind === "mcp") setup.auto_approve_tools = autoApprove;
    setBusy(true);
    setError(null);
    try {
      const saved = await createConnectionFromTemplate(template.id, setup);
      toast.success(
        preview.signsIn
          ? t("connectionCatalog.toast.addedSignIn", { service: template.name, name: saved.name })
          : t("connectionCatalog.toast.added", { service: template.name, name: saved.name }),
      );
      onCreated(saved);
    } catch (saveError) {
      setError(errorMessage(saveError));
      if (saveError instanceof ApiError && saveError.code === "duplicate_name") {
        setStepIndex(steps.indexOf("access"));
        setInvalidField("name");
      }
    } finally {
      setBusy(false);
    }
  };

  const onSubmit = (event: FormEvent<HTMLFormElement>) => {
    event.preventDefault();
    if (busy) return;
    if (step === "review") {
      void submit();
      return;
    }
    const problem = check(step);
    if (problem) {
      setError(problem.message);
      setInvalidField(problem.field ?? null);
      return;
    }
    goTo(stepIndex + 1);
  };

  const setValue = (key: string, value: string) => {
    setValuesByMethod((current) => ({
      ...current,
      [method.id]: { ...(current[method.id] ?? {}), [key]: value },
    }));
    setError(null);
    if (invalidField === key) setInvalidField(null);
  };

  // A field a guide link uses (an instance's address) comes before the guide,
  // so the link it opens already points at the right place.
  const linked = new Set(method.steps.flatMap((item) => fieldRefs(item.url)));
  const leadFields = method.fields.filter((field) => linked.has(field.key));
  const renderField = (field: ConnectorField) => (
    <SetupField
      key={`${method.id}:${field.key}`}
      field={field}
      value={values[field.key] ?? ""}
      invalid={invalidField === field.key}
      onChange={(value) => setValue(field.key, value)}
    />
  );

  const signInNote = (
    <div className="callout connector-signin" role="note">
      <Icon name="key" size={14} />
      <div className="callout__body">
        <p className="callout__title">{t("connectionCatalog.signIn.title")}</p>
        <p className="callout__text">
          {tRich("connectionCatalog.signIn.text", {
            name: <code>{name.trim() || template.connection_name}</code>,
            command: <code>/mcp</code>,
          })}
        </p>
      </div>
    </div>
  );

  return (
    <form id={formId} onSubmit={onSubmit} noValidate>
      <VStack gap={5} ref={bodyRef}>
        <div className="connector-wizard__head">
          <ol className="connector-steps" aria-label={t("connectionCatalog.steps")}>
            {steps.map((id, index) => (
              <li key={id}>
                <PlainButton
                  className="connector-steps__step"
                  data-state={index === stepIndex ? "current" : index < stepIndex ? "done" : "next"}
                  aria-current={index === stepIndex ? "step" : undefined}
                  isDisabled={index > stepIndex || busy}
                  onClick={() => goTo(index)}
                >
                  <span className="connector-steps__number" aria-hidden="true">
                    {index < stepIndex ? <Icon name="check" size={11} /> : index + 1}
                  </span>
                  {t(STEP_LABELS[id])}
                </PlainButton>
              </li>
            ))}
          </ol>
        </div>

        {step === "overview" ? (
          <>
            <div className="connector-intro">
              <Mark template={template} />
              <div className="connector-intro__body">
                <p className="connector-intro__about">{serverText(template.about_msg, template.about)}</p>
                <ExternalLink href={template.docs_url}>{t("connectionCatalog.documentation", { service: template.name })}</ExternalLink>
              </div>
            </div>
            {template.methods.length > 1 ? (
              <RadioList
                label={t("connectionCatalog.howToConnect")}
                value={method.id}
                onChange={(id) => {
                  setMethodId(id);
                  setDescription(null);
                  setError(null);
                }}
                controlClassName="connector-methods"
              >
                {template.methods.map((item) => (
                  <RadioListItem
                    key={item.id}
                    value={item.id}
                    className="connector-method"
                    align="first-line"
                    label={<MethodHead method={item} choice />}
                    description={<MethodDetails method={item} />}
                  />
                ))}
              </RadioList>
            ) : (
              <div className="form-field">
                <span className="form-label">{t("connectionCatalog.howItConnects")}</span>
                <div className="connector-method">
                  <span className="connector-method__body">
                    <MethodHead method={method} choice={false} />
                    <MethodDetails method={method} />
                  </span>
                </div>
              </div>
            )}
          </>
        ) : null}

        {step === "credentials" ? (
          <>
            {leadFields.map(renderField)}
            {method.steps.length ? (
              <div className="form-field">
                <span className="form-label">{t("connectionCatalog.getWhatAgentsNeed")}</span>
                <ol className="connector-guide">
                  {method.steps.map((item, index) => {
                    const link = stepLink(method, item.url, values);
                    return (
                      <li key={index}>
                        <span>{serverText(item.text_msg, item.text)}</span>
                        {link ? <ExternalLink href={link}>{t("common.open")}</ExternalLink> : null}
                      </li>
                    );
                  })}
                </ol>
              </div>
            ) : null}
            {method.fields.filter((field) => !leadFields.includes(field)).map(renderField)}
            {method.sign_in && preview.signsIn ? signInNote : null}
          </>
        ) : null}

        {step === "access" ? (
          <>
            <TextInput
              label={t("common.field.name")}
              description={t("credentials.dialog.nameHint")}
              isRequired
              controlClassName="input--mono"
              value={name}
              onChange={(value) => {
                setName(value);
                setError(null);
                if (invalidField === "name") setInvalidField(null);
              }}
              maxLength={40}
              autoComplete="off"
              hasSpellCheck={false}
              status={invalidField === "name" ? { type: "error" } : undefined}
            />
            <TextArea
              label={t("common.field.description")}
              description={t("connectionCatalog.descriptionHint")}
              rows={4}
              value={shownDescription}
              onChange={(value) => {
                setDescription(value);
                setError(null);
              }}
              htmlMaxLength={2000}
            />
            {method.kind === "mcp" ? (
              <CheckboxInput
                size="sm"
                label={t("credentials.dialog.autoApprove")}
                description={t("credentials.dialog.autoApproveHint")}
                value={autoApprove}
                onChange={(checked) => setAutoApprove(checked)}
                className="checkbox-row"
              />
            ) : null}
            <ShareField
              what="connection"
              scope={scope}
              projects={shareProjects}
              onChange={(nextScope, nextProjects) => {
                setScope(nextScope);
                setShareProjects(nextProjects);
                setError(null);
              }}
            />
            <CheckboxInput
              size="sm"
              label={t("credentials.connection.enabled")}
              description={t("connectionCatalog.enabledHint")}
              value={enabled}
              onChange={(checked) => setEnabled(checked)}
              className="checkbox-row"
            />
          </>
        ) : null}

        {step === "review" ? (
          <>
            <dl className="connector-review">
              <div>
                <dt>{t("connectionCatalog.review.service")}</dt>
                <dd>
                  {template.name} · {serverText(method.label_msg, method.label)}
                </dd>
              </div>
              <div>
                <dt>{t("common.field.name")}</dt>
                <dd className="mono">{name.trim()}</dd>
              </div>
              <div>
                <dt>{t("credentials.dialog.kind")}</dt>
                <dd>{methodKind(method)}</dd>
              </div>
              {preview.command ? (
                <div>
                  <dt>{t("credentials.dialog.command")}</dt>
                  <dd>
                    <code className="connector-review__code">
                      {[preview.command, ...preview.args].join(" ")}
                    </code>
                  </dd>
                </div>
              ) : null}
              {preview.url ? (
                <div>
                  <dt>
                    {method.kind === "api"
                      ? t("credentials.dialog.baseUrl")
                      : t("connectionCatalog.review.address")}
                  </dt>
                  <dd>
                    <code className="connector-review__code">{preview.url}</code>
                  </dd>
                </div>
              ) : null}
              {preview.env.length || preview.headers.length ? (
                <div>
                  <dt>
                    {preview.headers.length
                      ? t("credentials.editor.headers")
                      : t("credentials.editor.environment")}
                  </dt>
                  <dd className="connector-review__chips">
                    {[...preview.env, ...preview.headers].map((entry) => (
                      <span className="tag-chip mono" key={entry.name}>
                        {entry.name}
                      </span>
                    ))}
                    <span className="connector-review__aside">
                      {t("connectionCatalog.review.storedEncrypted")}
                    </span>
                  </dd>
                </div>
              ) : null}
              <div>
                <dt>{t("connectionCatalog.review.loadedBy")}</dt>
                <dd>{formatList(method.agents.map(agentLabel), { type: "unit" })}</dd>
              </div>
              <div>
                <dt>{t("credentials.share.label")}</dt>
                <dd>
                  {scope === "all"
                    ? t("credentials.share.allProjects")
                    : formatList(
                        shareProjects.map(
                          (id) => projects.find((project) => project.id === id)?.name ?? id,
                        ),
                        { type: "unit" },
                      )}
                </dd>
              </div>
              {method.kind === "mcp" ? (
                <div>
                  <dt>{t("connectionCatalog.review.tools")}</dt>
                  <dd>
                    {autoApprove
                      ? t("connectionCatalog.review.autoApproved")
                      : t("connectionCatalog.review.asks")}
                  </dd>
                </div>
              ) : null}
              {!enabled ? (
                <div>
                  <dt>{t("connectionCatalog.review.state")}</dt>
                  <dd>{t("connectionCatalog.review.off")}</dd>
                </div>
              ) : null}
            </dl>
            {method.requires ? (
              <p className="connector-review__needs">
                <Icon name="info" size={13} />
                {t("connectionCatalog.review.needs", { requires: method.requires })}
              </p>
            ) : null}
            {preview.signsIn ? signInNote : null}
            {method.agents.length < ALL_AGENTS.length ? (
              <p className="connector-review__needs">
                {t("credentials.connection.notLoaded", {
                  agents: formatList(
                    ALL_AGENTS.filter((agent) => !method.agents.includes(agent)).map(agentLabel),
                    { type: "disjunction" },
                  ),
                })}
              </p>
            ) : null}
          </>
        ) : null}

        {error ? (
          <div className="form-error-banner" role="alert">
            <ErrorText message={error} />
          </div>
        ) : null}
      </VStack>

      {footerSlot
        ? createPortal(
            <>
              <Button
                label={t("connectionCatalog.allServices")}
                variant="ghost"
                isDisabled={busy}
                className="connector-wizard__back"
                onClick={onBack}
              />
              <span className="connector-wizard__spacer" />
              {stepIndex > 0 ? (
                <Button label={t("common.back")} isDisabled={busy} onClick={() => goTo(stepIndex - 1)} />
              ) : null}
              <Button
                label={
                  step === "review"
                    ? busy
                      ? t("connectionCatalog.adding")
                      : t("connectionCatalog.add", { service: template.name })
                    : t("connectionCatalog.next")
                }
                variant="primary"
                type="submit"
                form={formId}
                isDisabled={busy}
              />
            </>,
            footerSlot,
          )
        : null}
    </form>
  );
}

/** A setup method's name and chips: a radio's label, or the one method's head. */
function MethodHead({ method, choice }: { method: ConnectorMethod; choice: boolean }): ReactNode {
  return (
    <span className="connector-method__head">
      <span className="connector-method__label">{serverText(method.label_msg, method.label)}</span>
      <span className="tag-chip">{methodKind(method)}</span>
      {method.recommended && choice ? <span className="tag-chip">{t("connectionCatalog.recommended")}</span> : null}
    </span>
  );
}

/** What a setup method does and needs, under its head. */
function MethodDetails({ method }: { method: ConnectorMethod }): ReactNode {
  return (
    <span className="connector-method__details">
      <span className="connector-method__summary">{serverText(method.summary_msg, method.summary)}</span>
      {method.requires ? (
        <span className="connector-method__meta">
          {t("connectionCatalog.method.needs", { requires: method.requires })}
        </span>
      ) : null}
      {method.note ? (
        <span className="connector-method__meta">{serverText(method.note_msg, method.note)}</span>
      ) : null}
    </span>
  );
}

function SetupField({
  field,
  value,
  invalid,
  onChange,
}: {
  field: ConnectorField;
  value: string;
  invalid: boolean;
  onChange: (value: string) => void;
}): ReactNode {
  const label = fieldLabel(field);
  const hint = field.hint ? serverText(field.hint_msg, field.hint) : undefined;
  if (field.type === "toggle") {
    const on = ["true", "on", "yes", "1"].includes(value.toLowerCase());
    return (
      <CheckboxInput
        size="sm"
        label={label}
        description={hint}
        value={on}
        onChange={(checked) => onChange(checked ? "true" : "false")}
      />
    );
  }
  const status = invalid ? ({ type: "error" } as const) : undefined;
  if (field.type === "select") {
    return (
      <Selector
        label={label}
        description={hint}
        isRequired={field.required}
        value={value}
        onChange={(next) => onChange(next)}
        options={(field.options ?? []).map((option) => ({
          value: option.value,
          label: serverText(option.label_msg, option.label),
        }))}
        status={status}
      />
    );
  }
  return (
    <TextInput
      label={label}
      description={hint}
      isRequired={field.required}
      type={field.type === "secret" ? "password" : field.type === "url" ? "url" : "text"}
      inputMode={field.type === "url" ? "url" : undefined}
      controlClassName="input--mono"
      value={value}
      onChange={(next) => onChange(next)}
      placeholder={field.placeholder}
      autoComplete={field.type === "secret" ? "new-password" : "off"}
      hasSpellCheck={false}
      status={status}
    />
  );
}
