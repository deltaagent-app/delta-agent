import { forwardRef, type AnchorHTMLAttributes, type ClipboardEventHandler, type ReactNode } from "react";
import { Button, type ButtonProps } from "@astryxdesign/core/Button";
import { Theme } from "@astryxdesign/core/theme";
import { LinkProvider } from "@astryxdesign/core/Link";
import { InternationalizationProvider } from "@astryxdesign/core/i18n";
import { TextInput as AstryxTextInput, type TextInputProps } from "@astryxdesign/core/TextInput";
import { defaultThemeSlug, themes } from "../astryx-themes";
import { Link } from "./router";
import { useTheme } from "./theme";
import { astryxI18n } from "../i18n";

/**
 * Astryx is the component library; this is its root. The signal-box theme
 * (themes/signal-box) points every Astryx token at the panel's palette.
 *
 * The colour mode follows Platform's own preference (lib/theme.ts), always
 * as an explicit "light" or "dark": the root Theme writes that same
 * `data-theme` value to <html>, which tokens.css keys the day panel on, so
 * the two never disagree. ("system" would make Astryx remove the attribute.)
 *
 * Links that Astryx renders (Link, Button or IconButton with href, nav
 * items) go through Platform's router, so they navigate without a reload.
 *
 * Astryx's own labels and the dates its components write follow Platform's
 * locale (i18n/index.tsx): its provider gets the format locale and, when the
 * panel is not in English, Astryx's catalogue for that language.
 */
export function AstryxRoot({ children }: { children: ReactNode }) {
  const { resolved } = useTheme();
  const { locale, messages } = astryxI18n();
  return (
    <Theme theme={themes[defaultThemeSlug]} mode={resolved}>
      <InternationalizationProvider locale={locale} messages={messages}>
        <LinkProvider component={RouterAnchor}>{children}</LinkProvider>
      </InternationalizationProvider>
    </Theme>
  );
}

type RouterAnchorProps = AnchorHTMLAttributes<HTMLAnchorElement> & { href?: string };

/** Astryx passes `href`; Platform's router Link takes `to`. External and
    new-tab links stay plain anchors. */
const RouterAnchor = forwardRef<HTMLAnchorElement, RouterAnchorProps>(function RouterAnchor(
  { href = "", target, ...rest },
  ref,
) {
  const external = /^[a-z][a-z0-9+.-]*:/i.test(href) || href.startsWith("//");
  if (external || (target && target !== "_self")) {
    return <a ref={ref} href={href} target={target} {...rest} />;
  }
  return <Link ref={ref} to={href} target={target} {...rest} />;
});

/**
 * Astryx's TextInput, typed to accept `maxLength`, `list` and `onPaste`. The
 * component forwards native attributes to its <input>, but its props type
 * leaves these out. Platform's fields keep the server's length limits in the
 * browser, and a free-text field with suggestions (a group, a repository, a
 * time zone) names a sibling <datalist>: Astryx's Typeahead picks an item and
 * cannot hold text that is not one of them. A field that must not silently
 * join pasted lines (a rule's command) checks the paste first.
 */
export const TextInput = AstryxTextInput as (
  props: TextInputProps & {
    maxLength?: number;
    list?: string;
    onPaste?: ClipboardEventHandler<HTMLInputElement>;
  },
) => ReactNode;

/** Ghost action with a Platform layout. With no explicit label, the visible
 * content supplies the accessible name, including for listbox options. */
export function PlainButton({
  className,
  label,
  children,
  ...props
}: Omit<ButtonProps, "label"> & { label?: string }): ReactNode {
  return (
    <Button
      variant="ghost"
      size="sm"
      {...props}
      label={label ?? props["aria-label"] ?? ""}
      className={className ? `plain-button ${className}` : "plain-button"}
    >
      {children}
    </Button>
  );
}
