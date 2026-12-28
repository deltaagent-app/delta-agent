# App shell and page frames: AppShell, Layout and Section

Decision (2026-12-06). The app shell and the `.page__header`
frames stay plain CSS. AppShell is not adopted, Layout stays a page-area
primitive (it is already used by the dialog), and Section is not used on the
page headers or as a wrapper around the existing plates.

## What was tested

A temporary Vite route rendered Astryx `AppShell` 0.7.19 with the real
`.rail`, `.topbar`, `.page`, `.settings-layout` and settings-panel classes in
mock mode. It was checked at 1440×900, 1000×900 and 390×844, with the
document scrolled. The route and its screenshots were deleted; only this
record remains.

`AppShell` has two height modes. `height="fill"` makes `LayoutContent` the
scroller; `height="auto"` keeps the page as the scroller and makes the nav
slots sticky. The prototype used `auto`.

## AppShell: what fits and what does not

`height="auto"` does keep document scroll:

- 1440×900, `topNav` + `sideNav`: the header is 60px across the full 1440px,
  the rail is 248×840 starting at y=60, and the top bar sits at x=0. The
  document scrolls and the settings index sticks at y=86.
- 1000×900: the rail is 72×840 and still starts below the 60px header.
- 390×844: AppShell switches to its mobile drawer below the theme's `md`
  point. The rail is not inline and there is no bottom navigation.

Omitting `topNav` and putting the real `TopBar` inside the children instead
matches the current geometry almost exactly: at 1440 the rail is 248×900 at
(0,0) and the top bar is 1192×60 at x=248; at 1000 the rail is 72×900 and the
top bar is 928×60. Document scroll and the sticky rail, top bar and settings
index all keep working. So the document-scroll concern is solved by
`height="auto"`, not a blocker.

The remaining blockers are product-shaped:

- **The header slot moves the top bar over the rail.** AppShell's documented
  shape renders `topNav` above both nav and content. DESIGN.md puts the 60px
  top bar beside the 248px rail, over the main column only. Keeping that
  requires putting `TopBar` inside the content, which leaves AppShell owning
  only the rail and the main landmark.
- **There is no end slot for the files pane.** AppShell passes only header,
  start and content to its internal Layout. The files pane is a third column
  at ≥1360px (`.app-shell[data-files="open"]`). It would either become part of
  `<main>` or force an outer grid around AppShell, at which point AppShell is
  not the shell.
- **The phone navigation is a different component.** AppShell's automatic
  mobile mode is a drawer below `md` (768px by default), not the fixed bottom
  tab bar used at ≤720px. `mobileNav={false}` disables the drawer but the
  inline side nav still disappears at `md`; keeping our breakpoints means
  `mobileNav={{breakpoint: "none"}}`, which turns off the responsive
  navigation AppShell is being adopted for. The tab bar would still sit
  outside AppShell.
- **It renders its own skip link and `<main>`.** That is a small migration
  (drop ours), but it adds no capability we do not already have.

A second shape (no `topNav`, top bar in the content) is possible but only
gives a flex wrapper, a sticky rail and a `<main>` landmark; the files pane
and tab bar remain outside, and the top bar becomes part of the main
landmark. That is more markup and worse landmarks for no behaviour, so it is
not adopted.

### If `height="fill"` were ever used

The document-scroll dependencies that would have to move:

- Shell-level sticky rules: `.rail` and `.topbar` (`styles/shell.css`), and
  `.files-pane` (`styles/files.css`).
- Page sticky rules whose offsets include `--topbar-height`: `.board__side`
  (`styles/dashboard.css`) and `.settings-index` (`styles/settings.css`).
- Router scroll reset: `lib/router.tsx` calls `window.scrollTo` on navigation;
  with a `LayoutContent` scroller it must scroll that container instead.
- `TaskDetail`'s `--task-top` (`pages/TaskDetail.tsx`) is measured with
  `getBoundingClientRect().top + window.scrollY`; under fill it would count
  the header twice and must be measured against the new scrollport.
- The task page's own sticky bar, jump-to-latest dock and review bar
  (`styles/task.css`) already live in the task page's scroller; they are not
  broken by fill, but they show that the app already has a second scroll
  container by design.

The remaining sticky rules (`file-viewer__gutter`, the Insights table's first
column, the skill-picker head) stick inside their own scrollers and would not
move.

## Layout

Keep `Layout` for bounded page areas. `components/Dialog.tsx` uses it for the
scrolled body and footer, which is the intended use. The shell is not a page
area, and `.page` is already a max-width, padded block whose header is part of
document flow; wrapping either in `Layout` would add region wrappers,
padding/divider rules and a second meaning for "header" without changing
behaviour.

## Section

Section is for painted page regions, not for a page header. Its default
variant paints `--color-background-surface` with 16px padding and no border,
radius or plate edge; the existing `.settings-panel` and `.panel` plates
already carry the signal-box chrome (1px seam, 7px corners, plate edge), and
settings panels set their own 18–22px padding. Today Section can only be:

- a `variant="transparent" padding={0}` wrapper around an existing plate,
  which adds a div and changes nothing; or
- a painted section with theme-level plate chrome, which changes every
  Section on every page and duplicates `.panel`.

The unadorned `.section` groups (Automations, Branches, Insights) are not
plates either; painting them would change the page design. No current page
region gains from Section, so none is migrated. When a future page adds a new
painted region that wants Section's container/padding/divider API, use it
there and extend the `section` part of `signalBoxTheme.ts`; do not wrap an
existing `.panel` or use it for `.page__header`.

## Phone shell correction

The implementation has no horizontal rail strip: at ≤720px `.rail` is hidden
and the fixed 60px `.tabbar` (four sections plus More) is the navigation.
`DESIGN.md` and the fallback comment in `styles/task.css` still described a
strip. The bottom tab bar is the decision, and both docs now say so.
