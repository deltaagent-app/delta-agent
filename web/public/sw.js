/*
 * Delta Agent's service worker: Web Push, notification clicks and the answer
 * buttons on a needs_input push, nothing else.
 *
 * It has no fetch handler and caches nothing, so every page and asset still
 * comes from the server and the app can never be served stale. It is plain
 * JavaScript with no imports because it is served as is from web/public.
 *
 * A push carries {title, body, path, tag, event, task_id?, urgent?, dialog?};
 * path is relative to Delta Agent's origin ("/tasks/<id>#approval", "/" for a
 * digest).
 *
 * dialog is {id, actions: [{option, label}]} on a needs_input push whose
 * dialog is a simple approval. A browser that shows notification buttons
 * (Chrome on Android and desktop) gets one per action, and a tap answers from
 * the notification: POST /api/tasks/<task_id>/answer with the dialog id, which
 * the server refuses with 409 dialog_changed when the agent shows another
 * dialog now. Every outcome is shown, and every one but success opens the
 * task when tapped. iOS shows no buttons: there a tap opens the task, as
 * before.
 */
"use strict";

const ICON = "/icon-192.png";
const BADGE = "/badge-96.png";
/** The message the app shell answers by moving its router (lib/push.ts). */
const NAVIGATE = "platform:navigate";
/** How long an open tab has to say it moved before it is reloaded instead. */
const NAVIGATE_ACK_MS = 1500;
/** An answer button's action id is this prefix and the option's index. */
const ANSWER_ACTION = "answer:";
/** How long the "Answered" notice stays before it closes itself. */
const ANSWERED_NOTICE_MS = 4000;

self.addEventListener("install", () => {
  // Nothing to precache: take over at once so a click can reach open tabs.
  self.skipWaiting();
});

self.addEventListener("activate", (event) => {
  event.waitUntil(self.clients.claim());
});

self.addEventListener("push", (event) => {
  event.waitUntil(showPush(event.data));
});

self.addEventListener("notificationclick", (event) => {
  event.notification.close();
  const data = event.notification.data || {};
  const choice = chosenAnswer(event.action, data);
  event.waitUntil(choice ? answer(data, choice) : openPath(safePath(data.path)));
});

self.addEventListener("pushsubscriptionchange", (event) => {
  event.waitUntil(renewSubscription(event));
});

function text(value) {
  return typeof value === "string" ? value.trim() : "";
}

/** A same-origin path, never a URL to somewhere else. */
function safePath(value) {
  const path = text(value);
  return path.startsWith("/") && !path.startsWith("//") ? path : "/";
}

function readPayload(data) {
  if (!data) return null;
  try {
    const value = data.json();
    return value && typeof value === "object" ? value : null;
  } catch (_error) {
    return null;
  }
}

/**
 * Every push shows a notification: browsers revoke the subscription of a
 * worker that receives pushes silently. One that cannot be read still says
 * something happened.
 */
function showPush(data) {
  const payload = readPayload(data);
  const title = text(payload && payload.title) || "Delta Agent";
  const tag = text(payload && payload.tag) || "platform";
  const body = payload
    ? text(payload.body)
    : "Something on Delta Agent changed. Open it to see what.";
  const answers = answerButtons(payload);
  const options = {
    body,
    tag,
    // A tag replaces the notification before it; renotify still alerts.
    renotify: true,
    requireInteraction: Boolean(payload && payload.urgent === true),
    icon: ICON,
    badge: BADGE,
    timestamp: Date.now(),
    data: {
      path: safePath(payload && payload.path),
      event: text(payload && payload.event),
      task_id: text(payload && payload.task_id),
      tag,
      title,
      dialog_id: answers ? answers.id : "",
      answers: answers ? answers.actions : [],
    },
  };
  if (answers) {
    options.actions = answers.actions.map((choice) => ({
      action: ANSWER_ACTION + choice.option,
      title: choice.label,
    }));
  }
  return self.registration.showNotification(title, options);
}

/** How many buttons this browser shows on a notification; 0 on iOS. */
function maxActions() {
  const Notice = self.Notification;
  return Notice && typeof Notice.maxActions === "number" ? Notice.maxActions : 0;
}

/**
 * The answer buttons of a push, or null: a task, a dialog id and at most
 * maxActions labelled options. A browser that shows fewer buttons than the
 * push offers gets none, so "Yes" is never offered without "No".
 */
function answerButtons(payload) {
  const dialog = payload && payload.dialog;
  if (!dialog || typeof dialog !== "object" || !text(payload.task_id)) return null;
  const id = text(dialog.id);
  const offered = Array.isArray(dialog.actions) ? dialog.actions : [];
  if (!id || offered.length === 0 || offered.length > maxActions()) return null;
  const actions = [];
  for (const entry of offered) {
    const option = entry && entry.option;
    const label = text(entry && entry.label);
    if (!Number.isInteger(option) || option < 0 || !label) return null;
    actions.push({ option, label });
  }
  return { id, actions };
}

/** The answer a notification button stands for, or null for a plain tap. */
function chosenAnswer(action, data) {
  const id = text(action);
  if (!id.startsWith(ANSWER_ACTION) || !text(data.task_id) || !text(data.dialog_id)) return null;
  const answers = Array.isArray(data.answers) ? data.answers : [];
  return answers.find((choice) => ANSWER_ACTION + choice.option === id) || null;
}

/**
 * Answers the dialog a push showed with the chosen option, then says how it
 * went in a notification of the same tag. The fetch is same-origin, so it
 * carries the sign-in cookie. Nothing is retried: a refused answer leaves a
 * notice that opens the task, where the human sees what the agent asks now.
 */
async function answer(data, choice) {
  const label = choice.label;
  let response;
  try {
    response = await fetch(`/api/tasks/${encodeURIComponent(data.task_id)}/answer`, {
      method: "POST",
      credentials: "same-origin",
      headers: { "Content-Type": "application/json", Accept: "application/json" },
      body: JSON.stringify({ dialog_id: data.dialog_id, option: choice.option }),
    });
  } catch (_error) {
    await showOutcome(data, {
      title: "Not answered: Delta Agent is out of reach",
      body: `“${label}” was not sent. Open the task to answer it there.`,
    });
    return;
  }
  if (response.ok) {
    await showAnswered(data, label);
    return;
  }
  const error = await readError(response);
  if (response.status === 409 && error.code === "dialog_changed") {
    await showOutcome(data, {
      title: "Not answered: the question changed",
      body: `The agent asks something else now, so “${label}” was not sent. Open the task to see the new question.`,
    });
    return;
  }
  if (response.status === 401) {
    await showOutcome(data, {
      title: "Not answered: sign in again",
      body: `Delta Agent needs you to sign in before “${label}” can be sent. Open it to sign in and answer.`,
    });
    return;
  }
  const reason = error.message
    ? sentence(error.message)
    : `Delta Agent returned HTTP ${response.status}.`;
  await showOutcome(data, {
    title: "Not answered",
    body: `${reason} “${label}” was not sent; open the task to answer.`,
  });
}

/** The {code, message} of an API error body; empty strings when unreadable. */
async function readError(response) {
  try {
    const body = await response.json();
    const error = (body && body.error) || {};
    return { code: text(error.code), message: text(error.message) };
  } catch (_error) {
    return { code: "", message: "" };
  }
}

/** "the agent is busy" → "The agent is busy." */
function sentence(value) {
  const line = text(value);
  if (!line) return "";
  const head = line.charAt(0).toUpperCase() + line.slice(1);
  return /[.!?]$/.test(head) ? head : `${head}.`;
}

/** The task title of a push headline: "Needs input · Fix login" → "Fix login". */
function taskTitle(data) {
  const title = text(data.title);
  const cut = title.indexOf(" · ");
  return cut >= 0 ? title.slice(cut + 3) : title;
}

/**
 * A notice about an answer, in place of the push it answered. It has no
 * buttons, so a tap opens the task. A refusal stays until it is seen.
 */
function showOutcome(data, { title, body, quiet = false, stamp = "" }) {
  return self.registration.showNotification(title, {
    body,
    tag: text(data.tag) || "platform",
    renotify: false,
    silent: quiet,
    requireInteraction: !quiet,
    icon: ICON,
    badge: BADGE,
    timestamp: Date.now(),
    data: {
      path: safePath(data.path),
      event: text(data.event),
      task_id: text(data.task_id),
      answered: stamp,
    },
  });
}

/** Confirms a sent answer quietly, then takes the confirmation away. */
async function showAnswered(data, label) {
  const stamp = `${Date.now()}-${Math.random()}`;
  const title = taskTitle(data);
  await showOutcome(data, {
    title: `Answered: ${label}`,
    body: title ? `Sent to the agent on “${title}”.` : "Sent to the agent.",
    quiet: true,
    stamp,
  });
  await new Promise((resolve) => setTimeout(resolve, ANSWERED_NOTICE_MS));
  const shown = await self.registration.getNotifications({ tag: text(data.tag) || "platform" });
  for (const notification of shown) {
    // A newer push may have taken the tag meanwhile: close only this one.
    if (notification.data && notification.data.answered === stamp) notification.close();
  }
}

/**
 * Brings Delta Agent to the front on path: an open tab moves with its own router
 * (no reload), a tab that does not answer is navigated, and with no tab open
 * a new window opens.
 */
async function openPath(path) {
  const url = new URL(path, self.registration.scope).href;
  const origin = self.location.origin;
  const windows = await self.clients.matchAll({ type: "window", includeUncontrolled: true });
  const open = windows.filter((client) => {
    try {
      return new URL(client.url).origin === origin;
    } catch (_error) {
      return false;
    }
  });
  const client = open.find((candidate) => candidate.focused) || open[0];
  if (!client) {
    await self.clients.openWindow(url);
    return;
  }
  let target = client;
  try {
    target = (await client.focus()) || client;
  } catch (_error) {
    // Focus can be refused; moving the tab still helps.
  }
  if (await askToNavigate(target, path)) return;
  if (target.url === url) return;
  try {
    if (await target.navigate(url)) return;
  } catch (_error) {
    // navigate() needs a tab this worker controls.
  }
  await self.clients.openWindow(url);
}

/** Asks the app shell to route to path; true once it says it did. */
function askToNavigate(client, path) {
  return new Promise((resolve) => {
    const channel = new MessageChannel();
    const timer = setTimeout(() => resolve(false), NAVIGATE_ACK_MS);
    channel.port1.onmessage = (event) => {
      clearTimeout(timer);
      resolve(Boolean(event.data && event.data.ok));
    };
    try {
      client.postMessage({ type: NAVIGATE, path }, [channel.port2]);
    } catch (_error) {
      clearTimeout(timer);
      resolve(false);
    }
  });
}

/**
 * The push service replaced or expired the subscription: subscribe again
 * with the same server key and register the new endpoint. Naming the old
 * endpoint lets the server move the device's name and routing over and drop
 * the old device. The fetch is same-origin, so it carries the sign-in cookie.
 */
async function renewSubscription(event) {
  const old = event.oldSubscription || null;
  let subscription = event.newSubscription || null;
  if (!subscription) {
    // Check the server's live offline policy before contacting a push service.
    const key = await serverKey();
    if (!key) return;
    subscription = await self.registration.pushManager.subscribe({
      userVisibleOnly: true,
      applicationServerKey: key,
    });
  }
  const json = subscription.toJSON();
  if (!json.endpoint || !json.keys) return;
  const body = { endpoint: json.endpoint, keys: json.keys };
  if (old && old.endpoint) body.replaces = old.endpoint;
  else body.label = deviceLabel();
  await fetch("/api/push/devices", {
    method: "POST",
    credentials: "same-origin",
    headers: { "Content-Type": "application/json", Accept: "application/json" },
    body: JSON.stringify(body),
  });
}

/** GET /api/push's VAPID key, as the bytes subscribe() takes. */
async function serverKey() {
  try {
    const response = await fetch("/api/push", {
      credentials: "same-origin",
      headers: { Accept: "application/json" },
    });
    if (!response.ok) return null;
    const info = await response.json();
    if (info?.offline) return null;
    const key = text(info && info.public_key);
    if (!key) return null;
    const base64 = key.replace(/-/g, "+").replace(/_/g, "/");
    const raw = atob(base64 + "=".repeat((4 - (base64.length % 4)) % 4));
    return Uint8Array.from(raw, (char) => char.charCodeAt(0));
  } catch (_error) {
    return null;
  }
}

/** "iPhone · Safari": the same naming as lib/push.ts pushDeviceLabel. */
function deviceLabel() {
  const ua = (self.navigator && self.navigator.userAgent) || "";
  const device = /iPhone/.test(ua)
    ? "iPhone"
    : /iPad/.test(ua)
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
                : "Browser";
  const browser = /EdgA?\/|EdgiOS\//.test(ua)
    ? "Edge"
    : /SamsungBrowser\//.test(ua)
      ? "Samsung Internet"
      : /OPR\/|OPiOS\//.test(ua)
        ? "Opera"
        : /Firefox\/|FxiOS\//.test(ua)
          ? "Firefox"
          : /CriOS\/|Chrome\/|Chromium\//.test(ua)
            ? "Chrome"
            : /AppleWebKit\//.test(ua)
              ? "Safari"
              : "";
  return browser ? `${device} · ${browser}` : device;
}
