import type { ReactNode } from "react";

export function PersonAvatar({ name }: { name: string }): ReactNode {
  const words = name.match(/[\p{L}\p{N}][\p{L}\p{M}\p{N}]*/gu) ?? [];
  const initials = words.slice(0, 2).map((word) => Array.from(word)[0]).join("").toLocaleUpperCase();
  if (!initials) return null;
  return <span className="person-avatar" aria-hidden="true">{initials}</span>;
}
