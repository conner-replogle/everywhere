/**
 * The app page a launch asks for: --open=<path> (or a full URL on the app's
 * own origin), as a keybinding or launcher passes it. Null without one, or
 * when it names somewhere else: the window only ever shows the app.
 */
export function openPath(argv: readonly string[], appOrigin: string): string | null {
  const v = argv.find((a) => a.startsWith("--open="))?.slice("--open=".length);
  if (!v || (!v.startsWith("/") && !/^https?:\/\//i.test(v)) || v.startsWith("//")) return null;
  try {
    const u = new URL(v, appOrigin);
    return u.origin === appOrigin ? u.pathname + u.search + u.hash : null;
  } catch {
    return null;
  }
}
