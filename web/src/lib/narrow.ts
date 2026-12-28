import { useSyncExternalStore } from "react";

/* The width under which Agent mode has one column: the inbox is a page of its
   own and a thread fills the screen (styles/agent.css uses the same). */
const QUERY = "(max-width: 860px)";

function subscribe(changed: () => void): () => void {
  const query = window.matchMedia(QUERY);
  query.addEventListener("change", changed);
  return () => query.removeEventListener("change", changed);
}

export function useNarrowAgent(): boolean {
  return useSyncExternalStore(subscribe, () => window.matchMedia(QUERY).matches, () => false);
}
