// The Scratch folder, pinned at the top of the sidebar's Projects list
// whatever the sort or grouping: the Scratch threads in use on every device,
// pinned then newest first, and a + listing each device with the threads it
// can start. Idle and done ones are under an "N earlier" row that opens in
// place (and on each device's page).

import type { ThreadKind } from "@everywhere/protocol";
import { useNavigate } from "@tanstack/react-router";
import { ChevronRightIcon, FolderIcon, HistoryIcon, PinIcon, PlusIcon } from "lucide-react";
import { Fragment, useState } from "react";
import { canScratch, deviceName, scratchProject, scratchThreads, startScratch, threadRecency } from "@/components/scratch";
import { Button } from "@/components/ui/button";
import {
  DropdownMenu,
  DropdownMenuContent,
  DropdownMenuLabel,
  DropdownMenuSeparator,
  DropdownMenuTrigger,
} from "@/components/ui/dropdown-menu";
import type { DeviceContextValue } from "@/components/device-context";
import { SCRATCH_IDLE_AFTER_MS } from "@/lib/idle-threads";
import { cn, errorMessage } from "@/lib/utils";
import type { SidebarSectionProps } from "../types";

/** In the sidebar's collapsed set when the folder is closed: it starts open, like a project. */
const CLOSED_KEY = "scratch:closed";

export function ScratchSection({ entries, collapsed, toggle, threadRow, split, newThreadItems, onError }: SidebarSectionProps) {
  const navigate = useNavigate();
  const [earlierOpen, setEarlierOpen] = useState(false);
  const devices = entries.filter((e) => !!scratchProject(e)).sort((a, b) => deviceName(a).localeCompare(deviceName(b)));
  if (devices.length === 0) return null;
  const startable = devices.filter(canScratch);

  async function start(entry: DeviceContextValue, kind: ThreadKind) {
    onError(null);
    try {
      const t = await startScratch(entry, kind);
      if (collapsed.has(CLOSED_KEY)) toggle(CLOSED_KEY);
      await navigate({ to: "/d/$deviceId/t/$threadId", params: { deviceId: entry.deviceId, threadId: t.id } });
    } catch (e) {
      onError(errorMessage(e));
    }
  }

  // What's in use (pinned, or neither done nor idle a while), and the rest, tucked under "earlier".
  const parts = devices.map((entry) => ({ entry, ...split(entry, scratchThreads(entry), SCRATCH_IDLE_AFTER_MS) }));
  const active = parts
    .flatMap(({ entry, listed }) => listed.map((t) => ({ entry, t })))
    .sort((a, b) => Number(!!b.t.pinnedAt) - Number(!!a.t.pinnedAt) || threadRecency(b.t) - threadRecency(a.t));
  const earlier = parts
    .flatMap(({ entry, done, idle }) => [...done, ...idle].map((t) => ({ entry, t })))
    .sort((a, b) => threadRecency(b.t) - threadRecency(a.t));
  const isCollapsed = collapsed.has(CLOSED_KEY);
  const detail = (entry: DeviceContextValue) => (devices.length > 1 ? deviceName(entry) : undefined);

  return (
    <ul className="mb-px flex flex-col gap-px">
      <li>
        <div className="group flex h-7 items-center rounded-md pr-1 hover:bg-accent/60 pointer-coarse:h-10">
          <button
            type="button"
            onClick={() => toggle(CLOSED_KEY)}
            className="flex h-full min-w-0 flex-1 items-center gap-1.5 rounded-md pl-1.5 text-left focus-visible:ring-2 focus-visible:ring-ring/60 focus-visible:outline-none"
            aria-expanded={!isCollapsed}
            title="Scratch: each thread works in a fresh folder of its own, on its device"
          >
            <ChevronRightIcon
              className={cn("size-3 shrink-0 text-muted-foreground transition-transform", !isCollapsed && "rotate-90")}
            />
            <FolderIcon className="size-3.5 shrink-0 text-muted-foreground" />
            <span className="truncate">Scratch</span>
            {isCollapsed && active.length > 0 && (
              <span className="text-xs text-muted-foreground tabular-nums">{active.length}</span>
            )}
            <PinIcon
              className="ml-auto size-3 shrink-0 text-muted-foreground/60 pointer-fine:group-hover:hidden pointer-fine:group-has-data-[state=open]:hidden"
              aria-label="Pinned"
            />
          </button>
          <DropdownMenu>
            <DropdownMenuTrigger asChild>
              <Button
                variant="ghost"
                size="icon-sm"
                disabled={startable.length === 0}
                className="hidden group-hover:inline-flex focus-visible:inline-flex data-[state=open]:inline-flex pointer-coarse:inline-flex pointer-coarse:size-8"
                aria-label="New Scratch thread"
                title="New Scratch thread, in a fresh folder"
              >
                <PlusIcon />
              </Button>
            </DropdownMenuTrigger>
            <DropdownMenuContent align="start">
              {startable.map((entry, i) => (
                <Fragment key={entry.deviceId}>
                  {i > 0 && <DropdownMenuSeparator />}
                  <DropdownMenuLabel>{startable.length > 1 ? `On ${deviceName(entry)}` : "New in a fresh Scratch folder"}</DropdownMenuLabel>
                  {newThreadItems(entry, (kind) => void start(entry, kind))}
                </Fragment>
              ))}
            </DropdownMenuContent>
          </DropdownMenu>
        </div>
        {!isCollapsed && (
          <ul className="flex flex-col gap-px pb-1">
            {active.map(({ entry, t }) => threadRow(entry, t, { detail: detail(entry) }))}
            {earlier.length > 0 && (
              <li>
                <button
                  type="button"
                  onClick={() => setEarlierOpen((o) => !o)}
                  aria-expanded={earlierOpen}
                  title="Done, or untouched for a day or more. Nothing in them is stopped or deleted; Pin one to keep it listed."
                  className="flex h-6 w-full items-center gap-1.5 rounded-md pr-2 pl-7 text-xs text-muted-foreground hover:bg-accent/60 hover:text-foreground focus-visible:ring-2 focus-visible:ring-ring/60 focus-visible:outline-none pointer-coarse:h-9"
                >
                  <HistoryIcon className="size-3.5 shrink-0" />
                  <span className="tabular-nums">{earlier.length} earlier</span>
                  <ChevronRightIcon className={cn("ml-auto size-3 shrink-0 transition-transform", earlierOpen && "rotate-90")} />
                </button>
              </li>
            )}
            {earlierOpen && earlier.map(({ entry, t }) => threadRow(entry, t, { idle: true, detail: detail(entry) }))}
          </ul>
        )}
      </li>
    </ul>
  );
}
