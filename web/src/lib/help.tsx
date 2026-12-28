import { createContext, useContext } from "react";

export type HelpTab = "glossary" | "shortcuts";

/** Opens Help: at a glossary entry (its id), or on the shortcuts. */
export type ShowHelp = (topic?: string | null, tab?: HelpTab) => void;

const HelpContext = createContext<ShowHelp>(() => {});

export const HelpProvider = HelpContext.Provider;

/** The shell's Help opener; a page's help button and the top bar use it. */
export function useHelp(): ShowHelp {
  return useContext(HelpContext);
}
