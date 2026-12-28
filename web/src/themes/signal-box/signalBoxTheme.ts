/*
 * Signal box: Delta Agent’s Astryx theme.
 *
 * Astryx components draw with Astryx tokens; this theme points every token
 * at the signal-box palette in `styles/tokens.css` (and DESIGN.md), so a
 * component looks like the rest of the panel. Each colour is a
 * [day, night] tuple that compiles to CSS light-dark(). That resolves
 * against the element's `color-scheme`, which tokens.css sets per theme and
 * re-sets to dark on the rail and on `.theme-dark` scopes, so those regions
 * keep the night panel without a nested <Theme>.
 *
 * The hex values mirror tokens.css one for one. Change a colour in both
 * places, then rebuild: `npm run theme:build` (writes signal-box.css/.js
 * beside this file). `npm run theme:check` fails when the built files are
 * stale.
 *
 * The Lamp Rule holds here too: the accent is teal Proceed, and the four
 * status roles are the signal lamps (info = lunar/review, success = running
 * green, warning = caution yellow/needs input, error = danger red/failed).
 */
import { defineTheme } from "@astryxdesign/core/theme";

/* Day and night values from tokens.css, named as they are there. */
const day = {
  bg: "#e6ebf1",
  bgDeep: "#dce4ed",
  panel: "#fdfefe",
  panelRaised: "#ffffff",
  panelHover: "#e8f1f4",
  panelSunken: "#f4f7fa",
  border: "#cad3df",
  borderStrong: "#8698ad",
  borderSoft: "#dce3ec",
  text: "#0b1d3a",
  textSecondary: "#293e56",
  muted: "#4d5862",
  faint: "#546170",
  lampGreen: "#22a55b",
  lampYellow: "#f3b707",
  lampRed: "#e0473d",
  lampLunar: "#4d8ff0",
  lampGrey: "#8a97ae",
  lampOff: "#b4bfd0",
  onYellow: "#7a4f00",
  onGreen: "#11673a",
  onRed: "#a3352b",
  onLunar: "#1d52ad",
  action: "#0a8080",
  actionHover: "#097373",
  actionEdge: "#0a6e6e",
  actionInk: "#ffffff",
  actionText: "#0a6e6e",
  focus: "#0a6e6e",
  idClaude: "#814b25",
  idCodex: "#296345",
  idOpencode: "#3a5791",
  idAgy: "#8a3b68",
  idAmber: "#8f620d",
  idBlue: "#2f5f9e",
  idGreen: "#2b7a4f",
  idViolet: "#6a48a8",
  idRed: "#b0412f",
  idSlate: "#56637f",
} as const;

const night = {
  bg: "#0b1d3a",
  bgDeep: "#081831",
  panel: "#112846",
  panelRaised: "#183250",
  panelHover: "#203c59",
  panelSunken: "#07162c",
  border: "#314966",
  borderStrong: "#55728e",
  borderSoft: "#243d59",
  text: "#f6f9fc",
  textSecondary: "#d9e3ed",
  muted: "#b3c3d4",
  faint: "#a2b4c7",
  lampGreen: "#5be09a",
  lampYellow: "#ffc845",
  lampRed: "#ff7c6b",
  lampLunar: "#9fcdff",
  lampGrey: "#98a5be",
  lampOff: "#34466e",
  onYellow: "#ffdf9e",
  onGreen: "#b2f1cd",
  onRed: "#ffc2b6",
  onLunar: "#d3e7ff",
  action: "#0a8080",
  actionHover: "#097373",
  actionEdge: "#0fa3a3",
  actionInk: "#ffffff",
  actionText: "#73dedd",
  focus: "#73dedd",
  idClaude: "#e6b48c",
  idCodex: "#a9d8bb",
  idOpencode: "#b8c9e8",
  idAgy: "#e2a6c8",
  idAmber: "#e9b55a",
  idBlue: "#9cc0ea",
  idGreen: "#74c999",
  idViolet: "#c0a3ec",
  idRed: "#ec8a78",
  idSlate: "#b5bfd0",
} as const;

type Key = keyof typeof day;

/** The [day, night] pair for one tokens.css colour. */
function pair(key: Key): [string, string] {
  return [day[key], night[key]];
}

/** A colour at `alpha` (0-1) over transparent, as tokens.css's color-mix tints. */
function tint(key: Key, alpha: number): [string, string] {
  const a = Math.round(alpha * 255)
    .toString(16)
    .padStart(2, "0");
  return [day[key] + a, night[key] + a];
}

/** A CSS light-dark() value, for component overrides (they take CSS text). */
function ld([light, dark]: [string, string]): string {
  return `light-dark(${light}, ${dark})`;
}

/** Ink on a lamp-filled face (tokens.css --on-lamp, the attention counts). */
const onLamp: [string, string] = ["#241a03", "#241a03"];

/** A hue family for Badge/Token colours: Delta Agent’s identity colours. */
function hue(key: Key) {
  return {
    background: tint(key, 0.14),
    border: pair(key),
    icon: pair(key),
    text: pair(key),
  };
}

const hues = {
  blue: hue("idBlue"),
  cyan: hue("idOpencode"),
  gray: hue("idSlate"),
  green: hue("idGreen"),
  orange: hue("idClaude"),
  pink: hue("idRed"),
  purple: hue("idViolet"),
  red: hue("idRed"),
  teal: hue("idCodex"),
  yellow: hue("idAmber"),
};

const hueTokens = Object.fromEntries(
  Object.entries(hues).flatMap(([name, family]) =>
    Object.entries(family).map(([role, value]) => [`--color-${role}-${name}`, value]),
  ),
);

/* Pressed-steel depth from tokens.css: the plate's lit top edge and the
   sunken well. Used by the component overrides below. */
const plateEdge =
  "inset 0 1px 0 light-dark(rgba(255, 255, 255, 0.9), rgba(246, 249, 252, 0.06))";
const wellEdge = "inset 0 1px 2px light-dark(rgba(11, 29, 58, 0.08), rgba(2, 6, 16, 0.5))";
const shadowBtn = "0 1px 2px light-dark(rgba(11, 29, 58, 0.08), rgba(2, 6, 16, 0.35))";

export const signalBoxTheme = defineTheme({
  name: "signal-box",

  typography: {
    body: {
      family: "Inter",
      fallbacks: 'system-ui, -apple-system, "Segoe UI", sans-serif',
    },
    heading: {
      family: "Outfit",
      fallbacks: 'Inter, system-ui, -apple-system, "Segoe UI", sans-serif',
    },
    code: {
      family: "JetBrains Mono Variable",
      fallbacks: 'ui-monospace, "SF Mono", Menlo, Consolas, monospace',
    },
  },

  tokens: {
    /* ── Surfaces: navy enamel by night, pale enamel by day ── */
    "--color-background-body": pair("bg"),
    "--color-background-surface": pair("panel"),
    "--color-background-card": pair("panel"),
    "--color-background-popover": pair("panelRaised"),
    "--color-background-muted": pair("panelSunken"),
    /* The reverse of the page, as Astryx means it: navy by day, white by
       night. A tooltip letters it in the surface colour; toasts draw their
       own raised plate below. */
    "--color-background-inverted": pair("text"),
    "--color-overlay": ["rgba(11, 29, 58, 0.42)", "rgba(4, 9, 22, 0.74)"],
    "--color-overlay-hover": tint("text", 0.06),
    "--color-overlay-pressed": tint("text", 0.1),
    "--color-neutral": pair("panelRaised"),
    "--color-tint-hover": pair("text"),
    "--color-shadow": ["rgba(11, 29, 58, 0.08)", "rgba(2, 6, 16, 0.35)"],
    "--color-skeleton": pair("borderSoft"),
    "--color-track": pair("border"),

    /* ── Lettering: white on navy, navy on pale enamel ── */
    "--color-text-primary": pair("text"),
    "--color-text-secondary": pair("muted"),
    "--color-text-disabled": pair("faint"),
    "--color-text-accent": pair("actionText"),
    "--color-icon-primary": pair("text"),
    "--color-icon-secondary": pair("muted"),
    "--color-icon-disabled": pair("faint"),
    "--color-icon-accent": pair("actionText"),

    /* ── Seams ── */
    "--color-border": pair("border"),
    "--color-border-emphasized": pair("borderStrong"),
    "--color-border-control": pair("border"),

    /* ── Proceed: the one non-state colour ── */
    "--color-accent": pair("action"),
    "--color-accent-muted": [day.action + "1f", night.action + "42"],
    "--color-on-accent": pair("actionInk"),

    /* ── Signal lamps as the four status roles ──
       Strong fills are the lit lamp with dark ink; pale fills are the 12%
       lamp wash with state lettering; marks (StatusDot) are the lamp. */
    "--color-info": pair("lampLunar"),
    "--color-on-info": onLamp,
    "--color-info-muted": tint("lampLunar", 0.12),
    "--color-on-info-muted": pair("onLunar"),
    "--color-text-info": pair("onLunar"),
    "--color-icon-info": pair("lampLunar"),
    "--color-border-info": pair("lampLunar"),

    "--color-success": pair("lampGreen"),
    "--color-on-success": onLamp,
    "--color-success-muted": tint("lampGreen", 0.12),
    "--color-on-success-muted": pair("onGreen"),
    "--color-text-success": pair("onGreen"),
    "--color-icon-success": pair("lampGreen"),
    "--color-border-success": pair("lampGreen"),

    "--color-warning": pair("lampYellow"),
    "--color-on-warning": onLamp,
    "--color-warning-muted": tint("lampYellow", 0.12),
    "--color-on-warning-muted": pair("onYellow"),
    "--color-text-warning": pair("onYellow"),
    "--color-icon-warning": pair("lampYellow"),
    "--color-border-warning": pair("lampYellow"),

    "--color-error": pair("lampRed"),
    "--color-on-error": onLamp,
    "--color-error-muted": tint("lampRed", 0.12),
    "--color-on-error-muted": pair("onRed"),
    "--color-text-error": pair("onRed"),
    "--color-icon-error": pair("lampRed"),
    "--color-border-error": pair("lampRed"),
    "--color-background-error-inverted": pair("onRed"),

    /* ── Identity colours as the categorical hues (data, not state) ── */
    ...hueTokens,

    /* ── Focus: a light teal ring by night, teal by day ── */
    "--focus-outline-color": pair("focus"),
    "--focus-outline-width": "2px",
    "--focus-outline-offset": "2px",

    /* ── Shape: tags, fields, panels and dialogs ── */
    "--radius-inner": "5px",
    "--radius-element": "14px",
    "--radius-container": "16px",
    "--radius-page": "20px",

    /* ── Controls: 40px push buttons and fields, 32px compact ── */
    "--size-element-sm": "32px",
    "--size-element-md": "40px",
    "--size-element-lg": "44px",

    /* ── Depth ── */
    "--shadow-low": shadowBtn,
    "--shadow-med":
      "0 18px 40px -16px light-dark(rgba(11, 29, 58, 0.15), rgba(2, 6, 16, 0.8)), 0 3px 10px light-dark(rgba(11, 29, 58, 0.08), rgba(2, 6, 16, 0.4))",
    "--shadow-high":
      "0 30px 70px -24px light-dark(rgba(11, 29, 58, 0.18), rgba(2, 6, 16, 0.9)), 0 6px 18px light-dark(rgba(11, 29, 58, 0.1), rgba(2, 6, 16, 0.45))",

    /* ── Type: read at arm's length; 12px is the floor ── */
    "--font-size-4xs": "12px",
    "--font-size-3xs": "12px",
    "--font-size-2xs": "12px",
    "--font-size-xs": "12px",
    "--font-size-sm": "13px",
    "--font-size-base": "15px",
    "--font-size-lg": "17px",
    "--font-size-xl": "19px",
    "--font-size-2xl": "24px",
    "--font-size-3xl": "29px",
    "--font-size-4xl": "36px",
    "--font-size-5xl": "42px",
    "--text-body-size": "15px",
    "--text-body-leading": "1.55",
    "--text-label-size": "14px",
    "--text-label-weight": "var(--font-weight-semibold)",
    "--text-supporting-size": "14px",
    "--text-supporting-leading": "1.5",
    "--text-code-size": "14px",
    /* Display (page titles), headline (task and dialog titles), title. */
    "--text-heading-1-size": "36px",
    "--text-heading-1-leading": "1.12",
    "--text-heading-2-size": "24px",
    "--text-heading-2-leading": "1.2",
    "--text-heading-3-size": "19px",
    "--text-heading-3-leading": "1.3",
    "--text-heading-4-size": "16px",
    "--text-heading-4-leading": "1.35",
    "--text-heading-5-size": "15px",
    "--text-heading-5-leading": "1.4",
    "--text-heading-6-size": "14px",
    "--text-heading-6-leading": "1.4",

    /* ── Motion: the panel's one ease ── */
    "--ease-standard": "cubic-bezier(0.16, 1, 0.3, 1)",
    "--ease-entrance": "cubic-bezier(0.16, 1, 0.3, 1)",
    "--ease-move": "cubic-bezier(0.16, 1, 0.3, 1)",
    "--duration-fast": "160ms",
  },

  components: {
    /* Panel push buttons: a raised plate that catches light on its top
       edge, a lit teal face for the one primary action. */
    button: {
      base: {
        borderRadius: "999px",
        fontWeight: "var(--font-weight-medium)",
        fontSize: "14px",
      },
      "variant:secondary": {
        backgroundColor: "var(--color-background-popover)",
        borderWidth: "1px",
        borderStyle: "solid",
        borderColor: "var(--color-border-emphasized)",
        boxShadow: `${plateEdge}, ${shadowBtn}`,
        color: "var(--color-text-primary)",
      },
      "variant:primary": {
        borderWidth: "1px",
        borderStyle: "solid",
        borderColor: ld(pair("actionEdge")),
        boxShadow: "var(--shadow-action)",
        fontWeight: "var(--font-weight-semibold)",
      },
      "variant:ghost": {
        borderWidth: "1px",
        borderStyle: "solid",
        borderColor: "var(--color-border-emphasized)",
        color: ld(pair("textSecondary")),
      },
      "variant:destructive": {
        backgroundColor: "transparent",
        borderWidth: "1px",
        borderStyle: "solid",
        borderColor: ld(tint("lampRed", 0.42)),
        color: "var(--color-text-error)",
      },
      "size:sm": {
        fontSize: "13px",
      },
    },
    /* Inputs are wells sunk into the plate, lettered 12px in from the edge
       like the panel's own fields. */
    "text-input": {
      base: {
        backgroundColor: "var(--color-background-muted)",
        boxShadow: wellEdge,
        paddingInline: "12px",
      },
    },
    "text-area": {
      base: {
        backgroundColor: "var(--color-background-muted)",
        boxShadow: wellEdge,
        paddingInline: "12px",
      },
    },
    /* A checkbox's label reads as body lettering beside the box. */
    "checkbox-label": {
      base: {
        color: "var(--color-text-primary)",
        fontWeight: "var(--font-weight-normal)",
      },
    },
    /* A field label is secondary lettering, not a heading. Its smaller
       "Optional" or "Required" note stands on the same baseline. */
    "field-label": {
      base: {
        alignItems: "baseline",
        color: ld(pair("textSecondary")),
      },
    },
    /* A dialog is a plate lifted off the panel: the plate tone, a strong
       seam, a lit top edge and the deepest shadow. */
    dialog: {
      base: {
        backgroundColor: "var(--color-background-surface)",
        borderWidth: "1px",
        borderStyle: "solid",
        borderColor: "var(--color-border-emphasized)",
        borderRadius: "var(--radius-container)",
        boxShadow: `${plateEdge}, var(--shadow-high)`,
        padding: "22px",
      },
    },
    /* A table reads like a ledger plate: a sunken heading strip in small
       muted lettering, then rows split by soft seams. The plate itself
       (border, corners) belongs to whatever holds the table. */
    table: {
      base: {
        fontVariantNumeric: "tabular-nums",
      },
    },
    "table-header-cell": {
      base: {
        backgroundColor: ld(pair("panelSunken")),
        color: ld(pair("muted")),
        fontSize: "13px",
        fontWeight: "var(--font-weight-semibold)",
      },
    },
    "table-cell": {
      base: {
        borderBottomColor: ld(pair("borderSoft")),
        color: ld(pair("textSecondary")),
        fontSize: "14px",
      },
    },
    /* A toast is a raised plate whatever its tone; the tone is the lamp
       the card draws inside (components/Toast.tsx). */
    toast: {
      base: {
        backgroundColor: "var(--color-background-popover)",
        borderWidth: "1px",
        borderStyle: "solid",
        borderColor: "var(--color-border-emphasized)",
        borderRadius: "var(--radius-element)",
        boxShadow: `${plateEdge}, var(--shadow-med)`,
        color: "var(--color-text-primary)",
      },
      "type:error": {
        backgroundColor: "var(--color-background-popover)",
        color: "var(--color-text-primary)",
      },
    },
    /* Keycaps: a sunken key with a heavier bottom edge, in mono. */
    "kbd-key": {
      base: {
        minWidth: "22px",
        height: "22px",
        paddingInline: "6px",
        borderWidth: "1px",
        borderBottomWidth: "2px",
        borderStyle: "solid",
        borderColor: "var(--color-border-emphasized)",
        borderRadius: "var(--radius-inner)",
        backgroundColor: "var(--color-background-muted)",
        color: ld(pair("textSecondary")),
        fontFamily: "var(--font-family-code)",
        fontSize: "13px",
        lineHeight: "1",
      },
    },
    /* Segmented switches: a row of panel keys in a sunken well. The
       selected key is a raised plate with a strong seam, drawn as an inset
       ring so selecting a key moves nothing; the sliding lens copies it.
       Astryx sizes a key for a 2px inset; the seam is 1px of it, so the
       switch stands exactly as tall as a field or button of its size. */
    "segmented-control": {
      base: {
        padding: "1px",
        borderWidth: "1px",
        borderStyle: "solid",
        borderColor: "var(--color-border)",
        backgroundColor: "var(--color-background-muted)",
        boxShadow: wellEdge,
      },
    },
    "segmented-control-item": {
      base: {
        fontWeight: "var(--font-weight-medium)",
      },
      selected: {
        backgroundColor: "var(--color-background-popover)",
        boxShadow: `inset 0 0 0 1px var(--color-border-emphasized), ${plateEdge}, ${shadowBtn}`,
        color: "var(--color-text-primary)",
      },
    },
    /* Tabs letter at the panel's 15px; the selected tab is underlined in
       teal Proceed (the accent). */
    tab: {
      base: {
        fontSize: "15px",
        fontWeight: "var(--font-weight-medium)",
      },
    },
  },
});
