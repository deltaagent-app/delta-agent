import type { ReactNode } from "react";
import { profileAccent, profileInitials } from "../lib/knowledge";

export type ProfileAvatarSize = "xs" | "sm" | "md" | "lg";

export function ProfileAvatar({
  emoji,
  accent,
  name,
  size = "md",
  className,
}: {
  emoji?: string;
  accent?: string;
  name: string;
  size?: ProfileAvatarSize;
  className?: string;
}): ReactNode {
  const glyph = emoji?.trim();
  return (
    <span
      className={`profile-avatar profile-avatar--${size} ${className ?? ""}`}
      data-accent={profileAccent(accent)}
      aria-hidden="true"
      title={name}
    >
      {glyph || profileInitials(name)}
    </span>
  );
}
