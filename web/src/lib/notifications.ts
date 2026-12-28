const PREFERENCE_KEY = "platform.notifications.enabled";
const PREFERENCE_EVENT = "platform:notifications-preference";

const listeners = new Set<() => void>();

function emitPreference(): void {
  for (const listener of listeners) listener();
  if (typeof window !== "undefined") {
    window.dispatchEvent(new CustomEvent(PREFERENCE_EVENT));
  }
}

export function notificationsSupported(): boolean {
  return typeof window !== "undefined" && "Notification" in window;
}

export function notificationPermission(): NotificationPermission | "unsupported" {
  if (!notificationsSupported()) return "unsupported";
  return Notification.permission;
}

/** Browser notifications are opt-in; the server flag gates them further. */
export function notificationsEnabled(): boolean {
  if (typeof window === "undefined") return false;
  try {
    return window.localStorage.getItem(PREFERENCE_KEY) === "1";
  } catch {
    return false;
  }
}

export function setNotificationsEnabled(enabled: boolean): void {
  if (typeof window === "undefined") return;
  try {
    if (enabled) window.localStorage.setItem(PREFERENCE_KEY, "1");
    else window.localStorage.removeItem(PREFERENCE_KEY);
  } catch {
    // Storage can be unavailable in privacy modes; the toggle still works for
    // this page load through the in-memory listeners below.
  }
  emitPreference();
}

export function subscribeNotifications(listener: () => void): () => void {
  listeners.add(listener);
  const onEvent = () => listener();
  if (typeof window !== "undefined") {
    window.addEventListener(PREFERENCE_EVENT, onEvent);
  }
  return () => {
    listeners.delete(listener);
    if (typeof window !== "undefined") {
      window.removeEventListener(PREFERENCE_EVENT, onEvent);
    }
  };
}

export async function requestNotificationPermission(): Promise<
  NotificationPermission | "unsupported"
> {
  if (!notificationsSupported()) return "unsupported";
  if (Notification.permission !== "default") return Notification.permission;
  try {
    return await Notification.requestPermission();
  } catch {
    return Notification.permission;
  }
}

export interface TaskNotificationOptions {
  /** Absent for a scheduled Agent run, which has no task. */
  taskId?: string;
  title: string;
  body: string;
  tag: string;
  /** Where a click goes, relative to the app ("/tasks/<id>#approval"). */
  path: string;
  /** Stays on screen until dealt with (needs input, failed). */
  urgent?: boolean;
  /**
   * A new alert under a tag that may still be shown (the task's next
   * question): the old one is closed first. A notification that replaces one
   * with its tag shows without sound or popup.
   */
  renotify?: boolean;
  onOpen: () => void;
}

/** The page notification shown per tag, for renotify without a service worker. */
const pageNotifications = new Map<string, Notification>();

/**
 * Fire a native notification. Through the service worker when one is
 * registered (Android Chrome refuses `new Notification`, and sw.js routes the
 * click), else as a page notification. Resolves false when the browser cannot
 * show one; callers stay silent so an unsupported browser never breaks the app.
 */
export async function showTaskNotification(options: TaskNotificationOptions): Promise<boolean> {
  if (!notificationsSupported() || Notification.permission !== "granted") return false;
  if (document.visibilityState === "visible") return false;

  const registration = await serviceWorkerRegistration();
  if (registration) {
    try {
      if (options.renotify) {
        for (const shown of await registration.getNotifications({ tag: options.tag })) shown.close();
      }
      await registration.showNotification(options.title, {
        body: options.body,
        tag: options.tag,
        icon: "/icon-192.png",
        badge: "/badge-96.png",
        requireInteraction: options.urgent === true,
        data: { path: options.path, task_id: options.taskId },
      });
      return true;
    } catch {
      // Fall through to a page notification.
    }
  }

  try {
    if (options.renotify) pageNotifications.get(options.tag)?.close();
    const notification = new Notification(options.title, {
      body: options.body,
      tag: options.tag,
      silent: false,
    });
    pageNotifications.set(options.tag, notification);
    notification.onclose = () => {
      if (pageNotifications.get(options.tag) === notification) pageNotifications.delete(options.tag);
    };
    notification.onclick = () => {
      try {
        window.focus();
      } catch {
        // Focusing can be refused by the browser; navigation still works.
      }
      options.onOpen();
      notification.close();
    };
    return true;
  } catch {
    return false;
  }
}

async function serviceWorkerRegistration(): Promise<ServiceWorkerRegistration | undefined> {
  if (!("serviceWorker" in navigator)) return undefined;
  try {
    const registration = await navigator.serviceWorker.getRegistration("/");
    return registration?.active ? registration : undefined;
  } catch {
    return undefined;
  }
}
