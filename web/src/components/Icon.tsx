import type { ReactNode } from "react";

export type IconName =
  | "globe"
  | "dashboard"
  | "subtask"
  | "tasks"
  | "agents"
  | "library"
  | "pin"
  | "archive"
  | "settings"
  | "plus"
  | "minus"
  | "expand"
  | "help"
  | "terminal"
  | "copy"
  | "stop"
  | "pause"
  | "play"
  | "retry"
  | "check"
  | "close"
  | "search"
  | "chevron-down"
  | "chevron-up"
  | "chevron-right"
  | "arrow-left"
  | "arrow-right"
  | "arrow-down"
  | "send"
  | "warning"
  | "clock"
  | "kebab"
  | "branch"
  | "merge"
  | "trash"
  | "edit"
  | "bell"
  | "queue"
  | "folder"
  | "file"
  | "import"
  | "checklist"
  | "sparkles"
  | "artifacts"
  | "external"
  | "sun"
  | "moon"
  | "info"
  | "lightbulb"
  | "octagon"
  | "quote"
  | "diagram"
  | "image"
  | "issues"
  | "board"
  | "list"
  | "inbox"
  | "link"
  | "unlink"
  | "insights"
  | "pull-request"
  | "comment"
  | "plug"
  | "key"
  | "user"
  | "cloud"
  | "card"
  | "book"
  | "browser"
  | "toolbox"
  | "channel"
  | "paperclip"
  | "volume";

const paths: Record<IconName, ReactNode> = {
  paperclip: (
    <path d="m19.5 11.4-7.6 7.6a5 5 0 0 1-7.07-7.07l7.95-7.95a3.33 3.33 0 0 1 4.71 4.71l-7.95 7.95a1.67 1.67 0 0 1-2.36-2.36l7.24-7.24" />
  ),
  cloud: (
    <path d="M7.25 18.5A3.75 3.75 0 0 1 6.9 11.02a5.5 5.5 0 0 1 10.7-1A4.25 4.25 0 0 1 17.25 18.5Z" />
  ),
  card: (
    <>
      <rect x="3" y="5.5" width="18" height="13" rx="2" />
      <path d="M3 9.5h18M6.5 15h3.5" />
    </>
  ),
  book: (
    <>
      <path d="M12 6.5C10.3 5.3 8 4.75 4 4.75v13.5c4 0 6.3.55 8 1.75 1.7-1.2 4-1.75 8-1.75V4.75c-4 0-6.3.55-8 1.75Z" />
      <path d="M12 6.5V20" />
    </>
  ),
  browser: (
    <>
      <rect x="3" y="4" width="18" height="16" rx="2" />
      <path d="M3 8.5h18" />
      <path d="M10.5 11.5v5.5l4.5-2.75Z" />
    </>
  ),
  toolbox: (
    <>
      <rect x="3" y="8" width="18" height="12" rx="1.8" />
      <path d="M9 8V5.8a1.3 1.3 0 0 1 1.3-1.3h3.4A1.3 1.3 0 0 1 15 5.8V8" />
      <path d="M3 13h18M10.5 13v2h3v-2" />
    </>
  ),
  channel: (
    <>
      <path d="M6.5 4h11A2.5 2.5 0 0 1 20 6.5v8a2.5 2.5 0 0 1-2.5 2.5H11l-4 3.5V17h-.5A2.5 2.5 0 0 1 4 14.5v-8A2.5 2.5 0 0 1 6.5 4Z" />
      <path d="m10.6 7.5-1 6.5M14.6 7.5l-1 6.5M8.4 9.6h7.6M8 12h7.6" />
    </>
  ),
  insights: (
    <>
      <path d="M4 4v15.5A.5.5 0 0 0 4.5 20H20" />
      <path d="M8.5 16v-4M12.5 16V8M16.5 16v-6" />
    </>
  ),
  issues: (
    <>
      <rect x="3.5" y="3.5" width="17" height="17" rx="2.5" />
      <path d="m8 12.2 2.6 2.6L16 9.4" />
    </>
  ),
  board: (
    <>
      <rect x="3" y="4" width="5" height="16" rx="1.2" />
      <rect x="9.5" y="4" width="5" height="11" rx="1.2" />
      <rect x="16" y="4" width="5" height="7" rx="1.2" />
    </>
  ),
  list: <path d="M4 6.5h16M4 12h16M4 17.5h16" />,
  inbox: (
    <>
      <path d="M3.5 13.5 6 5.5A1.5 1.5 0 0 1 7.4 4.5h9.2A1.5 1.5 0 0 1 18 5.5l2.5 8" />
      <path d="M3.5 13.5V18a1.5 1.5 0 0 0 1.5 1.5h14a1.5 1.5 0 0 0 1.5-1.5v-4.5h-5a3 3 0 0 1-6 0Z" />
    </>
  ),
  globe: (
    <>
      <circle cx="12" cy="12" r="9" />
      <path d="M3 12h18M12 3c2.5 2.6 3.8 5.6 3.8 9s-1.3 6.4-3.8 9c-2.5-2.6-3.8-5.6-3.8-9S9.5 5.6 12 3Z" />
    </>
  ),
  link: (
    <>
      <path d="M10 14a4 4 0 0 0 5.7 0l3-3a4 4 0 0 0-5.7-5.7l-1 1" />
      <path d="M14 10a4 4 0 0 0-5.7 0l-3 3a4 4 0 0 0 5.7 5.7l1-1" />
    </>
  ),
  unlink: (
    <>
      <path d="M15.5 13.5 18.7 10.3a4 4 0 0 0-5.7-5.7L10.5 7" />
      <path d="M8.5 10.5 5.3 13.7a4 4 0 0 0 5.7 5.7l2.5-2.4" />
      <path d="M4 4l16 16" />
    </>
  ),
  sun: (
    <>
      <circle cx="12" cy="12" r="4" />
      <path d="M12 2.5v2.2M12 19.3v2.2M4.6 4.6l1.6 1.6M17.8 17.8l1.6 1.6M2.5 12h2.2M19.3 12h2.2M4.6 19.4l1.6-1.6M17.8 6.2l1.6-1.6" />
    </>
  ),
  moon: <path d="M20 14.5A8 8 0 0 1 9.5 4a8 8 0 1 0 10.5 10.5Z" />,
  info: (
    <>
      <circle cx="12" cy="12" r="9" />
      <path d="M12 11v5.5M12 7.5h.01" />
    </>
  ),
  lightbulb: (
    <>
      <path d="M9 18h6M10 21h4" />
      <path d="M12 3a6 6 0 0 0-3.6 10.8c.7.6 1.1 1.3 1.1 2.2h5c0-.9.4-1.6 1.1-2.2A6 6 0 0 0 12 3Z" />
    </>
  ),
  octagon: (
    <>
      <path d="M8.3 3h7.4L21 8.3v7.4L15.7 21H8.3L3 15.7V8.3Z" />
      <path d="M12 8v4.5M12 16h.01" />
    </>
  ),
  quote: (
    <path d="M10 7H6.5A1.5 1.5 0 0 0 5 8.5V12h5V7Zm0 5c0 3-1.5 4.5-4 5M19 7h-3.5A1.5 1.5 0 0 0 14 8.5V12h5V7Zm0 5c0 3-1.5 4.5-4 5" />
  ),
  image: (
    <>
      <rect x="3.5" y="4.5" width="17" height="15" rx="2" />
      <circle cx="9" cy="10" r="1.6" />
      <path d="m20.5 16-4.5-4.5L6 19.5" />
    </>
  ),
  diagram: (
    <>
      <rect x="3" y="3.5" width="7" height="5" rx="1" />
      <rect x="14" y="15.5" width="7" height="5" rx="1" />
      <rect x="3" y="15.5" width="7" height="5" rx="1" />
      <path d="M6.5 8.5v7M10 6h4.5a2 2 0 0 1 2 2v7.5" />
    </>
  ),
  dashboard: (
    <>
      <path d="M2.5 18h19" />
      <path d="M2.5 18l2-2.5M21.5 18l-2-2.5" />
      <path d="M7 18v-7M17 18v-7" />
      <rect x="5" y="4" width="4" height="7" rx="2" />
      <rect x="15" y="4" width="4" height="7" rx="2" />
    </>
  ),
  tasks: (
    <>
      <path d="M9 6h12M9 12h12M9 18h12" />
      <path d="M4 6h.01M4 12h.01M4 18h.01" />
    </>
  ),
  agents: (
    <>
      <circle cx="9" cy="8" r="3" />
      <path d="M3.5 20a5.5 5.5 0 0 1 11 0" />
      <circle cx="17" cy="9" r="2.2" />
      <path d="M15.2 20a4.2 4.2 0 0 1 5.8-3.9" />
    </>
  ),
  library: (
    <>
      <path d="M4 4h4.5v16H4zM10.5 4H15v16h-4.5z" />
      <path d="m18 5 3 14M8.5 8v4M12.5 8v4" />
    </>
  ),
  pin: (
    <>
      <path d="M9 4h6l-1 6 3 3H7l3-3-1-6Z" />
      <path d="M12 13v7" />
    </>
  ),
  archive: (
    <>
      <rect x="4" y="5" width="16" height="4" rx="1" />
      <path d="M6 9v10h12V9M10 13h4" />
    </>
  ),
  settings: (
    <>
      <path d="M4 21v-7M4 10V3M12 21v-9M12 8V3M20 21v-5M20 12V3" />
      <path d="M1 14h6M9 8h6M17 16h6" />
    </>
  ),
  plus: <path d="M12 5v14M5 12h14" />,
  minus: <path d="M5 12h14" />,
  expand: <path d="M14 4h6v6M20 4l-7 7M10 20H4v-6M4 20l7-7" />,
  help: (
    <>
      <circle cx="12" cy="12" r="9" />
      <path d="M9.5 9a2.6 2.6 0 0 1 5.1.5c0 1.6-2.6 1.9-2.6 3.5" />
      <path d="M12 17h.01" />
    </>
  ),
  terminal: (
    <>
      <rect x="3" y="4" width="18" height="16" rx="2" />
      <path d="m7 9 3 3-3 3M13 15h4" />
    </>
  ),
  copy: (
    <>
      <rect x="9" y="9" width="11" height="11" rx="2" />
      <path d="M5 15H4a1 1 0 0 1-1-1V4a1 1 0 0 1 1-1h10a1 1 0 0 1 1 1v1" />
    </>
  ),
  stop: <rect x="6" y="6" width="12" height="12" rx="2" />,
  volume: (
    <>
      <path d="M4 9.5h3.5L12 5.5v13l-4.5-4H4z" />
      <path d="M15.5 9a4.2 4.2 0 0 1 0 6M18.5 6.5a8 8 0 0 1 0 11" />
    </>
  ),
  pause: (
    <>
      <rect x="6.5" y="5.5" width="3.5" height="13" rx="1" />
      <rect x="14" y="5.5" width="3.5" height="13" rx="1" />
    </>
  ),
  play: <path d="M8 5.5v13l10.5-6.5z" />,
  retry: (
    <>
      <path d="M3 11a9 9 0 1 1 2.6 6.3" />
      <path d="M3 4v7h7" />
    </>
  ),
  check: <path d="m4.5 12.5 5 5L20 6.5" />,
  close: <path d="M6 6l12 12M18 6 6 18" />,
  search: (
    <>
      <circle cx="11" cy="11" r="7" />
      <path d="m20 20-4-4" />
    </>
  ),
  "chevron-down": <path d="m6 9 6 6 6-6" />,
  "chevron-up": <path d="m6 15 6-6 6 6" />,
  "chevron-right": <path d="m9 6 6 6-6 6" />,
  "arrow-left": <path d="M19 12H5m0 0 7 7m-7-7 7-7" />,
  "arrow-right": <path d="M5 12h14m0 0-7-7m7 7-7 7" />,
  "arrow-down": <path d="M12 5v14m0 0 6-6m-6 6-6-6" />,
  // Delegated from the task above: a corner arrow down and to the right.
  subtask: <path d="M6 4v8a4 4 0 0 0 4 4h9m0 0-4-4m4 4-4 4" />,
  send: <path d="M4 12 20 4l-4 16-4.5-6.5L4 12Z" />,
  warning: (
    <>
      <path d="M10.3 3.9 2.4 18a2 2 0 0 0 1.7 3h15.8a2 2 0 0 0 1.7-3L13.7 3.9a2 2 0 0 0-3.4 0Z" />
      <path d="M12 9v4M12 17h.01" />
    </>
  ),
  clock: (
    <>
      <circle cx="12" cy="12" r="9" />
      <path d="M12 7v5l3 2" />
    </>
  ),
  kebab: (
    <>
      <circle cx="5" cy="12" r="1" />
      <circle cx="12" cy="12" r="1" />
      <circle cx="19" cy="12" r="1" />
    </>
  ),
  branch: (
    <>
      <circle cx="6" cy="5" r="2.2" />
      <circle cx="6" cy="19" r="2.2" />
      <circle cx="18" cy="7" r="2.2" />
      <path d="M6 7.2v9.6M8.2 7h5.6a2 2 0 0 1 2 2v0" />
    </>
  ),
  "pull-request": (
    <>
      <circle cx="6" cy="5" r="2.2" />
      <circle cx="6" cy="19" r="2.2" />
      <circle cx="18" cy="19" r="2.2" />
      <path d="M6 7.2v9.6M18 16.8V10a3 3 0 0 0-3-3h-4.5" />
      <path d="m12.5 4.5-2.5 2.5 2.5 2.5" />
    </>
  ),
  plug: (
    <>
      <path d="M9 3.5v4M15 3.5v4" />
      <path d="M6.5 7.5h11v3a5.5 5.5 0 0 1-11 0v-3Z" />
      <path d="M12 16v4.5" />
    </>
  ),
  user: (
    <>
      <circle cx="12" cy="8" r="3.5" />
      <path d="M5 20a7 7 0 0 1 14 0" />
    </>
  ),
  key: (
    <>
      <circle cx="8" cy="15" r="3.5" />
      <path d="m10.5 12.5 8-8M15.5 7.5l2.5 2.5M13.5 9.5l2 2" />
    </>
  ),
  comment: (
    <path d="M5.5 4.5h13A1.5 1.5 0 0 1 20 6v9a1.5 1.5 0 0 1-1.5 1.5H11L6.5 20v-3.5h-1A1.5 1.5 0 0 1 4 15V6a1.5 1.5 0 0 1 1.5-1.5Z" />
  ),
  merge: (
    <>
      <circle cx="6" cy="5" r="2.2" />
      <circle cx="6" cy="19" r="2.2" />
      <circle cx="18" cy="12" r="2.2" />
      <path d="M6 7.2v9.6M8.2 5h3.3a4 4 0 0 1 4 4v1M8.2 19h3.3a4 4 0 0 0 4-4v-1" />
    </>
  ),
  trash: (
    <>
      <path d="M4 7h16M9 7V4h6v3M6 7l1 13h10l1-13" />
      <path d="M10 11v5M14 11v5" />
    </>
  ),
  edit: (
    <>
      <path d="M4 20h4L19 9l-4-4L4 16v4Z" />
      <path d="m13.5 6.5 4 4" />
    </>
  ),
  bell: (
    <>
      <path d="M6 9a6 6 0 1 1 12 0c0 4 1.5 5.5 1.5 5.5h-15S6 13 6 9Z" />
      <path d="M10 19a2 2 0 0 0 4 0" />
    </>
  ),
  queue: (
    <>
      <path d="M4 6h16M4 12h10M4 18h7" />
      <circle cx="18" cy="16" r="1" />
      <circle cx="21" cy="18" r="1" />
    </>
  ),
  checklist: (
    <>
      <path d="M4 6h3M4 12h3M4 18h3" />
      <path d="m9.5 6 1.5 1.5L13.5 5" />
      <path d="m9.5 12 1.5 1.5L13.5 11" />
      <path d="m9.5 18 1.5 1.5L13.5 17" />
      <path d="M16 6h4M16 12h4M16 18h4" />
    </>
  ),
  sparkles: (
    <>
      <path d="M12 3.5 13.8 9l5.5 1.8-5.5 1.8L12 18l-1.8-5.4L4.7 10.8 10.2 9 12 3.5Z" />
      <path d="M19 16.5 19.7 19l2.4.7-2.4.7-.7 2.4-.7-2.4-2.4-.7 2.4-.7Z" />
    </>
  ),
  artifacts: (
    <>
      <rect x="3" y="5" width="13" height="15" rx="2" />
      <path d="M8 5V3.5A1.5 1.5 0 0 1 9.5 2H19a2 2 0 0 1 2 2v11.5a2 2 0 0 1-2 2h-1.5" />
      <path d="M7 9h5M7 13h5" />
    </>
  ),
  external: (
    <>
      <path d="M14 4h6v6" />
      <path d="M20 4 11 13" />
      <path d="M19 14v5a1 1 0 0 1-1 1H5a1 1 0 0 1-1-1V6a1 1 0 0 1 1-1h5" />
    </>
  ),
  folder: (
    <>
      <path d="M3 7.5A1.5 1.5 0 0 1 4.5 6h4l2 2.5h9A1.5 1.5 0 0 1 21 10v7.5A1.5 1.5 0 0 1 19.5 19h-15A1.5 1.5 0 0 1 3 17.5Z" />
      <path d="M7 13h10" />
    </>
  ),
  file: (
    <>
      <path d="M6.5 3h7.5l4.5 4.5v12A1.5 1.5 0 0 1 17 21H6.5A1.5 1.5 0 0 1 5 19.5v-15A1.5 1.5 0 0 1 6.5 3Z" />
      <path d="M13.5 3v4.5H18" />
    </>
  ),
  import: (
    <>
      <path d="M12 3v11" />
      <path d="m7.5 10 4.5 4 4.5-4" />
      <path d="M4 16v3.5A1.5 1.5 0 0 0 5.5 21h13a1.5 1.5 0 0 0 1.5-1.5V16" />
    </>
  ),
};

export function Icon({
  name,
  size = 16,
  className,
}: {
  name: IconName;
  size?: number;
  className?: string;
}): ReactNode {
  return (
    <svg
      className={className}
      width={size}
      height={size}
      viewBox="0 0 24 24"
      fill="none"
      stroke="currentColor"
      strokeWidth="1.6"
      strokeLinecap="round"
      strokeLinejoin="round"
      aria-hidden="true"
      focusable="false"
    >
      {paths[name]}
    </svg>
  );
}
