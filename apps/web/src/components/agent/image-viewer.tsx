import { DownloadIcon, ExternalLinkIcon, MinusIcon, PlusIcon, XIcon } from "lucide-react";
import { Dialog as DialogPrimitive } from "radix-ui";
import { useCallback, useEffect, useRef, useState } from "react";
import { cn } from "@/lib/utils";

const MIN_SCALE = 1;
const MAX_SCALE = 16;

type View = { scale: number; x: number; y: number };
const FIT: View = { scale: 1, x: 0, y: 0 };

/**
 * An image over most of the page, to look at closely: wheel or pinch zooms
 * where the pointer is, drag pans, double-click toggles 1× and 3×, and
 * + / - / 0 on the keyboard zoom in, out and back to fit.
 */
export function ImageViewer({
  open,
  onOpenChange,
  url,
  name,
  detail,
  onDownload,
}: {
  open: boolean;
  onOpenChange: (open: boolean) => void;
  url: string;
  name: string;
  detail?: string;
  onDownload?: () => void;
}) {
  const [view, setView] = useState<View>(FIT);
  const [stage, setStage] = useState<HTMLDivElement | null>(null);
  const pointers = useRef(new Map<number, { x: number; y: number }>());
  const pinch = useRef<{ dist: number } | null>(null);
  const [dragging, setDragging] = useState(false);
  const img = useRef<HTMLImageElement>(null);

  /** Keeps the zoomed image covering the stage: it can't be dragged off screen. */
  const bound = useCallback(
    (v: View): View => {
      const el = img.current;
      if (!stage || !el || v.scale <= 1) return FIT;
      const mx = Math.max(0, (el.offsetWidth * v.scale - stage.clientWidth) / 2);
      const my = Math.max(0, (el.offsetHeight * v.scale - stage.clientHeight) / 2);
      return { scale: v.scale, x: clamp(v.x, -mx, mx), y: clamp(v.y, -my, my) };
    },
    [stage],
  );

  useEffect(() => {
    if (open) setView(FIT);
  }, [open, url]);

  /** Zoom by factor, keeping the point (cx, cy) — client coordinates — still. */
  const zoomAt = useCallback(
    (factor: number, cx?: number, cy?: number) => {
      setView((v) => {
        const scale = clamp(v.scale * factor, MIN_SCALE, MAX_SCALE);
        if (scale === MIN_SCALE) return FIT;
        let px = 0;
        let py = 0;
        if (stage && cx !== undefined && cy !== undefined) {
          const r = stage.getBoundingClientRect();
          px = cx - (r.left + r.width / 2);
          py = cy - (r.top + r.height / 2);
        }
        const k = scale / v.scale;
        return bound({ scale, x: px - (px - v.x) * k, y: py - (py - v.y) * k });
      });
    },
    [stage, bound],
  );

  // Wheel needs a non-passive listener to keep the page from scrolling.
  useEffect(() => {
    if (!stage) return;
    const onWheel = (e: WheelEvent) => {
      e.preventDefault();
      // Trackpad pinch arrives as ctrl+wheel with small deltas.
      const step = e.ctrlKey ? 0.01 : 0.0015;
      zoomAt(Math.exp(-e.deltaY * step), e.clientX, e.clientY);
    };
    stage.addEventListener("wheel", onWheel, { passive: false });
    return () => stage.removeEventListener("wheel", onWheel);
  }, [stage, zoomAt]);

  const onPointerDown = (e: React.PointerEvent) => {
    if (e.button !== 0) return;
    (e.currentTarget as HTMLElement).setPointerCapture(e.pointerId);
    pointers.current.set(e.pointerId, { x: e.clientX, y: e.clientY });
    if (pointers.current.size === 2) pinch.current = { dist: spread(pointers.current) };
    setDragging(true);
  };
  const onPointerMove = (e: React.PointerEvent) => {
    const last = pointers.current.get(e.pointerId);
    if (!last) return;
    const now = { x: e.clientX, y: e.clientY };
    pointers.current.set(e.pointerId, now);
    if (pointers.current.size >= 2 && pinch.current) {
      const dist = spread(pointers.current);
      const mid = middle(pointers.current);
      zoomAt(dist / pinch.current.dist, mid.x, mid.y);
      pinch.current.dist = dist;
      return;
    }
    const dx = now.x - last.x;
    const dy = now.y - last.y;
    setView((v) => (v.scale === 1 ? v : bound({ ...v, x: v.x + dx, y: v.y + dy })));
  };
  const onPointerUp = (e: React.PointerEvent) => {
    pointers.current.delete(e.pointerId);
    if (pointers.current.size < 2) pinch.current = null;
    if (pointers.current.size === 0) setDragging(false);
  };

  const onKeyDown = (e: React.KeyboardEvent) => {
    if (e.key === "+" || e.key === "=") zoomAt(1.5);
    else if (e.key === "-" || e.key === "_") zoomAt(1 / 1.5);
    else if (e.key === "0") setView(FIT);
    else return;
    e.preventDefault();
  };

  const zoomed = view.scale > 1;
  return (
    <DialogPrimitive.Root open={open} onOpenChange={onOpenChange}>
      <DialogPrimitive.Portal>
        <DialogPrimitive.Overlay className="fixed inset-0 z-50 bg-black/90 backdrop-blur-sm data-[state=closed]:animate-out data-[state=closed]:fade-out-0 data-[state=open]:animate-in data-[state=open]:fade-in-0" />
        <DialogPrimitive.Content
          onKeyDown={onKeyDown}
          onOpenAutoFocus={(e) => {
            // Focus the viewer itself, so keys work and no button shows a focus ring.
            e.preventDefault();
            (e.currentTarget as HTMLElement).focus();
          }}
          className="fixed inset-0 z-50 flex flex-col text-white outline-none duration-150 data-[state=closed]:animate-out data-[state=closed]:fade-out-0 data-[state=open]:animate-in data-[state=open]:fade-in-0"
        >
          <div className="flex h-12 shrink-0 items-center gap-2 px-3">
            <div className="grid min-w-0 flex-1">
              <DialogPrimitive.Title className="truncate text-[13px] font-medium">{name}</DialogPrimitive.Title>
              <DialogPrimitive.Description className="truncate text-[11px] text-white/60">
                {detail ?? "Scroll or pinch to zoom, drag to pan"}
              </DialogPrimitive.Description>
            </div>
            <ToolButton label="Zoom out" onClick={() => zoomAt(1 / 1.5)} disabled={!zoomed}>
              <MinusIcon />
            </ToolButton>
            <button
              type="button"
              onClick={() => setView(FIT)}
              title="Fit to screen (0)"
              className="w-12 rounded-md py-1 text-center text-xs tabular-nums text-white/80 hover:bg-white/10 hover:text-white"
            >
              {Math.round(view.scale * 100)}%
            </button>
            <ToolButton label="Zoom in" onClick={() => zoomAt(1.5)} disabled={view.scale >= MAX_SCALE}>
              <PlusIcon />
            </ToolButton>
            <div className="mx-1 h-5 w-px bg-white/20" />
            {onDownload && (
              <ToolButton label="Download" onClick={onDownload}>
                <DownloadIcon />
              </ToolButton>
            )}
            <ToolButton label="Open in new tab" onClick={() => window.open(url, "_blank", "noopener")}>
              <ExternalLinkIcon />
            </ToolButton>
            <DialogPrimitive.Close asChild>
              <ToolButton label="Close (Esc)">
                <XIcon />
              </ToolButton>
            </DialogPrimitive.Close>
          </div>
          <div
            ref={setStage}
            className={cn(
              "relative min-h-0 flex-1 touch-none overflow-hidden select-none",
              zoomed ? (dragging ? "cursor-grabbing" : "cursor-grab") : "cursor-zoom-in",
            )}
            onPointerDown={onPointerDown}
            onPointerMove={onPointerMove}
            onPointerUp={onPointerUp}
            onPointerCancel={onPointerUp}
            onDoubleClick={(e) => (zoomed ? setView(FIT) : zoomAt(3, e.clientX, e.clientY))}
            onClick={(e) => {
              // A click on the empty area around a fitted image closes it.
              if (!zoomed && e.target === e.currentTarget) onOpenChange(false);
            }}
          >
            <img
              ref={img}
              src={url}
              alt={name}
              draggable={false}
              className={cn(
                "absolute inset-0 m-auto max-h-[calc(100%-2rem)] max-w-[calc(100%-2rem)] object-contain will-change-transform",
                !dragging && "transition-transform duration-100 ease-out",
              )}
              style={{ transform: `translate(${view.x}px, ${view.y}px) scale(${view.scale})` }}
            />
          </div>
        </DialogPrimitive.Content>
      </DialogPrimitive.Portal>
    </DialogPrimitive.Root>
  );
}

function ToolButton({
  label,
  children,
  ...props
}: { label: string; children: React.ReactNode } & React.ComponentProps<"button">) {
  return (
    <button
      type="button"
      aria-label={label}
      title={label}
      className="grid size-8 place-items-center rounded-md text-white/80 hover:bg-white/10 hover:text-white disabled:pointer-events-none disabled:opacity-40 [&_svg]:size-4"
      {...props}
    >
      {children}
    </button>
  );
}

function clamp(n: number, lo: number, hi: number) {
  return Math.min(hi, Math.max(lo, n));
}

type Point = { x: number; y: number };

/** The first two pointers down (a pinch only looks at two). */
function pair(p: Map<number, Point>): [Point, Point] {
  const [a = { x: 0, y: 0 }, b = a] = [...p.values()];
  return [a, b];
}

function spread(p: Map<number, Point>) {
  const [a, b] = pair(p);
  return Math.hypot(a.x - b.x, a.y - b.y) || 1;
}

function middle(p: Map<number, Point>) {
  const [a, b] = pair(p);
  return { x: (a.x + b.x) / 2, y: (a.y + b.y) / 2 };
}
