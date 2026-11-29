// A link that starts a Scratch thread: /d/<device>/scratch/new, with
// ?kind= (claude by default, or terminal, or another agent kind) and, for an
// agent, ?prompt= as its first message. A keybinding or bookmark opens it.

export interface ScratchLinkSearch {
  kind?: string;
  prompt?: string;
}

const KIND = /^[a-z][a-z0-9-]{0,31}$/;

/** The link's search params, keeping only what makes sense. */
export function parseScratchSearch(search: Record<string, unknown>): ScratchLinkSearch {
  const out: ScratchLinkSearch = {};
  if (typeof search.kind === "string" && KIND.test(search.kind)) out.kind = search.kind;
  // A number-looking prompt arrives parsed as JSON; take it back as text.
  const prompt = typeof search.prompt === "number" || typeof search.prompt === "boolean" ? String(search.prompt) : search.prompt;
  if (typeof prompt === "string" && prompt.trim()) out.prompt = prompt;
  return out;
}

/** The kind to start and the prompt to send with it (a terminal takes none). */
export function scratchStart(search: ScratchLinkSearch): { kind: string; prompt?: string } {
  const kind = search.kind ?? "claude";
  return kind === "terminal" || !search.prompt?.trim() ? { kind } : { kind, prompt: search.prompt.trim() };
}

const started = new Map<string, Promise<unknown>>();

/**
 * Runs start once per key (a history entry): a remount, StrictMode's second
 * effect or a reconnect gets the same promise instead of a second thread.
 * A failed start can be tried again.
 */
export function startOnce<T>(key: string, start: () => Promise<T>): Promise<T> {
  let p = started.get(key) as Promise<T> | undefined;
  if (!p) {
    p = start();
    started.set(key, p);
    p.catch(() => started.delete(key));
  }
  return p;
}
