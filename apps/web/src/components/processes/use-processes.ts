import type { Process } from "@everywhere/protocol";
import { useEffect, useRef, useState } from "react";
import { type DevicePeer, useRpc } from "@/lib/peer";
import { failed, isRunning } from "./progress";

/** A process that finishes cleanly stays this long, so you see it end, then goes. */
const ENDED_SHOWN_MS = 3000;

/** A thread's processes, refetched when they change. */
export function useProcesses(peer: DevicePeer, threadId: string, enabled = true) {
  const list = useRpc(peer, "processes.list", { threadId }, [], enabled);
  const { refetch } = list;
  useEffect(() => {
    if (!enabled) return;
    return peer.onEvent((e) => {
      if (e.event === "processes.changed" && e.threadId === threadId) refetch();
    });
  }, [peer, threadId, refetch, enabled]);
  return list;
}

/**
 * The processes worth showing: those running, and those that failed (until
 * dismissed). One that finishes cleanly (exited 0, stopped, a tracker done)
 * shows a moment longer, if it was seen running, then goes; the daemon still
 * keeps it for Claude's tools. Timed by when this page saw it end, not by
 * the device's clock.
 */
export function useShownProcesses(all: Process[]): Process[] {
  // By id: "running" while seen running, then when it was seen ended.
  const seen = useRef(new Map<string, "running" | number>());
  const [, tick] = useState(0);
  const now = Date.now();
  let next = Infinity;
  const shown = all.filter((p) => {
    if (isRunning(p)) {
      seen.current.set(p.id, "running");
      return true;
    }
    if (failed(p)) return true;
    let ended = seen.current.get(p.id);
    if (ended === "running") seen.current.set(p.id, (ended = now));
    if (typeof ended !== "number" || now - ended >= ENDED_SHOWN_MS) return false;
    next = Math.min(next, ended + ENDED_SHOWN_MS);
    return true;
  });
  useEffect(() => {
    if (next === Infinity) return;
    const t = setTimeout(() => tick((n) => n + 1), next - Date.now() + 20);
    return () => clearTimeout(t);
  }, [next]);
  return shown;
}
