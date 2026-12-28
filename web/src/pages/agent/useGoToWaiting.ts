import { useEffect, useRef, type RefObject } from "react";
import type { ThreadNeeds, ThreadReason } from "../../lib/api";
import { taskCardId } from "../../lib/taskCards";
import { asksAboveBox, reasonsOf } from "../../lib/threadInbox";
import type { WaitingRequestsHandle } from "./WaitingRequests";

const TICK_MS = 60;
/** The page fills and jumps to its end first: this many ticks without a change of height. */
const STILL_TICKS = 3;
/** A request comes up once its task was read. */
const REQUEST_WAIT_MS = 1_500;
/** Something earlier in the conversation is drawn after it was revealed. */
const PLACE_WAIT_MS = 600;
/** Cards read their task and its request one by one: the place is held until none moved it for this long. */
const SETTLE_MS = 2_000;
const FIND_MS = 6_000;
const GIVE_UP_MS = 12_000;
const TAKES_OVER = ["wheel", "touchstart", "pointerdown", "keydown"] as const;

/**
 * Goes to what waits in a thread that was opened from the inbox, the longest
 * waiting first: a request above the message box, or the plan, change, answers,
 * failure or task card in the conversation, which carry `data-waits` or the
 * card's id. Focus goes along. The person scrolling, clicking or typing ends it.
 */
export function useGoToWaiting({ arrival, ready, needs, layout, requests, revealAll }: {
  /** Changes each time the thread is opened from the inbox; 0 when it was not. */
  arrival: number;
  /** The conversation is there. */
  ready: boolean;
  needs: ThreadNeeds | undefined;
  layout: RefObject<HTMLElement | null>;
  requests: RefObject<WaitingRequestsHandle | null>;
  /** Draws the exchanges that are left out of a long conversation. */
  revealAll: () => void;
}): void {
  const now = useRef({ needs, revealAll });
  now.current = { needs, revealAll };
  useEffect(() => {
    if (!arrival || !ready) return;
    const reasons = reasonsOf(now.current.needs);
    if (!reasons.length) return;
    const from = performance.now();
    let tried = from;
    let revealed: number | null = null;
    let height = -1;
    let still = 0;
    let place: HTMLElement | null = null;
    // Where the place was put, how high it was, and since when it stayed so.
    let put = { top: 0, height: 0, at: 0 };

    const find = ({ reason, task }: ThreadReason): HTMLElement | null =>
      (task && document.getElementById(taskCardId(task.id))) || layout.current?.querySelector<HTMLElement>(`[data-waits="${CSS.escape(reason)}"]`) || null;
    const show = (element: HTMLElement, room: number) => {
      element.scrollIntoView({ block: element.offsetHeight > room * 0.7 ? "start" : "center", behavior: "instant" });
      put = { top: element.getBoundingClientRect().top, height: element.offsetHeight, at: performance.now() };
    };
    const tick = () => {
      const page = layout.current;
      const at = performance.now();
      if (!page || at - from > GIVE_UP_MS) return stop();
      if (place?.isConnected) {
        const moved = Math.abs(place.getBoundingClientRect().top - put.top) > 1 || place.offsetHeight !== put.height;
        if (moved) show(place, page.clientHeight);
        else if (at - put.at > SETTLE_MS) stop();
        return;
      }
      if (at - from > FIND_MS) return stop();
      still = page.scrollHeight === height ? still + 1 : 0;
      height = page.scrollHeight;
      if (still < STILL_TICKS) return;
      const [first] = reasons;
      if (!first) return stop();
      if (first.task && asksAboveBox(first)) {
        if (requests.current?.show(first.task.id)) return stop();
        if (at - tried < REQUEST_WAIT_MS) return;
      }
      place = find(first);
      if (place) {
        show(place, page.clientHeight);
        if (place.contains(document.activeElement)) return;
        if (!place.hasAttribute("tabindex")) place.tabIndex = -1;
        place.focus({ preventScroll: true });
        return;
      }
      if (revealed === null) {
        // The wait for what is drawn now starts here, however long the page took so far.
        revealed = at;
        now.current.revealAll();
        return;
      }
      if (at - revealed < PLACE_WAIT_MS) return;
      reasons.shift();
      tried = at;
    };
    const timer = window.setInterval(tick, TICK_MS);
    const stop = () => {
      window.clearInterval(timer);
      for (const type of TAKES_OVER) window.removeEventListener(type, stop, true);
    };
    for (const type of TAKES_OVER) window.addEventListener(type, stop, { capture: true, passive: true });
    return stop;
  }, [arrival, ready, layout, requests]);
}
