import { Link } from "@tanstack/react-router";
import type { Tab, TabKind } from "@everywhere/protocol";
import {
  ArrowLeftRightIcon,
  CheckIcon,
  ChevronDownIcon,
  Columns2Icon,
  LayoutGridIcon,
  Maximize2Icon,
  PanelRightCloseIcon,
  PencilIcon,
  PlusIcon,
  PuzzleIcon,
  XIcon,
} from "lucide-react";
import { Fragment, useCallback, useEffect, useMemo, useRef, useState } from "react";
import { CenteredMessage } from "@/components/centered-message";
import { ConfirmDialog } from "@/components/confirm-dialog";
import { OpenLinkContext, RunInTerminalContext } from "@/components/agent/markdown-context";
import { CellFocusContext } from "@/components/cell-focus";
import { useDevice } from "@/components/device-context";
import { useFleet } from "@/components/fleet";
import { KindIcon } from "@/components/kind-icon";
import { deviceName, threadRecency } from "@/components/scratch";
import { RenameDialog } from "@/components/rename-dialog";
import { SplitArea } from "@/components/split-area";
import { Button } from "@/components/ui/button";
import {
  DropdownMenu,
  DropdownMenuContent,
  DropdownMenuItem,
  DropdownMenuLabel,
  DropdownMenuSeparator,
  DropdownMenuTrigger,
} from "@/components/ui/dropdown-menu";
import { sendToComposer } from "@/lib/composer-inbox";
import { hub } from "@/lib/hub";
import { useRpc } from "@/lib/peer";
import { touchThread } from "@/lib/idle-threads";
import { isInputKey, retainThread, visitThread } from "@/lib/recent-threads";
import { MAX_CELLS, useOpenBeside, useThreadGrid } from "@/lib/thread-grid";
import { loadLayout, saveLayout } from "@/lib/thread-layout";
import { desktop } from "@/lib/desktop";
import { openWebTab } from "@/lib/web-tabs";
import { cn, errorMessage } from "@/lib/utils";
import { FilePreviewProvider } from "@/components/files/file-preview";
import { createThreadBus } from "@/plugins/bus";
import { useExternalPlugins } from "@/plugins/external";
import { agentViewKinds, isAgentKind } from "@/plugins/builtin/agent";
import { BUILTIN, builtinTabKind, devicePlugins, tabKinds } from "@/plugins/registry";
import {
  isLocal,
  type LocalTab,
  type OpenTabOptions,
  type Pane,
  type PaneContext,
  type PromptOptions,
  type SlotName,
  type TabKindDef,
  type ThreadContext,
} from "@/plugins/types";

/** A kind no plugin here provides: its tab still shows, saying why it can't. */
function unknownKind(kind: TabKind): TabKindDef {
  return {
    kind,
    title: kind,
    icon: PuzzleIcon,
    menu: false,
    render: () => (
      <CenteredMessage
        title="This tab's plugin isn't available"
        body={`Showing a "${kind}" tab needs a plugin this device or this version of the app doesn't have.`}
      />
    ),
  };
}

/** What a thread view shows: the tab in front (the thread itself if absent), and one beside it. */
export interface ThreadTabs {
  tab?: string;
  split?: string;
}

/**
 * A thread's page: its tabs along the top, and the panes. The workspace shows
 * one, or several side by side (see thread-grid); only the focused one
 * counts as the thread you're looking at.
 */
export function ThreadView({
  deviceId,
  threadId,
  tab: tabParam,
  split: splitParam,
  onShow,
  focused = true,
  cell,
}: {
  deviceId: string;
  threadId: string;
  tab?: string;
  split?: string;
  /** Shows other tabs (replacing, as the URL does, rather than adding to history). */
  onShow: (tabs: ThreadTabs) => void;
  /** The one you're working in, when several threads are shown. */
  focused?: boolean;
  /** Shown beside other threads: its bar names it, and it can be closed. */
  cell?: { onClose: () => void; onSingle: () => void };
}) {
  const entry = useDevice();
  const { device, peer, conn, threads, projects, info } = entry;
  const features = info.data?.features ?? [];
  const thread = threads.data?.find((t) => t.id === threadId);
  const project = thread && projects.data?.find((p) => p.id === thread.projectId);
  const scratch = projects.data?.find((p) => p.isScratch);
  const inScratch = !!project?.isScratch;
  const archived = !!thread?.archivedAt;
  const canTab = features.includes("tabs") && !archived;
  const tabs = useRpc(peer, "tabs.list", { threadId }, ["threads.changed"], canTab);
  const workdir = useRpc(peer, "threads.workdir", { id: threadId }, ["threads.changed"], canTab);

  // The plugins this device has: built-ins it runs, and external ones with a web part.
  const external = useExternalPlugins(entry);
  const plugins = useMemo(() => devicePlugins(info.data, external), [info.data, external]);
  // Built-ins' tab kinds, and other agents' (drawn with the agent view).
  const kinds = useMemo(() => [...tabKinds(plugins), ...agentViewKinds(info.data?.plugins)], [plugins, info.data?.plugins]);
  const kindOf = (kind: TabKind): TabKindDef => kinds.find((k) => k.kind === kind) ?? builtinTabKind(kind) ?? unknownKind(kind);
  // One tab per kind, except kinds a thread wants several of (web pages, terminals).
  const multipleKinds = new Set(kinds.filter((k) => k.multiple).map((k) => k.kind));

  // Daemons from before tabs still have their project's browser, as a fixed tab.
  const legacyBrowser = !!info.data && !features.includes("tabs") && !archived && !!thread;
  const legacyTab: Tab | undefined =
    legacyBrowser && thread
      ? { ...thread, id: `${thread.id}:browser`, kind: "browser", name: "Browser", parentId: thread.id }
      : undefined;
  // Tabs only this browser knows of (web pages), from plugins that keep them. Every
  // built-in's hook runs, in a fixed order, whether or not the device has it.
  const localByPlugin = BUILTIN.map((p) => (p.localTabs ? p.localTabs.use(deviceId, threadId) : []));
  const localPanes: LocalTab[] = archived ? [] : localByPlugin.flat();
  const localOwner = (t: LocalTab) => BUILTIN[localByPlugin.findIndex((l) => l.some((x) => x.id === t.id))];
  const panes: Pane[] = thread
    ? [thread, ...(canTab ? (tabs.data ?? []) : []), ...(legacyTab ? [legacyTab] : []), ...localPanes]
    : [];
  // A tab that's gone (closed elsewhere) falls back to the thread.
  const primary = panes.find((p) => p.id === tabParam) ?? thread;
  // Split view: a second pane beside (or, narrow, below) the first.
  const splitPane = splitParam && splitParam !== primary?.id ? panes.find((p) => p.id === splitParam) : undefined;
  // The pane you last touched: tab clicks go there.
  const [focusSide, setFocusSide] = useState<"primary" | "split">("primary");
  const side = splitPane ? focusSide : "primary";
  const active = side === "split" ? splitPane : primary;
  const show = (primaryId: string, splitId?: string) =>
    onShow({
      ...(primaryId === threadId ? {} : { tab: primaryId }),
      ...(splitId && splitId !== primaryId ? { split: splitId } : {}),
    });
  /** A tab the user picked: into the focused pane, unless it's shown already. */
  const select = (id: string) => {
    if (id === primary?.id) return setFocusSide("primary");
    if (id === splitPane?.id) return setFocusSide("split");
    if (splitPane && side === "split") show(primary!.id, id);
    else show(id, splitPane?.id);
  };
  /**
   * A pane something opened (a link, a process, an annotation's claude
   * tab): shown, and with a split, beside the one you're working in rather
   * than in its place.
   */
  const setActive = (id: string) => {
    if (id === primary?.id) return setFocusSide("primary");
    if (id === splitPane?.id) return setFocusSide("split");
    if (splitPane && side === "primary") show(primary!.id, id);
    else if (splitPane) show(id, splitPane.id);
    else show(id);
  };
  const openSplit = (id: string) => {
    show(primary!.id, id);
    setFocusSide("split");
  };
  const closeSplit = () => {
    // The focused pane stays.
    show(active!.id);
    setFocusSide("primary");
  };

  // Panes stay mounted once opened, so switching tabs keeps a terminal's
  // scrollback and a claude draft; kinds that ask to are unmounted when hidden.
  const [opened, setOpened] = useState<Set<string>>(() => new Set());
  const activeId = primary?.id;
  const splitId = splitPane?.id;
  // The thread's plugins talk to each other on its bus.
  const bus = useMemo(() => createThreadBus(), [threadId]);
  // Before the effect below, so a new thread starts empty and then opens.
  useEffect(() => {
    setOpened(new Set());
    setFocusSide("primary");
  }, [threadId]);
  // Opened without a tab named (from the sidebar, say), a thread is laid out
  // as it was last left in this browser. Until the URL names a tab again,
  // the layout isn't saved over.
  const restoring = useRef<string | null>(null);
  useEffect(() => {
    if (tabParam || splitParam) return;
    const saved = loadLayout(deviceId, threadId);
    const tab = saved?.tab && saved.tab !== threadId ? saved.tab : undefined;
    const split = saved?.split && saved.split !== (tab ?? threadId) ? saved.split : undefined;
    if (!tab && !split) return;
    restoring.current = threadId;
    show(tab ?? threadId, split);
    if (split && saved?.focus) setFocusSide(saved.focus);
    // Only when the thread changes: later, an empty URL is the user's choice.
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [deviceId, threadId]);
  useEffect(() => {
    if (restoring.current === threadId && !tabParam && !splitParam) return;
    restoring.current = null;
    saveLayout(deviceId, threadId, { tab: tabParam, split: splitParam, focus: splitParam ? focusSide : undefined });
  }, [deviceId, threadId, tabParam, splitParam, focusSide]);
  const savedRatio = useMemo(() => loadLayout(deviceId, threadId)?.ratio, [deviceId, threadId]);
  // Opening a thread gives it a tab along the top (the preview tab, unless it
  // has one already), and counts as touching it, for the sidebar's idle threads.
  // The daemon hears of it too (feature pin), so every device's sidebar agrees.
  const threadName = thread?.name;
  const threadKind = thread?.kind;
  const canSee = features.includes("pin") && conn.state === "connected" && !!threadName;
  // Beside others, the thread in focus is the one visited.
  useEffect(() => {
    if (!threadName || !threadKind || !focused) return;
    visitThread(deviceId, threadId, { name: threadName, kind: threadKind });
    touchThread(deviceId, threadId);
  }, [deviceId, threadId, threadName, threadKind, focused]);
  useEffect(() => {
    if (canSee) void peer.call("threads.seen", { id: threadId }).catch(() => {});
  }, [peer, threadId, canSee]);
  // Doing something in the thread keeps its tab, so opening another thread doesn't replace it.
  const keep = () => retainThread(deviceId, threadId);
  // No push notifications about the thread on screen (the focused one, beside others).
  useEffect(() => {
    if (!focused) return;
    hub.setThread({ deviceId, threadId });
    return () => hub.setThread(null);
  }, [deviceId, threadId, focused]);
  useEffect(() => {
    for (const id of [activeId, splitId]) {
      if (id) setOpened((s) => (s.has(id) ? s : new Set(s).add(id)));
    }
  }, [activeId, splitId]);

  // What panes report for the header's status (a terminal's writer role).
  const [reports, setReports] = useState<Record<string, unknown>>({});
  const [error, setError] = useState<string | null>(null);
  const [renaming, setRenaming] = useState<Pane | null>(null);
  const [asking, setAsking] = useState<(PromptOptions & { resolve: (v: string | null) => void }) | null>(null);
  const [closing, setClosing] = useState<{ pane: Tab; title: string; description: string; confirmLabel: string } | null>(
    null,
  );
  const closedAt = useRef<Record<string, number>>({});
  const openingTab = useRef<Record<string, boolean>>({});

  const restore = async () => {
    setError(null);
    try {
      await peer.call("threads.archive", { id: threadId, archived: false });
      threads.refetch();
    } catch (e) {
      setError(errorMessage(e));
    }
  };

  const openTab = async (kind: TabKind, opts: OpenTabOptions = {}): Promise<Tab | undefined> => {
    const focus = opts.focus ?? true;
    const single = !multipleKinds.has(kind) && !opts.another;
    // The thread is its own kind's tab (a Claude thread has its Claude).
    const existing = single && (thread?.kind === kind ? (thread as Tab) : tabs.data?.find((t) => t.kind === kind));
    if (existing) {
      if (focus) setActive(existing.id);
      return existing;
    }
    if (single && openingTab.current[kind]) return undefined;
    openingTab.current[kind] = true;
    setError(null);
    try {
      const extra = (await kindOf(kind).createParams?.()) ?? {};
      // Another of a kind the thread has: numbered, so the tabs tell apart (Terminal 2).
      const have = (thread?.kind === kind ? 1 : 0) + (tabs.data?.filter((t) => t.kind === kind).length ?? 0);
      const name = opts.name ?? (have > 0 ? `${kindOf(kind).title} ${have + 1}` : undefined);
      const t = await peer.call("tabs.create", {
        threadId,
        kind,
        ...extra,
        ...(name ? { name } : {}),
        ...(opts.input ? { input: opts.input } : {}),
      });
      if (opts.state) await peer.call("tabs.setState", { id: t.id, state: opts.state });
      tabs.refetch();
      if (focus) setActive(t.id);
      return t as Tab;
    } catch (e) {
      setError(errorMessage(e));
      return undefined;
    } finally {
      openingTab.current[kind] = false;
    }
  };

  // Opens a terminal tab with a command typed in (not run), e.g. one that needs sudo.
  // Kept referentially stable via a ref so Markdown CodeBlocks don't re-render on every ThreadView render.
  const openTabRef = useRef(openTab);
  openTabRef.current = openTab;
  const runInTerminalFn = useCallback(
    (command: string) => void openTabRef.current("terminal", { name: "Terminal", input: command, another: true }),
    [],
  );
  const runInTerminal = canTab && features.includes("scratch") ? runInTerminalFn : null;

  // A shown tab closing: with a split, the other pane takes the view; else its neighbour.
  const leave = (t: Pane) => {
    if (t.id === splitPane?.id) {
      show(primary!.id);
      setFocusSide("primary");
      return;
    }
    if (t.id !== primary?.id) return;
    if (splitPane) {
      show(splitPane.id);
      setFocusSide("primary");
      return;
    }
    const i = panes.findIndex((p) => p.id === t.id);
    show((panes[i + 1] ?? panes[i - 1] ?? thread!).id);
  };

  /** Closes a tab; by itself means the tab closed on its own, not the user (it may open again). */
  const closeTab = async (t: Pane, byItself = false) => {
    if (isLocal(t)) {
      leave(t);
      localOwner(t)?.localTabs?.close(deviceId, threadId, t.id);
      return;
    }
    if (!byItself) closedAt.current[t.kind] = Date.now();
    leave(t);
    await peer.call("tabs.close", { id: t.id });
    tabs.refetch();
  };

  /** Closes a tab the user asked to close, asking first if its kind says to. */
  const requestClose = (p: Pane) => {
    keep();
    const confirm = !isLocal(p) ? kindOf(p.kind).confirmClose?.(p) : null;
    if (confirm) setClosing({ pane: p as Tab, ...confirm });
    else void closeTab(p).catch((e: unknown) => setError(errorMessage(e)));
  };

  // Links (a process's web UI, one in Claude's reply) open as a web tab in the
  // desktop app, not in the device's browser: you're the one looking. A
  // browser can't show most sites inside a page, so there they get a new
  // browser tab.
  const openUrl = (url: string, opts: { fresh?: boolean; background?: boolean } = {}) => {
    if (!desktop && url !== "about:blank") {
      window.open(url, "_blank", "noopener,noreferrer");
      return;
    }
    const t = openWebTab(deviceId, threadId, url, opts);
    keep();
    if (!opts.background) setActive(t.id);
  };
  const openUrlRef = useRef(openUrl);
  openUrlRef.current = openUrl;
  const openLinkFn = useCallback((url: string) => openUrlRef.current(url), []);

  // Annotations go to the thread's claude, or else the last claude tab
  // opened here (only a mounted one has a composer to take them).
  const isAgent = (kind: string) => isAgentKind(kind, info.data?.plugins);
  const claudeTarget =
    thread && isAgent(thread.kind)
      ? thread.id
      : [...opened].reverse().find((id) => {
          const p = panes.find((p) => p.id === id);
          return !!p && isAgent(p.kind);
        });

  const ctx: ThreadContext | undefined = thread && {
    deviceId,
    threadId,
    thread,
    project,
    scratchProject: scratch,
    entry,
    peer,
    generation: conn.generation,
    info: info.data,
    deviceName: device.name || info.data?.hostname || "the device",
    workdir: workdir.data,
    cwd: workdir.data?.path ?? thread.scratchDir ?? project?.path,
    inScratch,
    archived,
    canTab,
    tabs: tabs.data ?? [],
    hasPlugin: (id) => plugins.some((p) => p.id === id),
    hasFeature: (f) => features.includes(f),
    keep,
    setActive,
    openTab,
    closedRecently: (kind, ms) => Date.now() - (closedAt.current[kind] ?? 0) < ms,
    openUrl,
    sendToClaude: claudeTarget
      ? (draft) => {
          if (!sendToComposer(claudeTarget, draft)) return false;
          keep();
          setActive(claudeTarget);
          return true;
        }
      : undefined,
    prompt: (o) => new Promise((resolve) => setAsking({ ...o, resolve })),
    error,
    setError,
    restore,
    emit: bus.emit,
    on: bus.on,
  };
  // Plugins' handlers get the page as it is when the event comes.
  const ctxRef = useRef(ctx);
  ctxRef.current = ctx;
  useEffect(() => {
    const offs = plugins.flatMap((p) =>
      Object.entries(p.on ?? {}).map(([event, fn]) =>
        bus.on(event as never, (payload: never) => {
          const c = ctxRef.current;
          if (c) (fn as (payload: unknown, ctx: ThreadContext) => void)(payload, c);
        }),
      ),
    );
    return () => offs.forEach((off) => off());
  }, [bus, plugins]);

  const paneContext = (p: Pane): PaneContext => ({
    ...ctx!,
    pane: p,
    shown: p.id === primary?.id || p.id === splitPane?.id,
    setTabState: (state) => void peer.call("tabs.setState", { id: p.id, state }).catch(() => {}),
    slot: (name: SlotName) =>
      plugins.map((pl) => {
        const fn = pl.slots?.[name];
        return fn ? <Fragment key={pl.id}>{fn(paneContext(p))}</Fragment> : null;
      }),
    report: (value) => setReports((r) => (r[p.id] === value ? r : { ...r, [p.id]: value })),
    close: (o) =>
      o?.byItself ? void closeTab(p, true).catch((e: unknown) => setError(errorMessage(e))) : requestClose(p),
    plugins,
  });

  // Input to a pane keeps the thread's tab. (Claude panes report sends
  // themselves: typing a draft isn't enough.)
  const inputCapture = (capture: "keys" | "all") => ({
    onKeyDownCapture: (e: React.KeyboardEvent) => isInputKey(e) && keep(),
    onPasteCapture: keep,
    onDropCapture: keep,
    // Phone keyboards type through input events, without telling keydown the key.
    onInputCapture: keep,
    ...(capture === "all" ? { onPointerDownCapture: keep } : {}),
  });

  if (threads.data && !thread) {
    return (
      <CenteredMessage title="Thread not found" body="It may have been deleted from another client.">
        <Button variant="outline" size="sm" asChild>
          <Link to="/">Back to projects</Link>
        </Button>
      </CenteredMessage>
    );
  }

  const activeKind = active && kindOf(active.kind);
  const newTabKinds = kinds.filter((k) => k.menu !== false && (k.local ? !archived : canTab));

  return (
    <CellFocusContext.Provider value={focused}>
    <div className="flex h-full min-h-0 flex-col">
      {thread && (
        // The thread's bar: its tabs, then what plugins put in its header and its status.
        // On phones it leaves room for the sidebar's button.
        <div className="flex h-11 shrink-0 items-stretch border-b bg-sidebar pl-12 md:h-8 md:pl-0">
          {/* Beside other threads, each says which it is. */}
          {cell && (
            <div
              className={cn(
                "flex max-w-48 shrink-0 items-center gap-1.5 border-r px-2.5 text-xs max-md:hidden",
                focused ? "text-foreground" : "text-muted-foreground",
              )}
              title={thread.name}
            >
              <KindIcon kind={thread.kind} deviceId={deviceId} className={cn("size-3.5 shrink-0", focused && "text-primary")} />
              <span className="truncate font-medium">{thread.name}</span>
            </div>
          )}
          <div
            role="tablist"
            aria-label="Tabs"
            className={cn("flex min-w-0 items-stretch overflow-x-auto max-md:hidden", !(canTab || legacyBrowser) && "hidden")}
          >
            {panes.map((p) => {
              const local = isLocal(p);
              const closable = !!p.parentId && (canTab || local);
              return (
                <TabButton
                  key={p.id}
                  pane={p}
                  kind={kindOf(p.kind)}
                  active={p.id === active?.id}
                  shown={p.id === primary?.id || p.id === splitPane?.id}
                  split={!!splitPane}
                  badge={kindOf(p.kind).badge?.(p, thread)}
                  onSelect={() => select(p.id)}
                  onRename={closable ? () => (keep(), setRenaming(p)) : undefined}
                  onClose={closable ? () => requestClose(p) : undefined}
                />
              );
            })}
          </div>
          {/* Phones: one menu of the tabs, opening new ones too, in place of the strip. */}
          {(canTab || legacyBrowser) && active && (
            <TabMenu
              panes={panes}
              active={active}
              kindOf={kindOf}
              badge={(p) => kindOf(p.kind).badge?.(p, thread)}
              closable={(p) => !!p.parentId && (canTab || isLocal(p))}
              onSelect={select}
              onClose={requestClose}
              onRename={(p) => (keep(), setRenaming(p))}
              newKinds={(canTab || !archived) && ctx ? newTabKinds : []}
              onNew={(k) => {
                keep();
                if (k.create) void k.create(ctx!);
                else void openTab(k.kind);
              }}
              onCloseSplit={splitPane ? closeSplit : undefined}
            />
          )}
          {(canTab || !archived) && newTabKinds.length > 0 && ctx && (
            <DropdownMenu>
              <DropdownMenuTrigger asChild>
                <Button variant="ghost" size="icon-sm" className="mx-1 self-center max-md:hidden" aria-label="New tab" title="New tab">
                  <PlusIcon />
                </Button>
              </DropdownMenuTrigger>
              <DropdownMenuContent align="start">
                {newTabKinds.map((k) => {
                  const Icon = k.icon;
                  return (
                    <DropdownMenuItem
                      key={k.kind}
                      onSelect={() => {
                        keep();
                        if (k.create) void k.create(ctx);
                        else void openTab(k.kind);
                      }}
                    >
                      <Icon />
                      {k.title}
                      {k.create ? "…" : ""}
                    </DropdownMenuItem>
                  );
                })}
              </DropdownMenuContent>
            </DropdownMenu>
          )}
          <div className="ml-auto flex min-w-0 shrink-0 items-center gap-2 pr-1 pl-2">
          {error && !archived && (
            <span className="min-w-0 max-w-64 truncate text-xs text-destructive" title={error}>
              {error}
            </span>
          )}
          {ctx && plugins.flatMap((p) => (p.threadHeader ?? []).map((Item, i) => <Item key={`${p.id}:${i}`} ctx={ctx} />))}
          {archived ? (
            <span className="shrink-0 rounded-sm bg-muted px-1.5 py-0.5 text-xs text-muted-foreground">Archived</span>
          ) : (
            // Phones need the width for tabs; the agent's state shows in its pane.
            <span className="hidden md:contents">{active && activeKind?.status?.(active, reports[active.id])}</span>
          )}
          <GridMenu deviceId={deviceId} threadId={threadId} cell={cell} />
          {/* Out of the menu, so leaving the grid is one tap, on phones too. */}
          {cell && (
            <Button
              variant="ghost"
              size="icon-sm"
              className="self-center"
              aria-label="Close this thread here"
              title="Close this thread here (it stays in the sidebar)"
              onClick={cell.onClose}
            >
              <XIcon />
            </Button>
          )}
          {splitPane && (
            <Button
              variant="ghost"
              size="icon-sm"
              className="self-center"
              aria-label="Close split"
              title="Close split: keep only the tab you're in"
              onClick={closeSplit}
            >
              <PanelRightCloseIcon />
            </Button>
          )}
          {panes.length > 1 && (
            <DropdownMenu>
              <DropdownMenuTrigger asChild>
                <Button
                  variant="ghost"
                  size="icon-sm"
                  className={cn("mr-1 self-center max-md:hidden", splitPane && "text-primary")}
                  aria-label="Split view"
                  title="Split view: two tabs at once"
                >
                  <Columns2Icon />
                </Button>
              </DropdownMenuTrigger>
              <DropdownMenuContent align="end" className="max-h-80 overflow-y-auto">
                {panes
                  .filter((p) => p.id !== primary?.id && p.id !== splitPane?.id)
                  .map((p) => {
                    const k = kindOf(p.kind);
                    const Icon = k.icon;
                    return (
                      <DropdownMenuItem
                        key={p.id}
                        onSelect={() => (splitPane ? select(p.id) : openSplit(p.id))}
                      >
                        <Icon />
                        <span className="truncate">{paneLabel(p, k)}</span>
                        <span className="ml-auto pl-3 text-xs text-muted-foreground">{splitPane ? "here" : "beside"}</span>
                      </DropdownMenuItem>
                    );
                  })}
                {splitPane && (
                  <>
                    <DropdownMenuSeparator />
                    <DropdownMenuItem onSelect={() => (show(splitPane.id, primary!.id), setFocusSide(side === "split" ? "primary" : "split"))}>
                      <ArrowLeftRightIcon />
                      Swap sides
                    </DropdownMenuItem>
                    <DropdownMenuItem onSelect={closeSplit}>
                      <XIcon />
                      Close split
                    </DropdownMenuItem>
                  </>
                )}
              </DropdownMenuContent>
            </DropdownMenu>
          )}
          </div>
        </div>
      )}
      <FilePreviewProvider peer={peer} cwd={ctx?.cwd} home={info.data?.home}>
      <OpenLinkContext.Provider value={thread && !archived && desktop ? openLinkFn : null}>
      <RunInTerminalContext.Provider value={runInTerminal}>
      {/* Panes wait for the thread list, so a claude thread never flashes a terminal. */}
      <SplitArea
        // Each thread has its own divider.
        key={threadId}
        initialRatio={savedRatio}
        onRatio={(ratio) => saveLayout(deviceId, threadId, { ratio })}
        split={!!splitPane}
        focused={side}
        onFocus={setFocusSide}
        items={
          ctx
            ? panes
                .filter(
                  (p) =>
                    p.id === primary?.id || p.id === splitPane?.id || (!kindOf(p.kind).unmountHidden && opened.has(p.id)),
                )
                .map((p) => {
                  const k = kindOf(p.kind);
                  return {
                    id: p.id,
                    side: p.id === primary?.id ? "primary" : p.id === splitPane?.id ? "split" : "hidden",
                    node: k.render(paneContext(p)),
                    props: { role: "tabpanel", ...(k.capture ? inputCapture(k.capture) : {}) },
                  };
                })
            : []
        }
      />
      </RunInTerminalContext.Provider>
      </OpenLinkContext.Provider>
      </FilePreviewProvider>
      <RenameDialog
        open={!!renaming}
        onOpenChange={(o) => !o && setRenaming(null)}
        title="Rename tab"
        initial={renaming ? paneLabel(renaming, kindOf(renaming.kind)) : ""}
        onSubmit={async (name) => {
          if (renaming && isLocal(renaming)) {
            localOwner(renaming)?.localTabs?.rename(deviceId, threadId, renaming.id, name);
            return;
          }
          await peer.call("threads.rename", { id: renaming!.id, name });
          tabs.refetch();
        }}
      />
      <RenameDialog
        open={!!asking}
        onOpenChange={(o) => {
          if (!o && asking) {
            asking.resolve(null);
            setAsking(null);
          }
        }}
        title={asking?.title ?? ""}
        initial={asking?.initial ?? ""}
        label={asking?.label}
        placeholder={asking?.placeholder}
        submitLabel={asking?.submitLabel}
        onSubmit={async (value) => {
          asking?.resolve(value);
          setAsking(null);
        }}
      />
      <ConfirmDialog
        open={!!closing}
        onOpenChange={(o) => !o && setClosing(null)}
        title={closing?.title ?? ""}
        description={closing?.description ?? ""}
        confirmLabel={closing?.confirmLabel ?? "Close"}
        onConfirm={() => closeTab(closing!.pane)}
      />
    </div>
    </CellFocusContext.Provider>
  );
}

/** Other threads to show beside this one, and this one's place among them. */
function GridMenu({
  deviceId,
  threadId,
  cell,
}: {
  deviceId: string;
  threadId: string;
  cell?: { onClose: () => void; onSingle: () => void };
}) {
  const { entries } = useFleet();
  const grid = useThreadGrid();
  const openBeside = useOpenBeside();
  const shown = (d: string, t: string) =>
    (d === deviceId && t === threadId) || grid.cells.some((c) => c.deviceId === d && c.threadId === t);
  // The threads of every connected device, the ones used last first.
  const live = [...entries.values()].filter((e) => e.conn.state === "connected");
  const others = live
    .flatMap((e) =>
      (e.threads.data ?? [])
        .filter((t) => !t.archivedAt && !shown(e.deviceId, t.id))
        .map((t) => ({ entry: e, thread: t })),
    )
    .sort((a, b) => threadRecency(b.thread) - threadRecency(a.thread))
    .slice(0, 15);
  const manyDevices = new Set(others.map((o) => o.entry.deviceId)).size > 1;
  const full = grid.cells.length >= MAX_CELLS;
  if (others.length === 0 && !cell) return null;
  return (
    <DropdownMenu>
      <DropdownMenuTrigger asChild>
        <Button
          variant="ghost"
          size="icon-sm"
          className={cn("self-center max-md:hidden", cell && "text-primary")}
          aria-label="Threads side by side"
          title="Threads side by side: up to four at once"
        >
          <LayoutGridIcon />
        </Button>
      </DropdownMenuTrigger>
      <DropdownMenuContent align="end" className="max-h-96 w-64 overflow-y-auto">
        {others.length > 0 && (
          <DropdownMenuLabel className="text-xs font-normal text-muted-foreground">
            {full ? "Open in place of the one unused longest" : "Open beside"}
          </DropdownMenuLabel>
        )}
        {others.map(({ entry: e, thread: t }) => (
          <DropdownMenuItem key={`${e.deviceId}/${t.id}`} onSelect={() => openBeside(e.deviceId, t.id)}>
            <KindIcon kind={t.kind} deviceId={e.deviceId} className="text-muted-foreground" />
            <span className="truncate">{t.name}</span>
            {manyDevices && <span className="ml-auto shrink-0 pl-2 text-xs text-muted-foreground">{deviceName(e)}</span>}
          </DropdownMenuItem>
        ))}
        {cell && (
          <>
            {others.length > 0 && <DropdownMenuSeparator />}
            <DropdownMenuItem onSelect={cell.onSingle}>
              <Maximize2Icon />
              Show only this thread
            </DropdownMenuItem>
            <DropdownMenuItem onSelect={cell.onClose}>
              <XIcon />
              Close this thread here
            </DropdownMenuItem>
          </>
        )}
      </DropdownMenuContent>
    </DropdownMenu>
  );
}

function TabButton({
  pane: p,
  kind,
  active,
  shown,
  split,
  badge: running,
  onSelect,
  onRename,
  onClose,
}: {
  pane: Pane;
  kind: TabKindDef;
  /** In the focused pane. */
  active: boolean;
  /** In either pane. */
  shown: boolean;
  /** Two panes are shown. */
  split: boolean;
  /** A count on the tab (running processes…). */
  badge?: number;
  onSelect: () => void;
  onRename?: () => void;
  onClose?: () => void;
}) {
  const label = paneLabel(p, kind);
  return (
    <div
      className={cn(
        "group flex shrink-0 items-center border-r text-xs",
        shown ? "bg-background" : "hover:bg-accent/60",
        active ? "text-foreground" : "text-muted-foreground",
        // With a split, the focused pane's tab is marked as its pane is.
        split && active && "shadow-[inset_0_2px_0_var(--primary)]",
      )}
    >
      <button
        type="button"
        role="tab"
        aria-selected={active}
        onClick={onSelect}
        onDoubleClick={onRename}
        onAuxClick={(e) => e.button === 1 && onClose?.()}
        title={onRename ? `${label} — double-click to rename` : label}
        className={cn("flex h-full max-w-48 items-center gap-1.5 pl-3 outline-none", onClose ? "pr-1" : "pr-3")}
      >
        <PaneIcon pane={p} kind={kind} />
        <span className="truncate">{label}</span>
        <PaneMarks pane={p} running={running} />
      </button>
      {onClose && (
        <button
          type="button"
          aria-label={`Close ${label}`}
          onClick={onClose}
          className={cn(
            "mr-1 rounded-sm p-0.5 hover:bg-accent hover:text-foreground",
            !active && "opacity-0 group-hover:opacity-100 focus-visible:opacity-100 max-md:opacity-100",
          )}
        >
          <XIcon className="size-3" />
        </button>
      )}
    </div>
  );
}

/** A tab's icon: a web page's own, else its kind's. */
function PaneIcon({ pane: p, kind }: { pane: Pane; kind: TabKindDef }) {
  const Icon = kind.icon;
  return isLocal(p) && p.icon ? (
    <img src={p.icon} alt="" className="size-3.5 shrink-0 rounded-[2px] object-contain" />
  ) : (
    <Icon className="size-3.5 shrink-0" />
  );
}

/** What a tab says about itself: its agent working or waiting, things running. */
function PaneMarks({ pane: p, running }: { pane: Pane; running?: number }) {
  const status = !isLocal(p) ? p.agentStatus : undefined;
  return (
    <>
      {(status === "working" || status === "starting") && (
        <span className="size-1.5 shrink-0 animate-pulse rounded-full bg-primary" aria-label="working" />
      )}
      {status === "waiting" && <span className="size-1.5 shrink-0 rounded-full bg-warn" aria-label="needs you" />}
      {!!running && (
        <span className="shrink-0 rounded-sm bg-live/15 px-1 text-[10px] text-live tabular-nums" aria-label={`${running} running`}>
          {running}
        </span>
      )}
    </>
  );
}

/**
 * The tabs on a phone: the one shown, opening a menu of them all, where
 * new ones are opened too. A strip of tabs doesn't fit beside the header.
 */
function TabMenu({
  panes,
  active,
  kindOf,
  badge,
  closable,
  onSelect,
  onClose,
  onRename,
  newKinds,
  onNew,
  onCloseSplit,
}: {
  panes: Pane[];
  active: Pane;
  kindOf: (kind: TabKind) => TabKindDef;
  badge: (p: Pane) => number | undefined;
  closable: (p: Pane) => boolean;
  onSelect: (id: string) => void;
  onClose: (p: Pane) => void;
  onRename: (p: Pane) => void;
  newKinds: TabKindDef[];
  onNew: (k: TabKindDef) => void;
  onCloseSplit?: () => void;
}) {
  const kind = kindOf(active.kind);
  // Elsewhere, something needing you or running would go unseen behind the menu.
  const others = panes.filter((p) => p.id !== active.id);
  const othersWaiting = others.some((p) => !isLocal(p) && p.agentStatus === "waiting");
  const othersWorking = others.some((p) => !isLocal(p) && (p.agentStatus === "working" || p.agentStatus === "starting"));
  return (
    <DropdownMenu>
      <DropdownMenuTrigger asChild>
        <button
          type="button"
          className="flex min-w-0 shrink items-center gap-2 px-2 text-sm outline-none focus-visible:bg-accent/60 data-[state=open]:bg-accent/60 md:hidden"
          aria-label={`Tabs: ${paneLabel(active, kind)}`}
        >
          <PaneIcon pane={active} kind={kind} />
          <span className="truncate font-medium">{paneLabel(active, kind)}</span>
          <PaneMarks pane={active} running={badge(active)} />
          {panes.length > 1 && (
            <span className="shrink-0 rounded-full bg-muted px-1.5 text-[10px] leading-4 text-muted-foreground tabular-nums">
              {panes.length}
            </span>
          )}
          {othersWaiting ? (
            <span className="size-1.5 shrink-0 rounded-full bg-warn" aria-label="a tab needs you" />
          ) : (
            othersWorking && <span className="size-1.5 shrink-0 animate-pulse rounded-full bg-primary" aria-label="a tab is working" />
          )}
          <ChevronDownIcon className="size-3.5 shrink-0 text-muted-foreground" />
        </button>
      </DropdownMenuTrigger>
      <DropdownMenuContent align="start" className="max-h-[70dvh] w-64 overflow-y-auto">
        <DropdownMenuLabel className="text-xs font-normal text-muted-foreground">Tabs</DropdownMenuLabel>
        {panes.map((p) => {
          const k = kindOf(p.kind);
          const label = paneLabel(p, k);
          const current = p.id === active.id;
          return (
            <DropdownMenuItem key={p.id} onSelect={() => onSelect(p.id)} className={cn("h-10 pr-1", current && "bg-accent/40")}>
              <PaneIcon pane={p} kind={k} />
              <span className="min-w-0 truncate">{label}</span>
              <PaneMarks pane={p} running={badge(p)} />
              <span className="ml-auto flex shrink-0 items-center">
                {current && <CheckIcon className="mx-1.5 size-3.5 text-muted-foreground" />}
                {closable(p) && (
                  <button
                    type="button"
                    aria-label={`Close ${label}`}
                    // A tap here closes the tab rather than showing it.
                    onPointerDown={(e) => e.stopPropagation()}
                    onClick={(e) => {
                      e.stopPropagation();
                      e.preventDefault();
                      onClose(p);
                    }}
                    className="grid size-8 place-items-center rounded-sm text-muted-foreground hover:bg-accent hover:text-foreground"
                  >
                    <XIcon className="size-3.5" />
                  </button>
                )}
              </span>
            </DropdownMenuItem>
          );
        })}
        {(closable(active) || onCloseSplit) && <DropdownMenuSeparator />}
        {closable(active) && (
          <DropdownMenuItem onSelect={() => onRename(active)}>
            <PencilIcon />
            Rename this tab…
          </DropdownMenuItem>
        )}
        {onCloseSplit && (
          <DropdownMenuItem onSelect={onCloseSplit}>
            <Columns2Icon />
            Close split
          </DropdownMenuItem>
        )}
        {newKinds.length > 0 && (
          <>
            <DropdownMenuSeparator />
            <DropdownMenuLabel className="text-xs font-normal text-muted-foreground">New tab</DropdownMenuLabel>
            {newKinds.map((k) => {
              const Icon = k.icon;
              return (
                <DropdownMenuItem key={k.kind} onSelect={() => onNew(k)}>
                  <Icon />
                  {k.title}
                  {k.create ? "…" : ""}
                  <PlusIcon className="ml-auto size-3.5 text-muted-foreground" />
                </DropdownMenuItem>
              );
            })}
          </>
        )}
      </DropdownMenuContent>
    </DropdownMenu>
  );
}

/**
 * A tab's label. The thread's own tab is named by its kind (the thread's
 * name is above), and so is a tab still named what the daemon names a new
 * one, so renaming a kind renames them.
 */
function paneLabel(p: Pane, kind: TabKindDef): string {
  if (!p.parentId) return kind.title;
  if (!isLocal(p) && p.name === p.kind.charAt(0).toUpperCase() + p.kind.slice(1)) return kind.title;
  return p.name;
}
