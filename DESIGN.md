---
name: Delta Agent
description: A coding agent dashboard with Delta navy, cool paper, a teal workflow line and signal lamps for task states.
colors:
  enamel: "#0b1d3a"
  enamel-deep: "#081831"
  plate: "#112846"
  plate-raised: "#183250"
  plate-hover: "#203c59"
  well: "#07162c"
  seam: "#314966"
  seam-strong: "#55728e"
  seam-soft: "#243d59"
  lettering: "#f6f9fc"
  lettering-secondary: "#d9e3ed"
  lettering-muted: "#b3c3d4"
  lettering-faint: "#a2b4c7"
  lamp-green: "#5be09a"
  lamp-yellow: "#ffc845"
  lamp-red: "#ff7c6b"
  lamp-lunar: "#9fcdff"
  lamp-grey: "#98a5be"
  lamp-off: "#34466e"
  lamp-bezel: "#050b1a"
  on-yellow: "#ffdf9e"
  on-green: "#b2f1cd"
  on-red: "#ffc2b6"
  on-lunar: "#d3e7ff"
  proceed: "#0a8080"
  proceed-hover: "#097373"
  proceed-ink: "#ffffff"
  focus: "#73dedd"
  day-enamel: "#e6ebf1"
  day-plate: "#fdfefe"
  day-well: "#f4f7fa"
  day-seam: "#cad3df"
  day-lettering: "#0b1d3a"
  day-lettering-muted: "#4d5862"
  day-proceed: "#0a8080"
  day-focus: "#0a6e6e"
  signal-teal: "#0fa3a3"
typography:
  display:
    fontFamily: "Outfit, Inter, system-ui, sans-serif"
    fontSize: "36px"
    fontWeight: 600
    lineHeight: 1.12
    letterSpacing: "-0.045em"
  headline:
    fontFamily: "Outfit, Inter, system-ui, sans-serif"
    fontSize: "24px"
    fontWeight: 600
    lineHeight: 1.2
  title:
    fontFamily: "Outfit, Inter, system-ui, sans-serif"
    fontSize: "16px"
    fontWeight: 600
    lineHeight: 1.35
  body:
    fontFamily: "Inter, system-ui, sans-serif"
    fontSize: "15px"
    fontWeight: 400
    lineHeight: 1.55
  label:
    fontFamily: "Inter, system-ui, sans-serif"
    fontSize: "12.5px"
    fontWeight: 600
    letterSpacing: "0.085em"
  mono:
    fontFamily: "JetBrains Mono Variable, ui-monospace, monospace"
    fontSize: "0.9em"
    fontWeight: 400
rounded:
  sm: "5px"
  md: "10px"
  field: "14px"
  lg: "16px"
  pill: "999px"
spacing:
  "1": "4px"
  "2": "8px"
  "3": "12px"
  "4": "16px"
  "5": "20px"
  "6": "24px"
  "7": "28px"
  "8": "32px"
components:
  button:
    backgroundColor: "{colors.plate-raised}"
    textColor: "{colors.lettering}"
    rounded: "{rounded.pill}"
    height: "40px"
    padding: "0 16px"
  button-primary:
    backgroundColor: "{colors.proceed}"
    textColor: "{colors.proceed-ink}"
    rounded: "{rounded.pill}"
    height: "40px"
    padding: "0 16px"
  button-primary-hover:
    backgroundColor: "{colors.proceed-hover}"
  button-approve:
    backgroundColor: "{colors.proceed}"
    textColor: "{colors.proceed-ink}"
    rounded: "{rounded.pill}"
    height: "40px"
  input:
    backgroundColor: "{colors.well}"
    textColor: "{colors.lettering}"
    rounded: "{rounded.field}"
    height: "40px"
    padding: "0 13px"
  plate:
    backgroundColor: "{colors.plate}"
    rounded: "{rounded.lg}"
  nav-link-active:
    backgroundColor: "color-mix(in srgb, {colors.proceed} 34%, {colors.plate-raised})"
    textColor: "{colors.lettering}"
    rounded: "{rounded.md}"
    height: "44px"
---

# Delta Agent app design

The identity is the Delta Agent mark, navy ink, cool paper, a teal workflow
line, two typefaces and pill buttons.
The app keeps the signal box's task states, compact controls, keyboard
shortcuts and dark theme. The next decision for the operator should stand out
even when the dashboard is open beside an editor.

## Colour and identity

- In light mode use cool paper (#e6ebf1) with a broad daylight gradient,
  white panels, Delta navy (#0b1d3a) text and slate (#4d5862) supporting text.
  Dark mode uses Delta navy with progressively lighter panels. The navigation
  rail and `.theme-dark` regions always use the dark palette.
- Use signal teal (#0fa3a3) for the route and mark. Teal lettering and focus
  rings use #0a6e6e by day and #73dedd at night. Keep body text neutral.
- Give the primary action white text on a vertical #0a8080 to #097373
  gradient with a soft teal shadow. A hover lift of 1px is allowed where
  the pointer supports hover and motion is enabled.
- The logo files in `web/public` (and the website's `mark.svg`) are copies
  from the Delta Agent brand kit: replace them, never redraw them.
  `icon.svg` (the small mark on a navy tile) serves the tab, sign-in and
  setup; `mark-dark.svg` stands beside the name on the dark rail. The app
  icons are square, because the platform rounds them. Only the Android badge
  is made here: `badge.svg` is the small mark in white, rendered at 96px with
  `rsvg-convert`. The status lamp sits top right, the corner the mark leaves
  empty, in the tab and on the rail. The tab title keeps the waiting count.
- Keep `web/src/styles/tokens.css` and the Astryx pairs in
  `web/src/themes/signal-box/signalBoxTheme.ts` in sync. Rebuild and check
  the generated theme with `npm run theme:build` and `npm run theme:check`.

### Task states
Lamps keep a dark bezel in both themes, so they read as signal heads on light plates too. Text that names a state uses the `--on-*` lettering, which is pale at night and deepened by day to clear 4.5:1.
- **Running Green** (night #5be09a, day #22a55b): running and starting work, and the connection-open lamp. Waiting (a settled turn whose background shell, monitor or async agent still runs) is the same green drawn as a ring around a lit core: steady, never flashing, because nothing waits on the human.
- **Caution Yellow** (night #ffc845, day #f3b707): needs input, held at a signal. It flashes at 1.4s. Lettering #ffdf9e at night, #7a4f00 by day. It is also the selection tint and the fill of every attention count (rail badges, section counts, the pending Learnings tab), with #241a03 ink.
- **Lunar Blue** (night #9fcdff, day #4d8ff0): review, a turn settled and waiting for a human decision. Lettering #d3e7ff at night, #1d52ad by day.
- **Danger Red** (night #ff7c6b, day #e0473d): failed. Lettering #ffc2b6 at night, #a3352b by day.
- **Lamp Grey** (night #98a5be): queued, drawn hollow. Lamp Off (night #34466e, day #b4bfd0) means stopped or idle: a lamp that is present but unlit.

### Other colour roles
- **Identity colours** (`--id-*`): agent-kind marks and the accents of archived agents. They are data, not state, and have a deeper day variant.
- **Git file colours** (`--git-*`): the file tree's git status, following VS Code's editor convention so it reads at a glance: modified amber (night #e2c08d, day #774a00), added/untracked/renamed green (#73c991, #125f34), deleted red (#f0806e, #a0261a), conflict rose (#f2838f, #a31d4c), ignored Faint. They are lettering on file names and a mono status letter, never lamps or halos, and appear only in the Files pane. Each clears 4.5:1 on the pane, a hovered row and the selected row.

### Named Rules
**The Lamp Rule.** A lamp always represents state. Reserve teal for the brand, the route, focus, selection and actions.

**The One Bright Thing Rule.** On any screen, the brightest element is whatever is waiting on the human: a flashing yellow lamp, a call card, a waiting row, or the proceed button. If two things compete, one of them is wrong. A caution that is not a held agent (shared-checkout warnings) stays a plain plate with a yellow icon.

**The Waiting Wash Rule.** Rows and cards that wait on the human carry a faint wash of their lamp: needs-input rows 6% yellow, review rows 6% lunar, and the "Needs you" group head 12% yellow. A `waiting` task waits on its own background work or on the subtasks it delegated, not on the human, so it carries no wash. Finished rows step down to secondary lettering, and paused schedules sink to the ground tone with a dashed seam.

**The Lamp Halo Rule.** A lit aspect is a light source, so it carries a hot centre and spills its own colour a few pixels onto the enamel (`0 0 12px`). Hollow and unlit lamps do not. The halo is never applied to a plate or a button — it is light coming *from* a lamp, not a shadow cast *by* a plate.

## Typography

Use Outfit at weight 600 for the wordmark and headings. Track the dashboard
headline at -0.045em and headings of 24px and up at -0.035em. Below that,
tracking eases to -0.01em at 16px, so card titles keep clear word spaces.
Inter carries body text, controls and section labels. Keep JetBrains Mono
Variable for code, paths, machine output and numeric readouts.

All fonts are bundled through `@fontsource` (see `web/src/styles/fonts.ts`), because the UI ships embedded in the Go binary and makes no CDN requests.

### Hierarchy
- **Display** (600, 36px, 1.12): page titles and the dashboard headline ("Line clear · 3 agents running").
- **Headline** (600, 24px, 1.2): task titles in the task header and dialog titles.
- **Title** (600, 16px, 1.35): card, row and call-card titles.
- **Body** (400, 15px, 1.55): UI copy. Prose in conversations is capped near 72ch.
- **Label** (600, 12.5px, 0.085em tracking, uppercase, Inter): section and plate labels only, via `.section__title`, `.engraved` and `.rail__section-label`.
- **Mono** (0.9em of context): code, paths, branch names, ids, cost and duration readouts.

### Named Rules
**The Engraving Rule.** Uppercase tracked lettering is engraved into the panel. It labels a panel section and nothing else. It is never placed as an eyebrow above a heading, never used on buttons, never used for body text.

**The 12px Floor Rule.** Nothing renders below 12px (`--fs-10`). The panel is read at a glance from the side; small text is not dense, it is illegible. Body copy is 15px and the engraved label is 12.5px, because the signaller is reading this across a desk, not up close.

## Layout

- **Shell:** a 248px rail (enamel deep) beside the main column, with a 60px sticky top bar blurred over the enamel; its bell opens the notification tray, which marks unread by weight and keeps colour for the lamps. At ≤1000px the rail collapses to a 72px icon column. At ≤720px the rail is hidden: a 56px top bar (project, search, the bell, New task) sits above a fixed bottom tab bar (60px plus the safe-area inset) with four sections and More, and the footer is not shown. An open Agent thread hides that top bar for its own one-row bar. An open task hides both bars: it is a one-line title with the task's lamp, the conversation, the reply box and one bar in the tab bar's place, with back, Chat, Changes, Details, the background jobs while there are any (a lamp and a count that open the list), the one action the state asks for, and More. Terminal, Stop, Watch and the way to the app's other pages are in More, never in the bar. In both, a row of tool calls, output and thinking between two texts folds to one line, so the conversation keeps the screen. Keyboard hints are not shown there. Agent, setup and the dashboard across projects use the same rail, so the Agent and Work switch sits under the brand at one position in both modes; above 1000px the Agent thread list fills the rest of that rail.
- **Page:** max 1480px. Padding is 36px 44px 96px, tightening at 1000, 720 and 520px.
- **Dashboard:** headline, then the track diagram across the full width (8 sections, lamps and counts only at ≤760px), then a two-column board. The main column holds Needs you, Running and Queue. A sticky side column of 340–400px holds the brief box and Recently finished. It drops to one column at ≤1100.
- **Rhythm:** 4px base grid (4–32px). Sections are separated by 40px, with a 1px seam under the section head. Rows inside a plate are separated by soft seams, not gaps.

## Surfaces and shapes

Separate rows with 1px hairlines. Cards use 16px corners, fields 14px, rows
10px and small tags and keycaps 5px. Use 999px corners on action buttons.
Light panels have soft navy shadows. Use deeper shadows for menus, dialogs
and drawers. Keep the workflow diagram flat. A card for a held agent uses
a subtle state tint at its top edge with a 1px border.

## Themes

`data-theme="dark"|"light"` on `<html>` selects the palette. An inline script in `web/index.html` resolves it before first paint from `localStorage["platform.theme"]` ("light" or "dark"; absent means follow the system) and `prefers-color-scheme`, and sets the `theme-color` meta to the enamel. `web/src/lib/theme.ts` (`useTheme`) owns changes afterwards: the top bar toggle flips between light and dark, and Settings → Appearance offers System, Light and Dark. Under the day theme the night tokens are re-declared on `.rail` and on any `.theme-dark` scope, so those regions stay navy. Components read only tokens; a component never branches on the theme.

## Components

### Lamps (`.lamp`)
The atom of the system: a 10px circle in a dark bezel ring. `data-lit` adds a radial hot centre and the lamp halo, `data-hollow` draws only the ring, and `data-flash` blinks at 1.4s (steady under reduced motion). `data-status` maps the colour. Lamps appear in status pills, section heads, the connection indicator, toasts and the favicon. A section head carries its section's aspect, so the board's heads read as a row of signals.

### Buttons
Use 40px Astryx buttons (32px compact). The contextual next step, including
Approve when available, gets the primary teal treatment. Disabled primary
actions use a neutral face and faint text. Secondary buttons, including New
task in the top bar, use a raised surface. Icon-only ghost controls keep a
bare glyph. All keyboard controls have a visible 2px focus ring.

### Status pill (`.status-pill`)
A 10px lamp plus a 14px sentence-case label, with no box. Needs input flashes yellow, review is lunar, waiting is a steady green ring around a lit core, done is hollow green, queued is hollow grey, and stopped is off. Every filled aspect keeps the lamp halo, so a column of statuses scans as a column of signals.

### Plates and cards (`.panel`, `.call`, `.brief`)
A Plate background, 1px seam, 16px corners and a soft shadow. Call cards (agents waiting on you) are the peak of the board: a 50% lamp-tinted seam, a warm top band, a 24px title and a 20–22px inset, all driven by `--call-lamp`. Callouts that are cautions rather than held agents (`.callout--warning`) stay plain plates with a yellow icon.

### Inputs (`.input`)
A Well background, 1px seam, 14px corners and the well edge. Focus turns the border to the Focus colour with a soft ring. The caret is Caution Yellow at night and teal by day.

### Navigation (`.rail`)
The rail is navy enamel in both themes. Links are 44px with a muted icon and a 15px label. A section with secondary pages folds them under it behind a chevron beside the link: Bake-offs under Tasks, Pull requests under Branches, and Artifacts and Connections under Library. Folded links are 36px, indented on a neutral 1px rule (structure, never state); the list opens from the chevron or automatically on its own page, and in the 72px icon column every icon stays one tap away. The active link is a teal-lit plate (a 34% teal wash, a teal seam, a light teal icon and semibold lettering), not a coloured bar. Counts sit on mono badges; the attention badge (needs you plus review) is a yellow fill with dark ink and a soft halo; a badge that waits under a collapsed group surfaces on the parent, and moves to the child when opened. A yellow dot on the Delta Agent mark signals pending input or review. Section counts that hold work for you use the same yellow fill (`.section__count[data-tone="attention"]`, `.task-group__count[data-tone="attention"]`, and the Library's Learnings tab when proposals wait).

### Workflow diagram (`LineDiagram`)
The 2px teal line connects Queued, Starting, Running, Waiting, Needs input,
Review and Done today. Failed tasks take a dashed branch. Each section links
to its filtered list and shows the count with up to eight markers. When space
is tight the count sits above the label. On phones the link retains the label
for assistive technology while the lamp and count stay visible.

### Delegation family
A task and the subtasks it delegated read as one family wherever they meet. In the Running list each subtask hangs under its parent, indented one step per level, on a thin tree in the neutral strong seam that runs from under the parent's lamp to each child's lamp (lines are structure, never state, so they never take a lamp colour). The parent carries a family line: one 6px lamp per subtask in delegation order (a family of more than eight shows eight, open ones chosen first), then the tally ("3 subtasks: 2 running · 1 queued"). Its waiting snippet names what it waits on ("waiting on 3 subtasks"). A call card lists its subtasks under the same left rule as the agent's report, each with a 7px lamp, its title and its state; a subtask's card, queue row and finished row name the parent behind the delegation mark. The Tasks list draws the same tree within each status group, from the parent's status lamp down to each child's, with J and K moving in that order; on the stacked phone card a family's rows hang their body under the status label so the line runs clear of the text. A subtask whose parent is in another group or filtered out names it in a relation chip ("subtask of …"), so a group never gives up a row the human must see. The small family lamps keep their aspects with a 4px halo, so the parent's own lamp and any held call stay the brightest things on the board.

### Brief box (`BriefBox`)
"Brief an agent": a well textarea and a footer stating where the task will start ("Starts in ~/repo · own worktree"). The primary button reads Start when the profile carries a checkout and Continue otherwise. Ctrl/⌘ Enter submits.

## Do's and Don'ts

### Do:
- **Do** use a lamp (`.lamp` or `.status-pill`) for every task state, with the exact aspect mapping above.
- **Do** keep exactly one teal proceed button per view, chosen by the task's state. Global actions stay plain plates.
- **Do** check every new colour in both themes, and define it as a token in both theme blocks of `tokens.css` and in `signalBoxTheme.ts` (`npm run theme:build`).
- **Do** build controls from Astryx components; the panel's own conventions on top of them (an icon-only ghost button is a bare glyph, a disabled button keeps full strength, a disabled proceed face goes dark) live in `controls.css`.
- **Do** put code, paths, ids, cost and duration in JetBrains Mono, and anything typed or machine-written in a Well.
- **Do** use an engraved label (`.section__title`, `.engraved`) for panel sections, and sentence case everywhere else.
- **Do** keep text at or above 12px and every text colour at or above 4.5:1.
- **Do** light a lamp with its halo wherever the lamp means "this is live or this needs you".

### Don't:
- **Don't** use colour decoratively. No accent borders, tinted headings or gradient text. Use teal only for the roles above.
- **Don't** write a raw hex or rgba in a component stylesheet. Use a token, or `color-mix` of tokens, so both themes follow.
- **Don't** add a coloured `border-left` wider than 1px to mark state. Tint the whole border and top edge instead.
- **Don't** put the lamp halo on anything that is not a lamp — no glowing buttons, borders or cards.
- **Don't** build big-number metric tiles. Counts live in the track diagram, rail badges and sentences.
- **Don't** put uppercase eyebrow labels above headings.
- **Don't** use pure black for body text. Use Delta navy on light surfaces.
- **Don't** use emoji as interface icons. The emoji of an archived agent are user data and are allowed in avatars.
- **Don't** draw a third-party logo in its brand colours. A service's logo (the connection catalogue) takes the ink colour like any other icon.
