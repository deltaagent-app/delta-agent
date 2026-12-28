import { useEffect, useRef, useState, type ReactNode } from "react";
import { Button } from "@astryxdesign/core/Button";
import { IconButton } from "@astryxdesign/core/IconButton";
import { copyText } from "../lib/clipboard";
import { toast } from "../hooks/useToasts";
import { Icon } from "./Icon";
import { t } from "../i18n";

/** Copy a value to the clipboard: a small ghost icon button that ticks. */
export function CopyButton({
  value,
  label = t("common.copy"),
  className,
  withText = false,
}: {
  value: string;
  label?: string;
  className?: string;
  /** Show the label beside the icon. */
  withText?: boolean;
}): ReactNode {
  const [copied, setCopied] = useState(false);
  const timerRef = useRef<number | null>(null);

  useEffect(() => {
    return () => {
      if (timerRef.current !== null) window.clearTimeout(timerRef.current);
    };
  }, []);

  const handleCopy = async () => {
    const ok = await copyText(value);
    if (!ok) {
      toast.error(t("copyButton.unavailable"));
      return;
    }
    setCopied(true);
    toast.success(t("common.copied"));
    if (timerRef.current !== null) window.clearTimeout(timerRef.current);
    timerRef.current = window.setTimeout(() => setCopied(false), 1400);
  };

  return (
    <span className={`copy-button ${withText ? "copy-button--text" : ""} ${className ?? ""} ${copied ? "is-copied" : ""}`}>
      {withText ? (
        <Button
          label={label}
          variant="ghost"
          size="sm"
          icon={<Icon name={copied ? "check" : "copy"} size={13} />}
          onClick={handleCopy}
        />
      ) : (
        <IconButton
          label={label}
          tooltip={label}
          variant="ghost"
          size="sm"
          icon={<Icon name={copied ? "check" : "copy"} size={13} />}
          onClick={handleCopy}
        />
      )}
    </span>
  );
}
