import { PlainButton } from "../lib/astryx";
import {
  useEffect,
  useId,
  useRef,
  useState,
  type FormEvent,
  type ReactNode,
} from "react";
import {
  authErrorMessage,
  errorCode,
  errorStatus,
  startOidcSignIn,
  type PasskeyChallenge,
  type SignInMethods,
  type SignInRequire,
} from "../lib/api";
import { enterDemo } from "../lib/demo";
import { Button } from "@astryxdesign/core/Button";
import { TextInput } from "../lib/astryx";
import { t, tRich } from "../i18n";
import { browserPasskeySupport, passkeyErrorMessage } from "../lib/passkeys";
import { returnPath, signInErrorText } from "../lib/signInResult";
import { PasskeyError } from "../lib/webauthn";
import { tokenFromPaste } from "../lib/signInLink";
import { Icon } from "./Icon";
import { OperatorTokenValue } from "./OperatorToken";

function Brand({ checking = false }: { checking?: boolean }): ReactNode {
  return (
    <div className="auth-brand">
      <img src="/icon.svg" className="auth-mark" data-checking={checking} width="48" height="48" alt="" />
      <span className="auth-wordmark">
        <span className="auth-wordmark__name">{t("app.productName")}</span>
        <span className="auth-wordmark__sub">{t("authGate.tagline")}</span>
      </span>
    </div>
  );
}

/** Branded hold state while GET /api/auth/status is in flight. */
export function AuthSplash(): ReactNode {
  return (
    <main className="auth-screen auth-screen--splash" aria-busy="true">
      <div className="auth-screen__grid" aria-hidden="true" />
      <section
        className="auth-card auth-card--splash"
        role="status"
        aria-live="polite"
        aria-label={t("authGate.checking.label")}
      >
        <Brand checking />
        <div className="auth-splash__track" aria-hidden="true">
          <span className="auth-splash__rail" />
          <span className="auth-splash__train" />
        </div>
        <p className="auth-splash__label">{t("authGate.checking.text")}</p>
      </section>
    </main>
  );
}

/**
 * The operator token after the very first sign-in, full screen before the
 * panel: the server made it, keeps only its SHA-256, and shows it this once.
 */
export function OperatorTokenKeep({ token, onDone }: { token: string; onDone: () => void }): ReactNode {
  const titleId = useId();
  return (
    <main className="auth-screen">
      <div className="auth-screen__grid" aria-hidden="true" />
      <section className="auth-card" aria-labelledby={titleId}>
        <Brand />
        <div className="auth-card__body">
          <h1 className="auth-title" id={titleId}>
            {t("operatorToken.keep.title")}
          </h1>
          <p className="auth-text">{t("operatorToken.keep.text")}</p>
          <div className="auth-form">
            <OperatorTokenValue token={token} />
            <Button label={t("operatorToken.saved")} variant="primary" className="auth-submit" onClick={onDone} />
          </div>
        </div>
      </section>
    </main>
  );
}

/**
 * What the gate asks for: a username and password, a passkey (alone, or as
 * the second step after a password), or the operator token.
 */
export type SignInCredential =
  | { kind: "password"; username: string; password: string }
  | { kind: "passkey" }
  | { kind: "second_factor"; challenge: PasskeyChallenge }
  | { kind: "token"; token: string };

/**
 * Signs in with a credential. A password for an account with a passkey
 * resolves with the challenge of the second step instead of signing in.
 */
export type SignInHandler = (credential: SignInCredential) => Promise<PasskeyChallenge | void>;

/**
 * Full-screen sign-in gate. With user accounts it asks for a username and
 * password, offers a passkey and single sign-on beside them when the server
 * has them, and the operator token when one is configured; without
 * accounts it asks for the token. Nothing typed is stored: the server sets
 * an HttpOnly cookie on success.
 */
export function AuthGate({
  onSubmit,
  busy,
  reason = "startup",
  accounts = false,
  tokenSignIn = true,
  methods,
  require = "any",
  signInError,
}: {
  onSubmit: SignInHandler;
  busy: boolean;
  reason?: "startup" | "expired" | "link";
  accounts?: boolean;
  tokenSignIn?: boolean;
  /** The sign-in methods besides a password, from the auth status. */
  methods?: SignInMethods;
  /** [auth] require: strong refuses a password alone. */
  require?: SignInRequire;
  /** A single sign-on refusal the provider sent the browser back with. */
  signInError?: string;
}): ReactNode {
  // A refused sign-in link was a token: stay on the token form for it.
  const [mode, setMode] = useState<"password" | "token">(accounts && reason !== "link" ? "password" : "token");
  // The second step after a right password, for an account with a passkey.
  const [secondFactor, setSecondFactor] = useState<PasskeyChallenge | null>(null);
  // Why the second step was left, shown on the password form again.
  const [backError, setBackError] = useState<string | null>(null);
  const titleId = useId();
  const strong = require === "strong";

  const title = secondFactor
    ? t("authGate.secondFactor.title")
    : mode === "password"
      ? t("authGate.account.title")
      : t("authGate.title");
  const text = secondFactor
    ? t("authGate.secondFactor.text")
    : mode === "password"
      ? strong
        ? t("authGate.account.textStrong")
        : t("authGate.account.text")
      : t("authGate.text");

  return (
    <main className="auth-screen">
      <div className="auth-screen__grid" aria-hidden="true" />
      <section className="auth-card" aria-labelledby={titleId}>
        <Brand />

        <div className="auth-card__body">
          <h1 className="auth-title" id={titleId}>
            {title}
          </h1>
          <p className="auth-text">{text}</p>

          {reason === "expired" ? (
            <p className="auth-notice" role="status">
              {t("authGate.expired")}
            </p>
          ) : reason === "link" ? (
            <p className="auth-notice" role="status">
              {tRich("authGate.linkRejected", {
                command: <code className="code-inline">delta-agent token url</code>,
              })}
            </p>
          ) : null}

          {signInError && accounts && mode === "password" && !secondFactor ? (
            <p className="auth-notice" data-tone="error" role="alert">
              {signInErrorText(signInError)}
            </p>
          ) : null}

          {secondFactor ? (
            <SecondFactorStep
              challenge={secondFactor}
              busy={busy}
              onSubmit={onSubmit}
              onBack={(why) => {
                setSecondFactor(null);
                setBackError(why);
              }}
            />
          ) : mode === "password" ? (
            <>
              <OtherMethods busy={busy} methods={methods} onSubmit={onSubmit} />
              <PasswordForm
                busy={busy}
                strong={strong}
                methods={methods}
                initialError={backError}
                onSubmit={onSubmit}
                onSecondFactor={(challenge) => {
                  setBackError(null);
                  setSecondFactor(challenge);
                }}
              />
            </>
          ) : (
            <TokenForm busy={busy} onSubmit={onSubmit} />
          )}

          {accounts && tokenSignIn && !secondFactor ? (
            <PlainButton
              className="link-button auth-switch"
              onClick={() => setMode(mode === "password" ? "token" : "password")}
              isDisabled={busy}
            >
              {mode === "password" ? t("authGate.switch.token") : t("authGate.switch.account")}
            </PlainButton>
          ) : null}

          {reason === "startup" ? (
            <p className="auth-hint auth-demo">
              {tRich("authGate.demo", {
                link: (
                  <PlainButton
                    className="link-button"
                    label={t("authGate.demoLink")}
                    onClick={enterDemo}
                    isDisabled={busy}
                  />
                ),
              })}
            </p>
          ) : null}
        </div>

        <footer className="auth-foot">
          <span className="lamp auth-foot__lamp" data-status="running" data-lit="true" aria-hidden="true" />
          {t("authGate.footer")}
        </footer>
      </section>
    </main>
  );
}

function SubmitButton({ busy, isDisabled, label, busyLabel }: { busy: boolean; isDisabled: boolean; label: string; busyLabel: string }): ReactNode {
  return (
    <Button
      label={busy ? busyLabel : label}
      variant="primary"
      type="submit"
      isDisabled={busy || isDisabled}
      className="auth-submit"
      aria-busy={busy}
    >
      {busy ? <span className="auth-spinner" aria-hidden="true" /> : null}
      {busy ? busyLabel : label}
    </Button>
  );
}

/**
 * A passkey and single sign-on, offered above the password form when the
 * server has them. A passkey needs this browser and an address that can hold
 * one; single sign-on can be configured but unable to run.
 */
function OtherMethods({
  busy,
  methods,
  onSubmit,
}: {
  busy: boolean;
  methods?: SignInMethods;
  onSubmit: SignInHandler;
}): ReactNode {
  const [passkeyBusy, setPasskeyBusy] = useState(false);
  const [redirecting, setRedirecting] = useState(false);
  const [error, setError] = useState<string | null>(null);
  const errorId = useId();
  const reasonId = useId();
  const passkey = Boolean(methods?.passkey) && browserPasskeySupport() === "ok";
  const oidc = methods?.oidc ?? null;
  if (!passkey && !oidc) return null;
  const locked = busy || passkeyBusy || redirecting;

  const usePasskey = async () => {
    if (locked) return;
    setError(null);
    setPasskeyBusy(true);
    try {
      await onSubmit({ kind: "passkey" });
    } catch (signInError) {
      setError(passkeySignInError(signInError));
    } finally {
      setPasskeyBusy(false);
    }
  };

  const useOidc = async () => {
    if (locked || !oidc?.available) return;
    setError(null);
    setRedirecting(true);
    try {
      const { url } = await startOidcSignIn(returnPath());
      // The page goes to the provider; the buttons stay held meanwhile.
      window.location.assign(url);
    } catch (startError) {
      setError(authErrorMessage(startError));
      setRedirecting(false);
    }
  };

  return (
    <div className="auth-methods" aria-describedby={error ? errorId : undefined}>
      {passkey ? (
        <Button
          label={passkeyBusy ? t("authGate.passkey.busy") : t("authGate.passkey.submit")}
          variant="secondary"
          size="lg"
          className="auth-method"
          icon={<Icon name="key" size={15} />}
          isLoading={passkeyBusy}
          isDisabled={locked}
          onClick={() => void usePasskey()}
        />
      ) : null}
      {oidc ? (
        <Button
          label={
            redirecting
              ? t("authGate.oidc.busy", { label: oidc.label })
              : t("authGate.oidc.submit", { label: oidc.label })
          }
          variant="secondary"
          size="lg"
          className="auth-method"
          icon={<Icon name="external" size={15} />}
          isLoading={redirecting}
          isDisabled={locked || !oidc.available}
          aria-describedby={!oidc.available ? reasonId : undefined}
          onClick={() => void useOidc()}
        />
      ) : null}
      {oidc && !oidc.available ? (
        <p className="auth-hint auth-methods__note" id={reasonId}>
          {singleSignOnUnavailableText(oidc.label, oidc.reason)}
        </p>
      ) : null}
      {error ? (
        <p className="auth-error" id={errorId} role="alert">
          {error}
        </p>
      ) : null}
      <p className="auth-or" aria-hidden="true">
        <span>{t("authGate.or")}</span>
      </p>
    </div>
  );
}

/** A refused passkey sign-in in plain words. */
function passkeySignInError(error: unknown): string {
  if (error instanceof PasskeyError) return passkeyErrorMessage(error);
  if (errorStatus(error) === 401) return t("authGate.passkey.rejected");
  return authErrorMessage(error);
}

/**
 * The hosts a passkey_elsewhere refusal names ("…its passkeys work at a, b
 * only: …"); null when its words are not those.
 */
function elsewhereHosts(error: unknown): string | null {
  const message = error instanceof Error ? error.message : "";
  return /\bwork at (.+?) only\b/.exec(message)?.[1]?.trim() || null;
}

/**
 * A refused password in plain words: a wrong one, one that is not enough
 * here, or one whose passkeys belong to another address.
 */
function passwordSignInError(error: unknown, methods: SignInMethods | undefined): ReactNode {
  switch (errorCode(error)) {
    case "strong_sign_in_required":
      return tRich("authGate.strong.refused", {
        ways: strongWays(methods),
        command: <code className="code-inline">delta-agent user passwd NAME</code>,
      });
    case "passkey_elsewhere": {
      const hosts = elsewhereHosts(error);
      return hosts
        ? tRich("authGate.passkeyElsewhere.hosts", { hosts: <span className="mono">{hosts}</span> })
        : t("authGate.passkeyElsewhere.other");
    }
  }
  if (errorStatus(error) === 401) return t("authGate.account.rejected");
  return authErrorMessage(error);
}

/** The buttons above the form that do sign in under strong sign-in, named. */
function strongWays(methods: SignInMethods | undefined): string {
  const passkey = Boolean(methods?.passkey) && browserPasskeySupport() === "ok";
  const oidc = methods?.oidc?.available ? methods.oidc.label : null;
  if (passkey && oidc) return t("authGate.strong.ways.both", { label: oidc });
  if (passkey) return t("authGate.strong.ways.passkey");
  if (oidc) return t("authGate.strong.ways.oidc", { label: oidc });
  return t("authGate.strong.ways.none");
}

/** Why configured single sign-on cannot run, in words. */
export function singleSignOnUnavailableText(label: string, reason: string | undefined): string {
  switch (reason) {
    case "network_offline":
      return t("authGate.oidc.offline", { label });
    case "secrets_locked":
      return t("authGate.oidc.secretsLocked", { label });
    case "secret_unreadable":
      return t("authGate.oidc.secretUnreadable", { label });
    default:
      return t("authGate.oidc.unavailable", { label });
  }
}

function PasswordForm({
  busy,
  strong,
  methods,
  initialError,
  onSubmit,
  onSecondFactor,
}: {
  busy: boolean;
  /** [auth] require = strong: a passkey follows the password. */
  strong: boolean;
  /** The other ways in, which a refusal points to. */
  methods?: SignInMethods;
  /** Why the passkey step sent the person back here. */
  initialError: string | null;
  onSubmit: SignInHandler;
  onSecondFactor: (challenge: PasskeyChallenge) => void;
}): ReactNode {
  const [username, setUsername] = useState("");
  const [password, setPassword] = useState("");
  const [error, setError] = useState<ReactNode>(initialError);
  const errorId = useId();
  const headId = useId();

  const submit = async (event: FormEvent<HTMLFormElement>) => {
    event.preventDefault();
    if (busy || !username || !password) return;
    setError(null);
    try {
      const challenge = await onSubmit({ kind: "password", username: username.trim(), password });
      if (challenge) onSecondFactor(challenge);
    } catch (submitError) {
      setError(passwordSignInError(submitError, methods));
    }
  };

  return (
    <form
      className="auth-form"
      onSubmit={submit}
      noValidate
      aria-labelledby={strong ? headId : undefined}
    >
      {strong ? (
        <p className="auth-label" id={headId}>
          {t("authGate.strong.formTitle")}
        </p>
      ) : null}
      <TextInput
        label={t("authGate.account.username")}
        size="lg"
        value={username}
        onChange={(value) => {
          setUsername(value);
          if (error) setError(null);
        }}
        autoComplete="username"
        autoCapitalize="none"
        hasAutoCorrect={false}
        hasSpellCheck={false}
        isDisabled={busy}
        hasAutoFocus
      />
      <TextInput
        label={t("authGate.account.password")}
        size="lg"
        type="password"
        value={password}
        onChange={(value) => {
          setPassword(value);
          if (error) setError(null);
        }}
        autoComplete="current-password"
        status={error ? { type: "error" } : undefined}
        aria-describedby={error ? errorId : undefined}
        isDisabled={busy}
      />
      {error ? (
        <p className="auth-error" id={errorId} role="alert">
          {error}
        </p>
      ) : null}
      <SubmitButton
        busy={busy}
        isDisabled={!username || !password}
        label={strong ? t("authGate.strong.submit") : t("authGate.account.submit")}
        busyLabel={t("authGate.account.busy")}
      />
      <p className="auth-hint">
        {tRich(strong ? "authGate.strong.hint" : "authGate.account.hint", {
          command: <code className="code-inline">delta-agent user passwd NAME</code>,
        })}
      </p>
    </form>
  );
}

/**
 * The second step after a right password: one of the account's
 * passkeys. It asks the browser at once, since the password was just sent,
 * and again on the button. A passkey the server refuses, or a challenge that
 * ran out, sends the person back to the password.
 */
function SecondFactorStep({
  challenge,
  busy,
  onSubmit,
  onBack,
}: {
  challenge: PasskeyChallenge;
  busy: boolean;
  onSubmit: SignInHandler;
  onBack: (why: string | null) => void;
}): ReactNode {
  const [error, setError] = useState<string | null>(null);
  const [waiting, setWaiting] = useState(false);
  const started = useRef(false);
  const errorId = useId();

  const confirm = async () => {
    if (waiting) return;
    setError(null);
    setWaiting(true);
    try {
      await onSubmit({ kind: "second_factor", challenge });
    } catch (confirmError) {
      if (confirmError instanceof PasskeyError) {
        setError(passkeyErrorMessage(confirmError));
      } else if (errorStatus(confirmError) === 401) {
        // The flow is used up or ran out: the password has to come first again.
        onBack(t("authGate.secondFactor.rejected"));
        return;
      } else {
        setError(authErrorMessage(confirmError));
      }
    } finally {
      setWaiting(false);
    }
  };

  // Once, also under React's strict mode, which runs effects twice.
  useEffect(() => {
    if (started.current) return;
    started.current = true;
    void confirm();
  }, []);

  const label = waiting ? t("authGate.secondFactor.busy") : t("authGate.secondFactor.submit");
  return (
    <div className="auth-form" aria-describedby={error ? errorId : undefined}>
      {error ? (
        <p className="auth-error" id={errorId} role="alert">
          {error}
        </p>
      ) : null}
      <Button
        label={label}
        variant="primary"
        className="auth-submit"
        icon={waiting ? undefined : <Icon name="key" size={15} />}
        isDisabled={busy || waiting}
        aria-busy={waiting}
        onClick={() => void confirm()}
      >
        {waiting ? <span className="auth-spinner" aria-hidden="true" /> : null}
        {label}
      </Button>
      <PlainButton
        className="link-button auth-switch"
        isDisabled={waiting}
        onClick={() => onBack(null)}
      >
        {t("authGate.secondFactor.back")}
      </PlainButton>
      <p className="auth-hint">{t("authGate.secondFactor.hint")}</p>
    </div>
  );
}

function TokenForm({
  busy,
  onSubmit,
}: {
  busy: boolean;
  onSubmit: SignInHandler;
}): ReactNode {
  const [token, setToken] = useState("");
  const [revealed, setRevealed] = useState(false);
  const [error, setError] = useState<string | null>(null);
  const inputId = useId();
  const hintId = useId();
  const errorId = useId();

  const submit = async (event: FormEvent<HTMLFormElement>) => {
    event.preventDefault();
    if (busy || !token) return;
    setError(null);
    try {
      await onSubmit({ kind: "token", token: tokenFromPaste(token) });
    } catch (submitError) {
      setError(authErrorMessage(submitError));
    }
  };

  return (
    <>
      <form className="auth-form" onSubmit={submit} noValidate>
        <label className="auth-label" htmlFor={inputId}>
          {t("authGate.token.label")}
        </label>
        {/* The visible label above names the field; the reveal button
            sits over the right end of the field box. */}
        <div className="auth-field">
          <TextInput
            id={inputId}
            label={t("authGate.token.label")}
            isLabelHidden
            size="lg"
            controlClassName="auth-field__control"
            type={revealed ? "text" : "password"}
            value={token}
            onChange={(value) => {
              setToken(value);
              if (error) setError(null);
            }}
            autoComplete="current-password"
            autoCapitalize="none"
            hasAutoCorrect={false}
            hasSpellCheck={false}
            placeholder={t("authGate.token.placeholder")}
            status={error ? { type: "error" } : undefined}
            aria-describedby={`${hintId}${error ? ` ${errorId}` : ""}`}
            isDisabled={busy}
            hasAutoFocus
          />
          <PlainButton
            className="auth-reveal"
            onClick={() => setRevealed((value) => !value)}
            aria-pressed={revealed}
            aria-label={revealed ? t("authGate.reveal.hideLabel") : t("authGate.reveal.showLabel")}
            isDisabled={busy}
          >
            {revealed ? t("authGate.reveal.hide") : t("authGate.reveal.show")}
          </PlainButton>
        </div>

        {error ? (
          <p className="auth-error" id={errorId} role="alert">
            {error}
          </p>
        ) : null}

        <SubmitButton
          busy={busy}
          isDisabled={token.length === 0}
          label={t("authGate.submit.label")}
          busyLabel={t("authGate.submit.busy")}
        />
      </form>

      <p className="auth-hint" id={hintId}>
        {tRich("authGate.hint", {
          command: <code className="code-inline">delta-agent token url</code>,
        })}
      </p>
    </>
  );
}
