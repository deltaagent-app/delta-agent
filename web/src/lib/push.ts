import { useSyncExternalStore } from "react";
import {
  ApiError,
  deletePushDevice,
  getPush,
  subscribePush,
  type PushDevice,
  type PushSubscribeInput,
} from "./api";
import { t } from "../i18n";

/*
 * This browser's side of Web Push: the service worker (public/sw.js), the
 * browser's push subscription, and which server push device is this browser.
 *
 * The server never returns a device's full endpoint, so "this device" is the
 * device id this browser stored when it subscribed. A subscription the
 * server no longer lists is offered again rather than re-sent on its own.
 */

const SW_URL = "/sw.js";
const DEVICE_KEY = "platform.push.device";
/** The message sw.js sends when a notification is clicked. */
export const NAVIGATE_MESSAGE = "platform:navigate";
/** What a new device subscribes to until someone changes it. */
export const DEFAULT_PUSH_EVENTS = ["needs_input", "review", "failed"];
/** How long to wait for the service worker to activate before subscribing. */
const READY_TIMEOUT_MS = 10_000;

/**
 * Whether this page can use Web Push. It needs a secure context (HTTPS, or
 * localhost), and on iPhone and iPad it works only in the home-screen app
 * (iOS 16.4 and later).
 */
export type PushAvailability = "available" | "insecure" | "ios-browser" | "unsupported";

export interface PushLocalState {
  availability: PushAvailability;
  permission: NotificationPermission | "unsupported";
  /** The push subscription's endpoint; null when there is none, undefined until read. */
  endpoint: string | null | undefined;
  /** The device id this browser stored when it subscribed. */
  deviceId: string | null;
}

export function isAppleMobile(): boolean {
  if (typeof navigator === "undefined") return false;
  const ua = navigator.userAgent;
  // iPadOS asks for the desktop site and calls itself a Mac with touch.
  return /iPhone|iPad|iPod/.test(ua) || (/Macintosh/.test(ua) && navigator.maxTouchPoints > 1);
}

/** Opened as an installed app (home screen, dock) rather than in a browser tab. */
export function isStandalone(): boolean {
  if (typeof window === "undefined") return false;
  const legacy = (navigator as Navigator & { standalone?: boolean }).standalone === true;
  return legacy || window.matchMedia?.("(display-mode: standalone)").matches === true;
}

export function pushAvailability(): PushAvailability {
  if (typeof window === "undefined") return "unsupported";
  if (!window.isSecureContext) return "insecure";
  if (isAppleMobile() && !isStandalone()) return "ios-browser";
  if (!("serviceWorker" in navigator) || !("PushManager" in window) || !("Notification" in window)) {
    return "unsupported";
  }
  return "available";
}

/** Why push cannot be turned on here, in words for the Settings page. */
export function pushUnavailableReason(availability: PushAvailability): string {
  switch (availability) {
    case "insecure":
      return isAppleMobile()
        ? t("push.unavailable.insecureApple")
        : t("push.unavailable.insecure");
    case "ios-browser":
      return t("push.unavailable.iosBrowser");
    case "unsupported":
      return t("push.unavailable.unsupported");
    default:
      return "";
  }
}

/** A name for this browser such as "iPhone · Safari" or "Mac · Chrome". */
export function pushDeviceLabel(): string {
  if (typeof navigator === "undefined") return t("push.deviceLabel.fallback");
  const ua = navigator.userAgent;
  const device = /iPhone/.test(ua)
    ? "iPhone"
    : /iPad/.test(ua) || (/Macintosh/.test(ua) && navigator.maxTouchPoints > 1)
      ? "iPad"
      : /Android/.test(ua)
        ? "Android"
        : /CrOS/.test(ua)
          ? "ChromeOS"
          : /Mac OS X|Macintosh/.test(ua)
            ? "Mac"
            : /Windows/.test(ua)
              ? "Windows"
              : /Linux/.test(ua)
                ? "Linux"
                : t("push.deviceLabel.fallback");
  const brave = Boolean((navigator as Navigator & { brave?: unknown }).brave);
  const browser = /EdgA?\/|EdgiOS\//.test(ua)
    ? "Edge"
    : /SamsungBrowser\//.test(ua)
      ? "Samsung Internet"
      : /OPR\/|OPiOS\//.test(ua)
        ? "Opera"
        : /Firefox\/|FxiOS\//.test(ua)
          ? "Firefox"
          : brave
            ? "Brave"
            : /CriOS\/|Chrome\/|Chromium\//.test(ua)
              ? "Chrome"
              : /AppleWebKit\//.test(ua)
                ? "Safari"
                : "";
  return browser ? `${device} · ${browser}` : device;
}

/* ── The store ──────────────────────────────────────────────────────────── */

const listeners = new Set<() => void>();
let state: PushLocalState = {
  availability: pushAvailability(),
  permission: readPermission(),
  endpoint: undefined,
  deviceId: readDeviceId(),
};
let watching = false;

function readPermission(): NotificationPermission | "unsupported" {
  if (typeof window === "undefined" || !("Notification" in window)) return "unsupported";
  return Notification.permission;
}

function readDeviceId(): string | null {
  try {
    return window.localStorage.getItem(DEVICE_KEY) || null;
  } catch {
    return null;
  }
}

function storeDeviceId(id: string | null): void {
  try {
    if (id) window.localStorage.setItem(DEVICE_KEY, id);
    else window.localStorage.removeItem(DEVICE_KEY);
  } catch {
    // Without storage the device is only known until the page reloads.
  }
  setState({ deviceId: id });
}

function setState(patch: Partial<PushLocalState>): void {
  const next = { ...state, ...patch };
  if (
    next.availability === state.availability &&
    next.permission === state.permission &&
    next.endpoint === state.endpoint &&
    next.deviceId === state.deviceId
  ) {
    return;
  }
  state = next;
  for (const listener of listeners) listener();
}

export function getPushLocal(): PushLocalState {
  return state;
}

/** The registration that covers the app, if a service worker is registered. */
async function currentRegistration(): Promise<ServiceWorkerRegistration | undefined> {
  if (typeof navigator === "undefined" || !("serviceWorker" in navigator)) return undefined;
  try {
    return await navigator.serviceWorker.getRegistration("/");
  } catch {
    return undefined;
  }
}

/** Re-reads permission, the subscription and the stored device id. */
export async function refreshPushLocal(): Promise<PushLocalState> {
  const availability = pushAvailability();
  let endpoint: string | null = null;
  if (availability === "available") {
    const registration = await currentRegistration();
    try {
      const subscription = await registration?.pushManager.getSubscription();
      endpoint = subscription?.endpoint ?? null;
    } catch {
      endpoint = null;
    }
  }
  setState({ availability, permission: readPermission(), endpoint, deviceId: readDeviceId() });
  return state;
}

function watch(): void {
  if (watching || typeof window === "undefined") return;
  watching = true;
  const refresh = () => void refreshPushLocal();
  // Permission can change in the browser's site settings, and another tab
  // can turn push on or off.
  document.addEventListener("visibilitychange", refresh);
  window.addEventListener("focus", refresh);
  window.addEventListener("storage", (event) => {
    if (event.key === DEVICE_KEY || event.key === null) refresh();
  });
}

export function subscribePushLocal(listener: () => void): () => void {
  listeners.add(listener);
  watch();
  if (state.endpoint === undefined) void refreshPushLocal();
  return () => {
    listeners.delete(listener);
  };
}

/** This browser's push state, for React. */
export function usePushLocal(): PushLocalState {
  return useSyncExternalStore(subscribePushLocal, getPushLocal, getPushLocal);
}

/**
 * This browser has a push subscription the server knows as a device, with
 * permission to show it: in-tab alerts would only repeat what push sends.
 */
export function pushCoversThisBrowser(local: PushLocalState = state): boolean {
  return local.permission === "granted" && Boolean(local.endpoint) && Boolean(local.deviceId);
}

/* ── Service worker ─────────────────────────────────────────────────────── */

/**
 * Registers public/sw.js for the whole app. Only in a secure context, where
 * service workers exist; the worker caches nothing, so the app is never
 * served stale.
 */
export function registerServiceWorker(): void {
  if (typeof window === "undefined" || !window.isSecureContext) return;
  if (!("serviceWorker" in navigator)) return;
  navigator.serviceWorker
    .register(SW_URL, { scope: "/", updateViaCache: "none" })
    .then(() => refreshPushLocal())
    .catch(() => {
      // A missing or refused worker only costs push and its clicks.
    });
}

/** The active registration, registering the worker first if needed. */
async function readyRegistration(): Promise<ServiceWorkerRegistration> {
  let registration = await currentRegistration();
  if (!registration) {
    registration = await navigator.serviceWorker.register(SW_URL, {
      scope: "/",
      updateViaCache: "none",
    });
  }
  if (registration.active) return registration;
  return await Promise.race([
    navigator.serviceWorker.ready,
    new Promise<never>((_, reject) =>
      window.setTimeout(
        () => reject(new Error(t("push.error.workerNotStarted"))),
        READY_TIMEOUT_MS,
      ),
    ),
  ]);
}

/**
 * Routes a notification click: sw.js posts the path and waits for this
 * answer, and reloads the tab itself when none comes.
 */
export function listenForNotificationClicks(navigate: (path: string) => void): () => void {
  if (typeof navigator === "undefined" || !("serviceWorker" in navigator)) return () => undefined;
  const onMessage = (event: MessageEvent) => {
    const data = event.data as { type?: unknown; path?: unknown } | null;
    if (!data || data.type !== NAVIGATE_MESSAGE || typeof data.path !== "string") return;
    const path = data.path;
    // Only paths on this origin; anything else stays where it is.
    if (!path.startsWith("/") || path.startsWith("//")) return;
    navigate(path);
    event.ports[0]?.postMessage({ ok: true });
  };
  navigator.serviceWorker.addEventListener("message", onMessage);
  return () => navigator.serviceWorker.removeEventListener("message", onMessage);
}

/* ── Turning push on and off ───────────────────────────────────────────── */

function base64UrlToBytes(value: string): Uint8Array<ArrayBuffer> {
  const base64 = value.replace(/-/g, "+").replace(/_/g, "/");
  const raw = window.atob(base64 + "=".repeat((4 - (base64.length % 4)) % 4));
  const bytes = new Uint8Array(new ArrayBuffer(raw.length));
  for (let index = 0; index < raw.length; index += 1) bytes[index] = raw.charCodeAt(index);
  return bytes;
}

function sameKey(current: ArrayBuffer | null, wanted: Uint8Array): boolean {
  // Some browsers do not expose the key; trust the subscription then.
  if (!current) return true;
  const bytes = new Uint8Array(current);
  return bytes.length === wanted.length && bytes.every((byte, index) => byte === wanted[index]);
}

function permissionError(permission: NotificationPermission): Error {
  return new Error(
    permission === "denied"
      ? t("push.error.blocked")
      : t("push.error.notAllowed"),
  );
}

/**
 * Turns push on for this browser. Call it straight from a click: the browser
 * asks for notification permission first, while the click still counts.
 * With current, its label and routing carry over (a renewed subscription);
 * otherwise the device starts with the default events.
 */
export async function enablePush(options: {
  current?: PushDevice | null;
}): Promise<PushDevice> {
  const availability = pushAvailability();
  if (availability !== "available") throw new Error(pushUnavailableReason(availability));
  let permission = Notification.permission;
  if (permission === "default") permission = await Notification.requestPermission();
  setState({ permission });
  if (permission !== "granted") throw permissionError(permission);
  const registration = await readyRegistration();
  // The admin may have switched offline while permission was pending.
  const info = await getPush();
  if (info.offline) throw new Error(t("error.network_offline"));
  if (!info.public_key) throw new Error(t("push.error.noKey"));
  const key = base64UrlToBytes(info.public_key);
  let subscription = await registration.pushManager.getSubscription();
  if (subscription && !sameKey(subscription.options.applicationServerKey, key)) {
    // Made for another server key (the key was rotated): it cannot work.
    await subscription.unsubscribe().catch(() => false);
    subscription = null;
  }
  subscription ??= await registration.pushManager.subscribe({
    userVisibleOnly: true,
    applicationServerKey: key,
  });

  const json = subscription.toJSON();
  const p256dh = json.keys?.p256dh;
  const auth = json.keys?.auth;
  if (!json.endpoint || !p256dh || !auth) {
    throw new Error(t("push.error.noSubscriptionKeys"));
  }
  const current = options.current;
  const input: PushSubscribeInput = {
    endpoint: json.endpoint,
    keys: { p256dh, auth },
    label: current?.label || pushDeviceLabel(),
    events: current?.events ?? [...DEFAULT_PUSH_EVENTS],
  };
  if (current) {
    input.projects = current.projects;
    input.digest = current.digest;
    input.ignore_quiet_hours = current.ignore_quiet_hours;
    // A new endpoint replaces the old device instead of adding a second.
    input.replaces = current.id;
  }
  const device = await subscribePush(input);
  storeDeviceId(device.id);
  setState({ endpoint: json.endpoint });
  return device;
}

/**
 * Turns push off: the server forgets the device first (so a failure leaves
 * both sides as they were), then the browser drops its subscription.
 */
export async function disablePush(deviceId: string | null = state.deviceId): Promise<void> {
  if (deviceId) {
    try {
      await deletePushDevice(deviceId);
    } catch (error) {
      if (!(error instanceof ApiError && error.status === 404)) throw error;
    }
  }
  try {
    // Unsubscribing can contact the browser's push service. The server
    // can still forget the device locally while offline.
    if (!(await getPush()).offline) {
      const registration = await currentRegistration();
      const subscription = await registration?.pushManager.getSubscription();
      await subscription?.unsubscribe();
    }
  } catch {
    // The server no longer sends to it either way.
  }
  storeDeviceId(null);
  await refreshPushLocal();
}
