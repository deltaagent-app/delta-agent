import { useEffect, useRef, type ReactNode } from "react";
import { Dialog as AstryxDialog, DialogHeader } from "@astryxdesign/core/Dialog";
import { HStack } from "@astryxdesign/core/HStack";
import { Layout, LayoutContent, LayoutFooter } from "@astryxdesign/core/Layout";

/**
 * The panel's modal dialog: Astryx Dialog (a native modal <dialog> in the
 * top layer, so the page behind is inert and Escape closes it) with a
 * DialogHeader, a scrolling body and an optional footer.
 *
 * The body is `children`, inset and scrolled by the dialog; stack its parts
 * in a VStack. Give the actions as `footer` (Astryx Buttons, end-aligned for
 * you) and a quiet line about them as `footerNote`, which sits at the
 * footer's start (above the buttons on a phone, or when they leave it too
 * little room); the buttons stay together on one row. A form that spans body and
 * footer keeps its <form id={formId}> in the body and gives its submit
 * button `type="submit"` and `form={formId}`; Enter in a field still submits.
 *
 * `bleed` drops the body's inset and scroll: the child fills the region and
 * scrolls itself (the search palette, the file viewer, a list under a fixed
 * search field).
 *
 * `purpose` is Astryx's dismissal rule: "form" (the default) stops a stray
 * backdrop click from discarding typed input once the dialog was used;
 * "info" closes on any backdrop click; "required" closes only from a button.
 * An element marked `data-autofocus` takes focus when the dialog opens,
 * instead of the title.
 */
export function Dialog({
  open,
  onClose,
  title,
  description,
  children,
  footer,
  footerNote,
  bleed = false,
  width,
  purpose = "form",
  className,
}: {
  open: boolean;
  onClose: () => void;
  title: string;
  description?: string;
  children: ReactNode;
  footer?: ReactNode;
  footerNote?: ReactNode;
  bleed?: boolean;
  width?: number;
  purpose?: "form" | "info" | "required";
  className?: string;
}): ReactNode {
  const contentRef = useRef<HTMLDivElement | null>(null);
  const closeRef = useRef(onClose);
  closeRef.current = onClose;

  // Astryx focuses the title on open; a field marked data-autofocus (the
  // brief in New task, a name input) asks for focus instead.
  useEffect(() => {
    if (!open) return;
    const timer = window.setTimeout(() => {
      const dialog = contentRef.current?.closest("dialog") ?? contentRef.current;
      // DialogHeader marks its own title; a field's mark wins over it.
      dialog?.querySelector<HTMLElement>('[data-autofocus]:not([data-autofocus="dialog-title"])')?.focus();
    }, 0);
    return () => window.clearTimeout(timer);
  }, [open]);

  const hasFooter = footer != null || footerNote != null;

  // A closed dialog renders nothing: its body (glossary Markdown, forms,
  // pickers) must not mount or re-render with the page behind it. Unmounting
  // an open dialog restores focus to its opener in Astryx's cleanup.
  if (!open) return null;

  return (
    <AstryxDialog
      isOpen={open}
      onOpenChange={(next) => {
        if (!next) closeRef.current();
      }}
      width={`min(${width ?? 640}px, calc(100vw - 32px))`}
      maxHeight="89dvh"
      purpose={purpose}
      className={`dialog ${className ?? ""}`}
    >
      <div ref={contentRef} className="dialog__frame">
        <Layout
          header={
            <DialogHeader
              title={title}
              subtitle={description}
              hasDivider
              onOpenChange={() => closeRef.current()}
            />
          }
          content={
            bleed ? (
              <LayoutContent padding={0} isScrollable={false}>
                <div className="dialog__bleed">{children}</div>
              </LayoutContent>
            ) : (
              <LayoutContent>{children}</LayoutContent>
            )
          }
          footer={
            hasFooter ? (
              <LayoutFooter hasDivider>
                <HStack gap={2} hAlign="end" vAlign="center" wrap="wrap" className="dialog__actions">
                  {footerNote != null ? <span className="dialog__note">{footerNote}</span> : null}
                  {footer != null ? <div className="dialog__buttons">{footer}</div> : null}
                </HStack>
              </LayoutFooter>
            ) : undefined
          }
        />
      </div>
    </AstryxDialog>
  );
}
