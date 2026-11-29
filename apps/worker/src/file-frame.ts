import type { Context } from "hono";
import type { App } from "./types";

/**
 * The frame an HTML file from a device is shown in (/file-frame): the app
 * posts it the page, which it writes in as its own document. The app frames
 * it sandboxed (an opaque origin: no cookies, storage or app), and this CSP
 * lets the page run its own inline scripts and load what it links on the
 * web, as it would opened from disk, but not call out (connect, forms) or
 * frame anything. Origins are named, never 'self': WebKit matches 'self'
 * against the sandbox's opaque origin.
 */
export function fileFrameCSP(origin: string): string {
  return [
    "default-src 'none'",
    "script-src 'unsafe-inline' 'unsafe-eval' https: data: blob:",
    "style-src 'unsafe-inline' https: data: blob:",
    "img-src https: data: blob:",
    "media-src https: data: blob:",
    "font-src https: data:",
    "connect-src 'none'",
    "frame-src 'none'",
    "object-src 'none'",
    "base-uri 'none'",
    "form-action 'none'",
    `frame-ancestors ${origin}`,
  ].join("; ");
}

// Says it's ready, then takes the first message from the app as its page.
// The sandbox has no storage, which throws on use: pages get an in-memory
// localStorage and sessionStorage instead, so one that keeps a setting works.
const FRAME_HTML = `<!doctype html><meta charset="utf-8"><script>
(function () {
  function memoryStorage() {
    var m = new Map();
    return {
      get length() { return m.size; },
      key: function (i) { return Array.from(m.keys())[i] ?? null; },
      getItem: function (k) { k = String(k); return m.has(k) ? m.get(k) : null; },
      setItem: function (k, v) { m.set(String(k), String(v)); },
      removeItem: function (k) { m.delete(String(k)); },
      clear: function () { m.clear(); },
    };
  }
  ["localStorage", "sessionStorage"].forEach(function (name) {
    try { window[name]; } catch (e) {
      Object.defineProperty(window, name, { value: memoryStorage(), configurable: true });
    }
  });
})();
addEventListener("message", function (e) {
  if (e.source !== parent || !e.data || typeof e.data.html !== "string") return;
  document.open();
  document.write(e.data.html);
  document.close();
}, { once: true });
parent.postMessage({ t: "file-frame-ready" }, "*");
</script>`;

export function serveFileFrame(c: Context<App>): Response {
  return new Response(FRAME_HTML, {
    headers: {
      "content-type": "text/html; charset=utf-8",
      "content-security-policy": fileFrameCSP(new URL(c.req.url).origin),
      "cache-control": "no-store",
      "x-content-type-options": "nosniff",
      "referrer-policy": "no-referrer",
    },
  });
}
