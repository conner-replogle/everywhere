import { createContext } from "react";

/**
 * Opens a terminal with a command typed in, not run, for the user to check
 * and run themselves: offered on code blocks that need root, which claude
 * can't do. Absent where there's no terminal to open.
 */
export const RunInTerminalContext = createContext<((command: string) => void) | null>(null);

/**
 * Opens a web link as a tab of the thread (a web tab, in this browser).
 * Absent where there are no tabs: links then open in a new browser tab.
 */
export const OpenLinkContext = createContext<((url: string) => void) | null>(null);

/**
 * Shows a file on the device in the app: openHref takes a link's href and
 * says whether it named a file (and so was opened); openPath takes a path.
 * Absent where there's no device to read from.
 */
export const OpenFileContext = createContext<{ openHref: (href: string) => boolean; openPath: (path: string) => void } | null>(
  null,
);
