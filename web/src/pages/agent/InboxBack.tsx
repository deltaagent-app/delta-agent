import type { ReactNode } from "react";
import { IconButton } from "@astryxdesign/core/IconButton";
import { Icon } from "../../components/Icon";
import { useMode, WaitingCount } from "../../components/ModeSwitch";
import { t } from "../../i18n";

/** The way back to the inbox on a narrow screen, with how many other threads need the person. */
export function InboxBack({ thread, onBack }: { thread?: string; onBack: () => void }): ReactNode {
  const { waiting } = useMode();
  const others = waiting.size - (thread && waiting.has(thread) ? 1 : 0);
  const label = others ? t("agentInbox.back.waiting", { count: others }) : t("agentInbox.back");
  return (
    <span className="agent-pane__threads">
      <IconButton label={label} tooltip={label} variant="ghost" size="sm" icon={<Icon name="arrow-left" size={16} />} onClick={onBack} />
      {others ? <WaitingCount count={others} label="" /> : null}
    </span>
  );
}
