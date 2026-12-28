import { useCallback, useEffect, useState, useSyncExternalStore } from "react";

/**
 * Colour theme. The preference ("system", "light" or "dark") lives in
 * localStorage; the resolved theme is written to `data-theme` on <html>.
 * index.html applies the same logic inline before first paint, so the page
 * never flashes the wrong panel. Keep the two in step.
 */

export type ThemePreference = "system" | "light" | "dark";
export type ResolvedTheme = "light" | "dark";

const STORAGE_KEY = "platform.theme";
const CHANGE_EVENT = "platform:theme";
const LIGHT_QUERY = "(prefers-color-scheme: light)";

/* The browser chrome colour per theme: the page background in dark and
   light mode. */
const CHROME: Record<ResolvedTheme, string> = { dark: "#0b1d3a", light: "#e6ebf1" };

export function readThemePreference(): ThemePreference {
  try {
    const stored = window.localStorage.getItem(STORAGE_KEY);
    if (stored === "light" || stored === "dark" || stored === "system") return stored;
  } catch {
    // Storage can be unavailable in privacy modes; fall back to the system.
  }
  return "system";
}

function systemTheme(): ResolvedTheme {
  return typeof window !== "undefined" && window.matchMedia?.(LIGHT_QUERY).matches
    ? "light"
    : "dark";
}

export function resolveTheme(preference: ThemePreference): ResolvedTheme {
  return preference === "system" ? systemTheme() : preference;
}

function applyTheme(theme: ResolvedTheme): void {
  const root = document.documentElement;
  root.dataset.theme = theme;
  document
    .querySelector<HTMLMetaElement>('meta[name="theme-color"]')
    ?.setAttribute("content", CHROME[theme]);
}

export function setThemePreference(preference: ThemePreference): void {
  try {
    if (preference === "system") window.localStorage.removeItem(STORAGE_KEY);
    else window.localStorage.setItem(STORAGE_KEY, preference);
  } catch {
    // The choice still applies for this page load.
  }
  applyTheme(resolveTheme(preference));
  window.dispatchEvent(new CustomEvent<ThemePreference>(CHANGE_EVENT, { detail: preference }));
}

export function useTheme(): {
  preference: ThemePreference;
  resolved: ResolvedTheme;
  setPreference: (preference: ThemePreference) => void;
  toggle: () => void;
} {
  const [preference, setPreferenceState] = useState<ThemePreference>(readThemePreference);
  const [resolved, setResolved] = useState<ResolvedTheme>(() => resolveTheme(readThemePreference()));

  useEffect(() => {
    const onChange = (event: Event) => {
      const next = (event as CustomEvent<ThemePreference>).detail ?? readThemePreference();
      setPreferenceState(next);
      setResolved(resolveTheme(next));
    };
    window.addEventListener(CHANGE_EVENT, onChange);
    return () => window.removeEventListener(CHANGE_EVENT, onChange);
  }, []);

  // Follow the operating system while the preference is "system".
  useEffect(() => {
    if (preference !== "system" || !window.matchMedia) return;
    const query = window.matchMedia(LIGHT_QUERY);
    const onSystemChange = () => {
      const next = systemTheme();
      applyTheme(next);
      setResolved(next);
    };
    query.addEventListener("change", onSystemChange);
    return () => query.removeEventListener("change", onSystemChange);
  }, [preference]);

  const setPreference = useCallback((next: ThemePreference) => setThemePreference(next), []);
  const toggle = useCallback(
    () => setThemePreference(resolveTheme(readThemePreference()) === "dark" ? "light" : "dark"),
    [],
  );

  return { preference, resolved, setPreference, toggle };
}

function subscribeAppliedTheme(onChange: () => void): () => void {
  const observer = new MutationObserver(onChange);
  observer.observe(document.documentElement, {
    attributes: true,
    attributeFilter: ["data-theme"],
  });
  return () => observer.disconnect();
}

function readAppliedTheme(): ResolvedTheme {
  return document.documentElement.dataset.theme === "light" ? "light" : "dark";
}

/**
 * The theme currently painted on <html>, for the rare component that has to
 * hand colours to a library (Mermaid) instead of reading tokens in CSS. It
 * only observes `data-theme`; `useTheme` stays the one owner of changes.
 */
export function useAppliedTheme(): ResolvedTheme {
  return useSyncExternalStore(subscribeAppliedTheme, readAppliedTheme, () => "dark");
}
