// Links to files on the device, as claude writes them in its messages
// ([demo.mp4](/home/me/demo.mp4), [notes](docs/notes.md#L12)): which hrefs
// are files, the path each names, and how a file is best shown.

/** The app's own pages: a link to one is a page, never a file. */
const APP_ROUTE = /^\/(d|settings|login|signup|popout|oauth|api)(\/|$)/;

/**
 * The device path a link names, or null when it isn't a file: a web link,
 * mailto, an anchor, one of the app's pages. A relative path is taken from
 * cwd, ~/ from home; a #L12 anchor or :12 line suffix is dropped.
 */
export function localFilePath(href: string | undefined, cwd?: string, home?: string): string | null {
  if (!href) return null;
  let p = href.trim();
  if (/^file:\/\//i.test(p)) {
    try {
      p = new URL(p).pathname;
    } catch {
      return null;
    }
  } else if (/^[a-z][a-z0-9+.-]*:/i.test(p) && !/^[a-z]:[\\/]/i.test(p)) {
    return null; // http:, mailto:, … (but C:\ is a Windows path)
  }
  if (!p || p.startsWith("#") || p.startsWith("?") || p.startsWith("//")) return null;
  if (APP_ROUTE.test(p)) return null;
  p = p.replace(/[?#].*$/, "").replace(/:\d+(:\d+)?$/, "");
  try {
    p = decodeURIComponent(p);
  } catch {
    // Not encoded after all.
  }
  if (!p) return null;
  if (p === "~" || p.startsWith("~/")) {
    if (!home) return null;
    p = home + p.slice(1);
  } else if (!p.startsWith("/") && !/^[a-z]:[\\/]/i.test(p)) {
    if (!cwd) return null;
    p = `${cwd.replace(/\/+$/, "")}/${p}`;
  }
  return normalize(p);
}

/** Drops . and .. segments and doubled slashes from a / path. */
function normalize(p: string): string {
  if (!p.startsWith("/")) return p;
  const out: string[] = [];
  for (const s of p.split("/")) {
    if (!s || s === ".") continue;
    if (s === "..") out.pop();
    else out.push(s);
  }
  return `/${out.join("/")}`;
}

export type PreviewKind = "image" | "video" | "audio" | "html" | "pdf" | "markdown" | "other";

const MEDIA: Record<string, [PreviewKind, string]> = {
  png: ["image", "image/png"],
  jpg: ["image", "image/jpeg"],
  jpeg: ["image", "image/jpeg"],
  gif: ["image", "image/gif"],
  webp: ["image", "image/webp"],
  avif: ["image", "image/avif"],
  bmp: ["image", "image/bmp"],
  ico: ["image", "image/x-icon"],
  svg: ["image", "image/svg+xml"],
  mp4: ["video", "video/mp4"],
  m4v: ["video", "video/mp4"],
  mov: ["video", "video/quicktime"],
  webm: ["video", "video/webm"],
  ogv: ["video", "video/ogg"],
  mkv: ["video", "video/x-matroska"],
  mp3: ["audio", "audio/mpeg"],
  wav: ["audio", "audio/wav"],
  ogg: ["audio", "audio/ogg"],
  oga: ["audio", "audio/ogg"],
  opus: ["audio", "audio/ogg"],
  m4a: ["audio", "audio/mp4"],
  aac: ["audio", "audio/aac"],
  flac: ["audio", "audio/flac"],
  html: ["html", "text/html"],
  htm: ["html", "text/html"],
  pdf: ["pdf", "application/pdf"],
  md: ["markdown", "text/markdown"],
  markdown: ["markdown", "text/markdown"],
};

export const fileExt = (path: string) => {
  const name = path.slice(path.lastIndexOf("/") + 1);
  const dot = name.lastIndexOf(".");
  return dot > 0 ? name.slice(dot + 1).toLowerCase() : "";
};

/** How a file shows, by its name: "other" is text if it decodes as text, else a download. */
export function previewKind(path: string): { kind: PreviewKind; mediaType: string } {
  const m = MEDIA[fileExt(path)];
  return m ? { kind: m[0], mediaType: m[1] } : { kind: "other", mediaType: "application/octet-stream" };
}

/** Whether a file can be shown in the app, not only downloaded. */
export const canPreview = (path: string) => previewKind(path).kind !== "other" || isTextName(path);

const TEXT_EXT = new Set(
  "txt log csv tsv json jsonl yaml yml toml ini conf cfg xml js mjs cjs ts tsx jsx css scss py rb go rs java kt c h cc cpp hpp cs swift sh bash zsh fish sql lua php pl r ex exs erl hs ml vue svelte diff patch env lock".split(" "),
);

const isTextName = (path: string) => TEXT_EXT.has(fileExt(path));
