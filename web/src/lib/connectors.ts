/*
 * The connection catalogue's client-side rules, kept in step with
 * internal/connectors/connectors.go. The server renders and
 * validates for real when a connection is created; these let the setup
 * wizard check a field as it is typed, fill a guide link with the host the
 * human entered, and preview what will be created. The mock uses them to
 * stand in for the server.
 */
import { serverText, t } from "../i18n";
import type { ConnectorField, ConnectorMethod, ConnectorTemplate } from "./api";

const PLACEHOLDER = /\{([a-z][a-z0-9_]*)\}/g;

/** A connection name: the MCP server name agents see. */
export const CONNECTION_NAME = /^[a-z][a-z0-9_-]{0,39}$/;

/** The fields a template string uses, by key. */
export function fieldRefs(template: string | undefined): string[] {
  return [...(template ?? "").matchAll(PLACEHOLDER)].map((match) => match[1]);
}

/** The values a method's form starts with: each field's default. */
export function defaultValues(method: ConnectorMethod): Record<string, string> {
  const out: Record<string, string> = {};
  for (const field of method.fields) out[field.key] = field.default ?? "";
  return out;
}

/** The method the wizard opens on: the recommended one, else the first. */
export function defaultMethod(template: ConnectorTemplate): ConnectorMethod | undefined {
  return template.methods.find((method) => method.recommended) ?? template.methods[0];
}

function isOn(value: string | undefined): boolean {
  return ["true", "on", "yes", "1"].includes((value ?? "").trim().toLowerCase());
}

/**
 * A field's value as the server uses it: trimmed, the default for an empty
 * one, "true" or "" for a toggle, and a URL without its trailing slash.
 */
export function normalisedValue(field: ConnectorField, raw: string | undefined): string {
  if (field.type === "toggle") return isOn(raw ?? field.default) ? "true" : "";
  let value = (raw ?? "").trim();
  if (!value) value = field.default ?? "";
  if (field.type === "url") value = value.replace(/\/+$/, "");
  return value;
}

/** A field's label in the panel's language. */
export function fieldLabel(field: ConnectorField): string {
  return serverText(field.label_msg, field.label);
}

/** Why a field's value would be refused, or null when it is fine. */
export function fieldProblem(field: ConnectorField, raw: string | undefined): string | null {
  if (field.type === "toggle") return null;
  const value = normalisedValue(field, raw);
  const label = fieldLabel(field);
  if (!value) return field.required ? t("connectors.problem.required", { field: label }) : null;
  if (/[\u0000-\u001f\u007f]/.test(value)) return t("connectors.problem.oneLine", { field: label });
  if (field.type === "url") {
    let ok = false;
    try {
      const url = new URL(value);
      ok = (url.protocol === "http:" || url.protocol === "https:") && Boolean(url.host);
    } catch {
      ok = false;
    }
    if (!ok) return t("connectors.problem.httpAddress", { field: label });
  }
  if (field.type === "select" && !(field.options ?? []).some((option) => option.value === value)) {
    return t("connectors.problem.choice", { field: label });
  }
  if (field.pattern && !new RegExp(field.pattern).test(value)) {
    return field.placeholder
      ? t("connectors.problem.patternExample", { field: label, example: field.placeholder })
      : t("connectors.problem.pattern", { field: label });
  }
  return null;
}

/** Every field's value as the server uses it. */
function normalisedValues(
  method: ConnectorMethod,
  values: Record<string, string>,
): Record<string, string> {
  const out: Record<string, string> = {};
  for (const field of method.fields) out[field.key] = normalisedValue(field, values[field.key]);
  return out;
}

/** Substitutes every {field}; null when one of them is empty. */
function expand(template: string, values: Record<string, string>): string | null {
  let complete = true;
  const out = template.replace(PLACEHOLDER, (_, key: string) => {
    const value = values[key] ?? "";
    if (!value) complete = false;
    return value;
  });
  return complete ? out : null;
}

function expandEntry(
  value: string,
  when: string | undefined,
  values: Record<string, string>,
): string | null {
  if (when && !values[when]) return null;
  return expand(value, values);
}

/**
 * A guide step's link with the non-secret values filled in, or null while a
 * field it needs is empty. Secret fields are never put into a link.
 */
export function stepLink(
  method: ConnectorMethod,
  url: string | undefined,
  values: Record<string, string>,
): string | null {
  if (!url) return null;
  const visible = normalisedValues(method, values);
  for (const field of method.fields) if (field.type === "secret") delete visible[field.key];
  return expand(url, visible);
}

/** What a method renders into: the parts of the connection to be created. */
export interface ConnectorPreview {
  url?: string;
  command?: string;
  args: string[];
  /** Env or header names that will be stored, with whether the value came from a secret. */
  env: { name: string; secret: boolean }[];
  headers: { name: string; secret: boolean }[];
  description: string;
  /** No credential will be sent, so a sign-in method signs in through the agent. */
  signsIn: boolean;
}

/** The connection a method and its values render into, values of secrets left out. */
export function previewMethod(
  method: ConnectorMethod,
  raw: Record<string, string>,
): ConnectorPreview {
  const values = normalisedValues(method, raw);
  const secretKeys = new Set(
    method.fields.filter((field) => field.type === "secret").map((field) => field.key),
  );
  const usesSecret = (value: string) =>
    [...value.matchAll(PLACEHOLDER)].some((match) => secretKeys.has(match[1]));
  const entries = (list: ConnectorMethod["env"]) =>
    (list ?? []).flatMap((entry) =>
      expandEntry(entry.value, entry.when, values) === null
        ? []
        : [{ name: entry.name, secret: usesSecret(entry.value) }],
    );

  let url: string | undefined;
  if (method.url) {
    url = expand(method.url, values) ?? method.url;
    const query = new URLSearchParams();
    for (const entry of method.query ?? []) {
      const value = expandEntry(entry.value, entry.when, values);
      if (value !== null) query.append(entry.name, value);
    }
    const encoded = query.toString();
    if (encoded) url += (url.includes("?") ? "&" : "?") + encoded;
  }
  const args = (method.args ?? []).flatMap((arg) => {
    const value = expandEntry(arg.value, arg.when, values);
    return value === null ? [] : [value];
  });
  const env = entries(method.env);
  const headers = entries(method.headers);
  const sendsCredential = [...env, ...headers].some((entry) => entry.secret);
  return {
    url,
    command: method.command,
    args,
    env,
    headers,
    description: method.description.replace(PLACEHOLDER, (_, key: string) => values[key] ?? ""),
    signsIn: Boolean(method.sign_in) && !sendsCredential,
  };
}

/** The full values of a rendered method, secrets included: the mock's server side. */
export function renderValues(
  method: ConnectorMethod,
  raw: Record<string, string>,
): { env: Record<string, string>; headers: Record<string, string> } {
  const values = normalisedValues(method, raw);
  const collect = (list: ConnectorMethod["env"]) => {
    const out: Record<string, string> = {};
    for (const entry of list ?? []) {
      const value = expandEntry(entry.value, entry.when, values);
      if (value !== null) out[entry.name] = value;
    }
    return out;
  };
  return { env: collect(method.env), headers: collect(method.headers) };
}
