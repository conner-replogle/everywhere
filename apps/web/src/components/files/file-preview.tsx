// A file from the device shown over the app, instead of a link that opens
// it in a window of its own: images in the zoomable viewer, video and audio
// to play, HTML as its page (in a sandboxed frame), PDFs, markdown and text.

import { CodeIcon, DownloadIcon, EyeIcon, LoaderCircleIcon, XIcon } from "lucide-react";
import { Dialog as DialogPrimitive } from "radix-ui";
import { lazy, Suspense, useCallback, useEffect, useMemo, useRef, useState } from "react";
import { ImageViewer } from "@/components/agent/image-viewer";
import { OpenFileContext } from "@/components/agent/markdown-context";
import { TextLines } from "@/components/files/files-view";
import { localFilePath, previewKind } from "@/lib/file-links";
import type { DevicePeer } from "@/lib/peer";
import { cn, errorMessage } from "@/lib/utils";

const Markdown = lazy(() => import("@/components/agent/markdown").then((m) => ({ default: m.Markdown })));
const PdfView = lazy(() => import("./pdf-view").then((m) => ({ default: m.PdfView })));

/** Files an HTML page uses beside it (images, scripts, styles) come in up to this much in all. */
const MAX_INLINED_BYTES = 50 << 20;

/** Lets links to device files under it open in the preview (OpenFileContext). */
export function FilePreviewProvider({
  peer,
  cwd,
  home,
  children,
}: {
  peer: DevicePeer;
  /** Where relative links start: the thread's folder. */
  cwd?: string;
  home?: string;
  children: React.ReactNode;
}) {
  const [path, setPath] = useState<string | null>(null);
  const openHref = useCallback(
    (href: string) => {
      const p = localFilePath(href, cwd, home);
      if (p) setPath(p);
      return !!p;
    },
    [cwd, home],
  );
  const value = useMemo(() => ({ openHref, openPath: setPath }), [openHref]);
  return (
    <OpenFileContext.Provider value={value}>
      {children}
      {path && <FilePreview key={path} peer={peer} path={path} onClose={() => setPath(null)} />}
    </OpenFileContext.Provider>
  );
}

type Load =
  | { state: "loading" }
  | { state: "error"; message: string }
  | { state: "ready"; bytes: Uint8Array<ArrayBuffer>; url: string; text: string | null };

const baseName = (p: string) => p.slice(p.lastIndexOf("/") + 1) || p;
const dirName = (p: string) => p.slice(0, Math.max(1, p.lastIndexOf("/")));

function formatBytes(n: number): string {
  if (n >= 1 << 20) return `${(n / (1 << 20)).toFixed(1)} MB`;
  if (n >= 1024) return `${Math.round(n / 1024)} KB`;
  return `${n} B`;
}

/** UTF-8 text with no NUL bytes near the start, or null. */
function asText(bytes: Uint8Array<ArrayBuffer>): string | null {
  if (bytes.subarray(0, 8000).includes(0)) return null;
  try {
    return new TextDecoder("utf-8", { fatal: true }).decode(bytes);
  } catch {
    return null;
  }
}

export function FilePreview({ peer, path, onClose }: { peer: DevicePeer; path: string; onClose: () => void }) {
  const { kind, mediaType } = previewKind(path);
  const [load, setLoad] = useState<Load>({ state: "loading" });
  const [source, setSource] = useState(false);
  const name = baseName(path);

  useEffect(() => {
    const abort = new AbortController();
    let url: string | undefined;
    peer.readFile(path, abort.signal).then(
      ({ bytes }) => {
        if (abort.signal.aborted) return;
        url = URL.createObjectURL(new Blob([bytes], { type: mediaType }));
        const text = kind === "html" || kind === "markdown" || kind === "other" ? asText(bytes) : null;
        setLoad({ state: "ready", bytes, url, text });
      },
      (e: unknown) => {
        if (!abort.signal.aborted) setLoad({ state: "error", message: errorMessage(e) });
      },
    );
    return () => {
      abort.abort();
      if (url) URL.revokeObjectURL(url);
    };
  }, [peer, path, kind, mediaType]);

  const download = load.state === "ready" ? () => save(load.url, name) : undefined;
  const size = load.state === "ready" ? formatBytes(load.bytes.length) : undefined;

  if (kind === "image" && load.state === "ready") {
    return (
      <ImageViewer
        open
        onOpenChange={(o) => !o && onClose()}
        url={load.url}
        name={name}
        detail={`${size} · scroll or pinch to zoom, drag to pan`}
        onDownload={download}
      />
    );
  }

  const canToggleSource = (kind === "html" || kind === "markdown") && load.state === "ready" && load.text !== null;
  return (
    <DialogPrimitive.Root open onOpenChange={(o) => !o && onClose()}>
      <DialogPrimitive.Portal>
        <DialogPrimitive.Overlay className="fixed inset-0 z-50 bg-black/90 backdrop-blur-sm data-[state=open]:animate-in data-[state=open]:fade-in-0" />
        <DialogPrimitive.Content
          onOpenAutoFocus={(e) => {
            e.preventDefault();
            (e.currentTarget as HTMLElement).focus();
          }}
          className="fixed inset-0 z-50 flex flex-col text-white outline-none data-[state=open]:animate-in data-[state=open]:fade-in-0"
        >
          <div className="flex h-12 shrink-0 items-center gap-2 px-3">
            <div className="grid min-w-0 flex-1">
              <DialogPrimitive.Title className="truncate text-[13px] font-medium">{name}</DialogPrimitive.Title>
              <DialogPrimitive.Description className="truncate text-[11px] text-white/60" title={path}>
                {[size, path].filter(Boolean).join(" · ")}
              </DialogPrimitive.Description>
            </div>
            {canToggleSource && (
              <ToolButton label={source ? "Show the page" : "Show the source"} onClick={() => setSource(!source)}>
                {source ? <EyeIcon /> : <CodeIcon />}
              </ToolButton>
            )}
            {download && (
              <ToolButton label="Download" onClick={download}>
                <DownloadIcon />
              </ToolButton>
            )}
            <DialogPrimitive.Close asChild>
              <ToolButton label="Close (Esc)">
                <XIcon />
              </ToolButton>
            </DialogPrimitive.Close>
          </div>
          <div
            className="flex min-h-0 flex-1 items-center justify-center px-4 pb-4"
            onClick={(e) => e.target === e.currentTarget && onClose()}
          >
            {load.state === "loading" ? (
              <span className="flex items-center gap-2 text-sm text-white/70">
                <LoaderCircleIcon className="size-4 animate-spin" />
                Loading {name}…
              </span>
            ) : load.state === "error" ? (
              <p className="text-sm text-red-300">{load.message}</p>
            ) : kind === "video" ? (
              <video src={load.url} controls autoPlay playsInline className="max-h-full max-w-full rounded-md bg-black" />
            ) : kind === "audio" ? (
              <audio src={load.url} controls autoPlay className="w-full max-w-xl" />
            ) : kind === "pdf" ? (
              <Panel>
                <Suspense fallback={<p className="p-4 text-muted-foreground">Loading…</p>}>
                  <PdfView bytes={load.bytes} zoom={1} />
                </Suspense>
              </Panel>
            ) : load.text === null ? (
              <div className="grid justify-items-center gap-3 text-sm text-white/70">
                <p>This file can't be shown here.</p>
                <button
                  type="button"
                  onClick={download}
                  className="flex items-center gap-1.5 rounded-md bg-white/10 px-3 py-1.5 text-white hover:bg-white/20"
                >
                  <DownloadIcon className="size-4" />
                  Download
                </button>
              </div>
            ) : kind === "html" && !source ? (
              <HtmlFrame peer={peer} path={path} html={load.text} />
            ) : kind === "markdown" && !source ? (
              <Panel>
                <div className="mx-auto max-w-3xl px-6 py-4 leading-relaxed">
                  <Suspense>
                    <Markdown text={load.text} />
                  </Suspense>
                </div>
              </Panel>
            ) : (
              <Panel>
                <TextLines text={load.text} />
              </Panel>
            )}
          </div>
        </DialogPrimitive.Content>
      </DialogPrimitive.Portal>
    </DialogPrimitive.Root>
  );
}

function Panel({ children }: { children: React.ReactNode }) {
  return <div className="h-full w-full max-w-5xl overflow-auto rounded-md border bg-background text-foreground">{children}</div>;
}

/**
 * An HTML file as its page, in a sandboxed frame from the Worker
 * (/file-frame): its scripts run there, apart from the app. The images,
 * scripts and styles it names beside it on the device come along inline.
 */
function HtmlFrame({ peer, path, html }: { peer: DevicePeer; path: string; html: string }) {
  const frame = useRef<HTMLIFrameElement>(null);
  const [page, setPage] = useState<string | null>(null);

  useEffect(() => {
    let live = true;
    void inlineAssets(peer, dirName(path), html).then((p) => live && setPage(p));
    return () => {
      live = false;
    };
  }, [peer, path, html]);

  useEffect(() => {
    if (page === null) return;
    const onMessage = (e: MessageEvent) => {
      if (e.source !== frame.current?.contentWindow || e.data?.t !== "file-frame-ready") return;
      // The frame's origin is opaque, so "*"; it gets only this page.
      frame.current?.contentWindow?.postMessage({ html: page }, "*");
    };
    window.addEventListener("message", onMessage);
    return () => window.removeEventListener("message", onMessage);
  }, [page]);

  if (page === null) {
    return (
      <span className="flex items-center gap-2 text-sm text-white/70">
        <LoaderCircleIcon className="size-4 animate-spin" />
        Loading the page…
      </span>
    );
  }
  return (
    <iframe
      ref={frame}
      src="/file-frame"
      title={baseName(path)}
      // Scripts, without the app's origin: it can't reach the app's storage or the device.
      sandbox="allow-scripts allow-modals allow-popups"
      className="h-full w-full max-w-6xl rounded-md border-0 bg-white"
    />
  );
}

const ASSET_ATTRS: [selector: string, attr: string][] = [
  ["img[src]", "src"],
  ["script[src]", "src"],
  ['link[rel~="stylesheet"][href]', "href"],
  ['link[rel~="icon"][href]', "href"],
  ["video[src]", "src"],
  ["video[poster]", "poster"],
  ["audio[src]", "src"],
  ["source[src]", "src"],
];

/** The page with the files it names by relative path read from the device, as data: URLs. */
async function inlineAssets(peer: DevicePeer, dir: string, html: string): Promise<string> {
  const doc = new DOMParser().parseFromString(html, "text/html");
  const refs: { el: Element; attr: string; path: string }[] = [];
  for (const [selector, attr] of ASSET_ATTRS) {
    for (const el of doc.querySelectorAll(selector)) {
      const v = el.getAttribute(attr) ?? "";
      // Only plain relative paths: a link to the web or a data: URL loads as it is.
      if (!v || /^[a-z][a-z0-9+.-]*:|^\/\/|^#/i.test(v)) continue;
      const p = localFilePath(v, dir);
      if (p) refs.push({ el, attr, path: p });
    }
  }
  if (refs.length === 0) return html;
  let total = 0;
  const urls = new Map<string, Promise<string | null>>();
  const dataURL = (p: string) => {
    let u = urls.get(p);
    if (!u) {
      u = peer.readFile(p).then(
        ({ bytes }) => {
          total += bytes.length;
          if (total > MAX_INLINED_BYTES) return null;
          return toDataURL(bytes, previewKind(p).mediaType.replace("application/octet-stream", mimeByExt(p)));
        },
        () => null,
      );
      urls.set(p, u);
    }
    return u;
  };
  await Promise.all(
    refs.map(async ({ el, attr, path }) => {
      const u = await dataURL(path);
      if (u) el.setAttribute(attr, u);
    }),
  );
  return `<!doctype html>\n${doc.documentElement.outerHTML}`;
}

function mimeByExt(p: string): string {
  const e = p.slice(p.lastIndexOf(".") + 1).toLowerCase();
  return e === "js" || e === "mjs" ? "text/javascript" : e === "css" ? "text/css" : e === "json" ? "application/json" : "application/octet-stream";
}

async function toDataURL(bytes: Uint8Array<ArrayBuffer>, type: string): Promise<string> {
  const reader = new FileReader();
  return new Promise((resolve, reject) => {
    reader.onload = () => resolve(reader.result as string);
    reader.onerror = () => reject(reader.error);
    reader.readAsDataURL(new Blob([bytes], { type }));
  });
}

function save(url: string, name: string) {
  const link = document.createElement("a");
  link.href = url;
  link.download = name;
  link.click();
}

function ToolButton({ label, children, ...props }: { label: string; children: React.ReactNode } & React.ComponentProps<"button">) {
  return (
    <button
      type="button"
      aria-label={label}
      title={label}
      className={cn(
        "grid size-8 place-items-center rounded-md text-white/80 hover:bg-white/10 hover:text-white disabled:pointer-events-none disabled:opacity-40 [&_svg]:size-4",
      )}
      {...props}
    >
      {children}
    </button>
  );
}
