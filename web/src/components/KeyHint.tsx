import type { ReactNode } from "react";
import { Kbd } from "@astryxdesign/core/Kbd";

/* Glyphs and words the panel writes, as Kbd key names. Kbd draws each key
   for the reader's platform (mod is ⌘ on a Mac, Ctrl elsewhere). */
const KEY_NAMES: Record<string, string> = {
  "⌘": "mod",
  cmd: "mod",
  ctrl: "mod",
  "↵": "enter",
  enter: "enter",
  return: "enter",
  esc: "escape",
  escape: "escape",
  "↑": "up",
  "↓": "down",
  "←": "left",
  "→": "right",
  shift: "shift",
  alt: "alt",
  tab: "tab",
  "+": "plus",
};

/** "Ctrl ↵", "⌘↵", "Shift" or "j" as a Kbd keys string ("mod+enter"). */
export function toKbdKeys(text: string): string {
  const parts: string[] = [];
  for (const word of text.trim().split(/[\s+]+/)) {
    if (!word) continue;
    const named = KEY_NAMES[word.toLowerCase()];
    if (named) {
      parts.push(named);
      continue;
    }
    // A run of glyphs ("⌘↵") is one key each; a plain word is one key.
    const glyphs = Array.from(word);
    if (glyphs.length > 1 && glyphs.every((glyph) => KEY_NAMES[glyph])) {
      parts.push(...glyphs.map((glyph) => KEY_NAMES[glyph]));
    } else {
      parts.push(word);
    }
  }
  return parts.join("+");
}

/**
 * A keyboard shortcut, as Astryx Kbd. Pass `keys` in Kbd's syntax
 * ("mod+k", "shift+j"), or the text the panel always wrote as children
 * ("Ctrl K", "↵", "esc").
 */
export function KeyHint({
  keys,
  children,
  className,
}: {
  keys?: string;
  children?: ReactNode;
  className?: string;
}): ReactNode {
  const resolved = keys ?? (typeof children === "string" ? toKbdKeys(children) : "");
  if (!resolved) return null;
  return <Kbd keys={resolved} className={className ? `key-hint ${className}` : "key-hint"} />;
}
