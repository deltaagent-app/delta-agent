import type { ReactNode } from "react";
import type { ProfileSummary } from "../lib/api";
import { Link } from "../lib/router";
import { archivedAgentHref } from "../lib/namedAgents";
import { ProfileAvatar } from "./ProfileAvatar";
import { t } from "../i18n";

export function ProfileChip({
  profile,
  compact = false,
  asLink = true,
  showRole = true,
  className,
}: {
  profile: ProfileSummary;
  compact?: boolean;
  /** Set false inside another link or a button. */
  asLink?: boolean;
  showRole?: boolean;
  className?: string;
}): ReactNode {
  const content = (
    <>
      <ProfileAvatar
        emoji={profile.emoji}
        accent={profile.accent}
        name={profile.name}
        size="xs"
      />
      <span className="profile-chip__name">{profile.name}</span>
      {showRole && profile.role ? (
        <span className="profile-chip__role">{profile.role}</span>
      ) : null}
    </>
  );
  const classes = `profile-chip${compact ? " profile-chip--compact" : ""} ${
    className ?? ""
  }`;

  if (!asLink) {
    return (
      <span className={classes} title={`${profile.name}${profile.role ? ` · ${profile.role}` : ""}`}>
        {content}
      </span>
    );
  }

  return (
    <Link
      to={archivedAgentHref(profile.id)}
      className={classes}
      title={t("profileChip.open", { name: profile.role ? `${profile.name} · ${profile.role}` : profile.name })}
    >
      {content}
    </Link>
  );
}
