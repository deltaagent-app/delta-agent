# Translations and regional formats

The panel is written in English, which is the source locale. It is built so
that other languages can be added as catalogues. Dates, numbers, durations
and costs already follow the browser's region. This guide covers how both
work, how to translate the panel, and how to extract a page's strings.

**Status.** Every page, the shell (rail, tab bar, command palette, sign-in,
setup wizard) and the shared labels in `lib/format.ts` and `lib/api.ts` are
extracted, and so is the text the server words for a
person (see [Text the server words](#text-the-server-words)).
Delta Agent has no translations yet, so the language is still chosen by the
browser or the `platform.locale` override. A language picker in Settings
waits for the first translation.

Some English still reaches the screen, by decision:

- **Raw errors.** The message of an API error (`{detail}` after a translated
  lead-in such as "Could not save the task:"), a check's `detail`, a diff or
  key-file error, an agent CLI's own output: these are Go error chains or
  another program's words, often with paths and ids. They stay as written,
  behind a translated lead-in, and the plain-words `hint` beside a raw error
  is translated (`server.hint.*`). Wording each error at its source would
  touch hundreds of call sites for text that is mostly a diagnosis for
  whoever fixes it.
- **Values.** Product and CLI names, commands, paths, versions, branch
  names, model ids, account labels, a task's title (a bake-off contender's
  stored title is data: the comparison column words it afresh), and in the
  connection catalogue a method's `description` (the connection's default
  description: agents read it in every task's context and a person may edit
  it), its `requires` (program names, inside the panel's own "Needs
  {requires}.") and every `placeholder` (example values such as `glpat-…`).
  A connection form the server refuses answers with an English API error,
  like any other.
- **Text written for an agent**, not a person: the review and check-failure
  messages a task is sent (`lib/review.ts`), the attached-images block of a
  brief (`lib/images.ts`, which must match `internal/orchestrator`), the
  composed context and the built-in skills, and what the server tells an
  agent in reply to its blocks.
- **Doctor's command line.** `delta-agent doctor` prints English; the same
  checks in Settings › Health are translated, the probes that start
  containers included. Log file contents and the diagnostics file a person
  sends with a report stay English too. A check whose title is a name (git,
  an agent, `gh (GitHub)`) keeps the name. Inside a translated sentence a
  value that is words is a message of its own (an isolation risk, a sign-in
  method, a sign-in detail, a task-scope reason, how a container reaches the
  listener, where a project's image comes from, a project's devcontainer
  note, what a built image's features ask for); a raw error, a path, an
  image or host name, a size or date the server formatted stay as the server
  wrote them. Fact labels are the panel's own (`health.fact.*`).

Two catalogues the panel keeps its own copy of: each module's label,
description and agents note (`modules.*`, `lib/modules.ts`) and each
permission mode's label and summary (`permissionModeField.*`). It falls back
to the server's text for an entry it does not know. Keep
`internal/modules/modules.go` and `permissionLabels` in
`internal/orchestrator/permissions.go` in step with `en.json`.

## How the panel picks a language and a format

All of this lives in `web/src/i18n/` (`locale.ts`, `index.tsx`):

- **UI locale.** This is the catalogue the panel speaks. Delta Agent takes the
  first language in the browser's list (`navigator.languages`) that has a
  catalogue in `web/src/i18n/messages/`. A request matches its exact tag
  first, then a shorter form (`nl-BE` asks for `nl`), then another region of
  the same language (`pt-BR` takes `pt-PT`). With no match, the panel is in
  English.
- **Format locale.** Every `Intl` formatter uses this locale: dates, relative
  times ("5m ago"), numbers, percentages, durations and costs. It is the UI's
  language in the browser's region, so a word inside a date never comes out
  in a different language from the text around it. Separators, the order of
  day and month, and the 12- or 24-hour clock still follow where the person
  is. A Dutch browser on the English catalogue formats as `en-NL`: "12 Dec,
  14:05", "1.234,5", "$198,42". When the browser already speaks the UI's
  language, the format locale is the browser's own tag, extensions included.
  When Intl has no data for the pair (`en-BR`), Delta Agent uses the UI
  language alone.
- **Costs** are always US dollars, because the server records them that way
  (`cost_usd`, `*_cents`). Only how an amount is written follows the locale,
  and money uses the same decimal and group marks as the locale's plain
  numbers. The USD limit fields (Spend limits, Project cost controls) show
  a limit with that decimal mark (`18,25` in `en-NL`) and take it or a
  point, plus the locale's group marks between whole dollars (`1.234,50`).
  A group mark must sit before a group of three digits, so `en-US` refuses
  `18,25` rather than read it as 1825 dollars (`lib/money.ts`).
- **Astryx** components get the same locale through their
  `InternationalizationProvider` (`lib/astryx.tsx`). Their built-in labels
  and dates follow it, and Astryx's own catalogue for the language is loaded
  next to Delta Agent's.
- The locale is fixed while the page is open. To change it, change the
  browser's language list, or set an override (below), then reload.

### Previewing a language, and the pseudo-locale

In the browser console, set an override and reload:

```js
localStorage.setItem("platform.locale", "nl");     // a catalogue in messages/
localStorage.setItem("platform.locale", "en-XA");  // the pseudo-locale
localStorage.removeItem("platform.locale");        // back to the browser's list
```

The pseudo-locale `en-XA` shows every extracted string accented and
bracketed: `⟦Ƥłàţƒóřɱ ðàšĥƀóàřð⟧`. Plain English on that screen is a
string that was never extracted. A bracket that is cut off is a layout that
cannot take a longer translation. Astryx's labels switch to its own pseudo
catalogue as well. Dates, numbers and names stay unaccented, because they are
values and not messages.

## Translating the panel

1. Create `web/src/i18n/messages/<tag>.json`, where `<tag>` is a BCP 47
   language tag: `nl`, `de`, `pt-BR`, `zh-Hant`. Use a bare language unless
   the translation is really regional.
2. Copy the entries you translate from `en.json` and translate their
   `defaultMessage`. You may drop the `description`, which is context for
   you, or keep it. A bare string also works (`"common.retry": "Opnieuw"`).
   English fills in every key you leave out, so a partial catalogue ships
   safely.
3. If Astryx ships a catalogue for the language
   (`web/node_modules/@astryxdesign/core/locales/`), add one line to
   `ASTRYX_CATALOGUES` in `web/src/i18n/index.tsx`. `npm run i18n:check`
   prints that line for you.
4. Run `cd web && npm run i18n:check` and fix what it reports. Then preview
   the result (above).

Messages use [ICU MessageFormat](https://formatjs.github.io/docs/core-concepts/icu-syntax),
the same syntax Astryx's catalogues use. The files are FormatJS JSON
(`defaultMessage` and `description` per key), which Crowdin reads with its
`react_intl` file type.

- `{name}` is a value the panel fills in. Keep every argument and tag the
  English has, and add none. You may reorder them.
- `{count, plural, one {# run} other {# runs}}` picks a form by number, and
  `#` is the number. Use your language's plural categories (`few`, `many`,
  and so on). Exact matches such as `=0 {}` take precedence over categories.
- `{metric, select, cost {…} other {…}}` picks by a keyword. Translate the
  branches, never the keywords.
- `<billing>billing per account</billing>` marks text the panel wraps in a
  link or in emphasis. Translate the text inside the tags and keep the tags.
- An ASCII apostrophe right before `{`, `}`, `<` or `#` starts quoted text
  in ICU. Write `’` instead. Anywhere else, `'` is an ordinary apostrophe.
- Leave command names, event names and product names as they are
  (`delta-agent doctor --fix-usage`, `spend_alert`, Claude, Codex, OpenCode, Antigravity CLI).

`npm run i18n:check` reports four kinds of problem in a translation: a key
`en.json` lacks, a message that does not parse, a message whose arguments or
tags differ from the English, and a missing Astryx line. It also prints the
catalogue's coverage. `npm run build` runs the same check, so a broken
catalogue cannot ship.

### Translating Help's glossary

Help reads `docs/glossary.md`. A translation is
`web/src/i18n/glossary/<tag>.md`, beside a `messages/<tag>.json` (which may
hold only `{}`): the glossary loads with the catalogue. Copy the groups and
terms you translate, keep the Markdown, and give each heading the anchor of
the English heading it translates:

```markdown
## Werk {#work}

### Taak {#task name="taken"}

Een eenheid werk voor één agent. Zie [beoordeling](#review).
```

- `{#id}` is the English anchor: the heading's text in lowercase, spaces as
  `-`, punctuation dropped (`### Bake-off` is `#bake-off`, `## Pages` is
  `#pages`). Help links, page help buttons and `ROUTE_HELP` use it, so a link
  inside a definition still names the English anchor (`[beoordeling](#review)`).
- `name="…"` is optional: what a help button calls the term ("Over
  {term}"). English uses the plural in lowercase, or a page's name without
  "page". Without it a help button uses the translated term as it stands.
- Order and terms you leave out come from English: Help keeps the English
  order, puts each translated term in its English group, and shows the
  English entry for every term the translation lacks. The search field looks
  in what is shown.

`npm run i18n:check` reports a heading without `{#id}`, an id or group that
`docs/glossary.md` lacks, a term given twice, a link to no term, and a
glossary without its catalogue, and prints how many terms are translated.
Renaming an English heading changes its anchor, so update the translations'
`{#id}` with it.

## Text the server words

The server words some text for a person: a connection's setup guide,
Settings › Health, the permission-mode notes, the plain-words `hint` beside a
raw error, a task's advisories, the secrets-key note, a bake-off column's
name, status lines in a conversation. Each such message is defined once in Go
and sent twice: as the English the field always carried, and as a code with
its values in a sibling field named `<field>_msg`
([API contract](../contracts/api.md#server-text)).

```go
var msgDependencyFailed = i18n.Define("server.task.warning.dependencyFailed",
	"dependency {task} failed",
	"Advisory on a queued task. {task} is the id of the task it waits for.")

// The English, and {code, params} for the field's _msg sibling.
out.Note, out.NoteMsg = msgDependencyFailed.Say(i18n.Args{"task": id})
```

```tsx
serverText(out.note_msg, out.note)
```

- **Keys** start with `server.` and name the area and the message
  (`server.health.git.old`). The English is ICU MessageFormat as the panel's
  is, without tags: arguments, `plural`, `select`. A value the English leaves
  out is the `select` keyword `none`. A value may be another message (a
  `*i18n.Msg` in `Args`): a check's summary inside a longer sentence, as
  `withHeldSignIns` builds one, is worded by its own message in turn. A list
  is one value too: `i18n.List(sep, items)` joins the items pairwise with
  `sep`, a message of `{first}` and `{rest}` (`"{first}; {rest}"`), so the
  panel words each separator and each item that is a message
  (`isolationChecks` lists the ways to become root that way). `Define`
  refuses a message that does not parse, so a broken one fails at start and
  in every test.
- **en.json** holds a copy of every `server.*` entry, which `make messages`
  writes; never edit one by hand. `TestServerMessages` (in `cmd/delta-agent`)
  fails while the copy is stale, and `npm run i18n:check` does not count a
  `server.*` key as unused. A translation translates them like any other
  key.
- **The panel** calls `serverText(msg, english)` from `web/src/i18n`. It words
  the code in the reader's language, and shows the English field when the
  message is absent, its code unknown (a newer server than the panel), or
  its values do not fit. A server that has not been rebuilt still works.
- **What gets a code**: text the server writes for a person to read in the
  panel. What does not is listed under **Status** above: raw errors, values,
  text for an agent, the CLI. When a message wraps a raw error, put the error
  in as a value or leave the whole line English; never translate a part of
  a Go error chain. When it wraps another server text, nest that text's
  message; if that text has none, send the sentence without a message.

## Extracting a page

Pick a page, and treat everything it renders as part of it: the components
only it uses, its titles, `aria-label`s, tooltips and error text.
`pages/AcrossProjects.tsx` is the worked example.

- **Messages.** Add each string to `web/src/i18n/messages/en.json` under a
  key named after the page or component and its part
  (`acrossProjects.spend.title`). Keep the keys sorted. Give an entry a
  `description` wherever a translator could misread it: a lone word, a
  lowercase fragment, or a value whose shape matters. Shared actions use
  `common.*`, and a server error code uses `error.<code>`.
- **Calls.** Use `t(key, values)` for anything that takes a string, and
  `tRich(key, values)` when a message holds React content: an element as a
  value, or a tag the caller renders (`billing: (text) => <Link …>{text}</Link>`).
  Keep markup out of the catalogue. `MessageKey` is checked by tsc, so a key
  `en.json` lacks does not compile.
- **Write each key out whole** at the call site, or in a typed map of
  `MessageKey`s. A key built from parts defeats both tsc and the unused-key
  check.
- **Call `t()` while rendering or in a handler, never at module load.** A
  module-level constant would keep the English it read before a
  translation's catalogue arrived. A list of labels becomes a function, as
  `budgets()` in `PlatformSpendControls.tsx` is. A constant table with many
  readers may keep its shape and read each label through a getter
  (`get label() { return t("…"); }`, as `MEMORY_CATEGORIES` in
  `lib/knowledge.ts` does), which calls `t()` only when it is read.
- **Whole sentences.** Never build a sentence from fragments, and never
  choose an English plural in code. Write two messages, or use `plural` or
  `select`. A paragraph with an optional sentence is one message with an
  `=0 {}` branch (`acrossProjects.spend.note`).
- **A label inside a sentence** is worded by the sentence, never by
  lowercasing the label in code. Pass the raw keyword and select on it, with
  the label as a fallback for a value the message does not know:
  `{status, select, needs_input {needs input} … other {{statusText}}}`
  (`branches.ownerLock`; `checkStatusValues` and `priorityKeyword` give a
  check's and a priority's keyword). The same goes for a noun phrase that
  depends on a kind (`layerSourceValues` in `ClaudeAccountField.tsx`): a
  translation may need a different case or agreement for each.
- **Values come formatted.** Pass a date, number, duration, percentage or
  cost through `lib/format.ts` (`formatDate`, `formatNumber`, `formatShare`,
  `formatPercent`, `formatCost`, `formatTokenCount`, `formatList`, and the
  rest). A count that chooses a plural goes in as a number. Never call
  `toLocaleString()`, and never build an `Intl` formatter with `undefined`.
- **Server errors** go through `describeError` (`errorMessage` gives its
  one line; `lib/api.ts`). A server hint or a raw code (`RAW_ERROR_CODES`)
  becomes plain words with the raw error kept behind Details. Otherwise the
  codes it knows (`ERROR_LEAD_INS`) get an `error.<code>` message, a short
  lead-in that takes the server's own English as `{detail}`. The English
  panel skips the lead-in when the server's text already says the same
  (`already`; `SERVER_WORDS` for codes whose server text always does), so
  English reads as before while a translation always gets a sentence in its
  own language. A code with no entry shows the server's text alone.
- **An error inside a sentence** stays one message: render
  `tRich("x.refresh", { error: <ErrorText error={e} /> })` for "Refresh
  failed: {error}" inside `<span className="error-sentence">`, never
  `ErrorText`'s `prefix` with a fragment of a sentence. The span keeps the
  sentence one flex item in a banner, and `ErrorText` keeps its Details.
- **Check** with `npm run typecheck`, `npm run i18n:check` and `npm test`,
  then open the page in the pseudo-locale at 1440×900 and 390×844. Look for
  plain English, cut-off brackets and overflow.
