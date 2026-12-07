import type { CloneStatus, Project, Thread, ThreadKind } from "@everywhere/protocol";
import { Link, useNavigate, useParams } from "@tanstack/react-router";
import {
  ArchiveIcon,
  ArchiveRestoreIcon,
  ArrowDownUpIcon,
  ArrowUpCircleIcon,
  BugIcon,
  ChevronRightIcon,
  ChevronsDownIcon,
  ChevronsUpDownIcon,
  FolderIcon,
  FolderPlusIcon,
  MessageSquarePlusIcon,
  CircleCheckIcon,
  HistoryIcon,
  HomeIcon,
  KeyRoundIcon,
  LoaderIcon,
  MonitorDownIcon,
  LogOutIcon,
  MonitorIcon,
  MoreHorizontalIcon,
  PencilIcon,
  PinIcon,
  PinOffIcon,
  LayoutGridIcon,
  SearchIcon,
  PuzzleIcon,
  PlusIcon,
  RotateCcwIcon,
  RotateCwIcon,
  SettingsIcon,
  SparklesIcon,
  SquareTerminalIcon,
  Trash2Icon,
  UserIcon,
  XIcon,
} from "lucide-react";
import { useEffect, useMemo, useState } from "react";
import { ConfirmDialog } from "@/components/confirm-dialog";
import { DeviceContext, type DeviceContextValue, useDevice } from "@/components/device-context";
import { ClaudeSignIn, signedOut, useClaudeAuth } from "@/components/claude-auth";
import { ClaudeUpdate, useClaudeUpdateCheck } from "@/components/claude-update";
import { autoStatus, DeviceUpdate, updateStatus, useUpdateCheck } from "@/components/device-update";
import { useFleet } from "@/components/fleet";
import { HubStatus } from "@/components/hub-status";
import { AppVersion } from "@/components/app-version";
import { Logo } from "@/components/logo";
import { NewProjectDialog } from "@/components/new-project-dialog";
import { PresenceDot } from "@/components/presence-dot";
import { RenameDialog } from "@/components/rename-dialog";
import { scratchProject } from "@/components/scratch";
import { useOpenSearch } from "@/components/search-overlay";
import { ClaudeIcon, KindIcon, pluginLogoIcon } from "@/components/kind-icon";
import { BUILTIN, devicePlugins } from "@/plugins/registry";
import { Button } from "@/components/ui/button";
import {
  DropdownMenu,
  DropdownMenuCheckboxItem,
  DropdownMenuContent,
  DropdownMenuItem,
  DropdownMenuLabel,
  DropdownMenuRadioGroup,
  DropdownMenuRadioItem,
  DropdownMenuSeparator,
  DropdownMenuSub,
  DropdownMenuSubContent,
  DropdownMenuSubTrigger,
  DropdownMenuTrigger,
} from "@/components/ui/dropdown-menu";
import { auth, useAuth } from "@/lib/auth";
import { useDeviceOnline } from "@/lib/hub";
import {
  capThreads,
  IDLE_AFTER_MS,
  isDone,
  isIdle,
  lastTouched,
  PROJECT_CAP,
  touchKey,
  touchThread,
  useThreadTouches,
} from "@/lib/idle-threads";
import { useInstallApp } from "@/lib/pwa";
import { getPrefs } from "@/lib/prefs";
import { useProjectIcon } from "@/lib/project-icons";
import { retainThread, visitThread } from "@/lib/recent-threads";
import { THREAD_DRAG_TYPE, threadDrag, useOpenBeside, useThreadGrid } from "@/lib/thread-grid";
import { formatShortcut, useSearchShortcut } from "@/lib/shortcut";
import { cn, errorMessage } from "@/lib/utils";

type Entry = DeviceContextValue;

type Pending =
  | { kind: "rename-project"; entry: Entry; project: Project }
  | { kind: "delete-project"; entry: Entry; project: Project }
  | { kind: "rename-thread"; entry: Entry; thread: Thread }
  | { kind: "delete-thread"; entry: Entry; thread: Thread }
  | null;

interface ProjectRow {
  entry: Entry;
  project: Project;
  threads: Thread[];
}

interface ArchivedRow {
  entry: Entry;
  thread: Thread;
  project: Project | undefined;
}

interface ThreadListRow {
  entry: Entry;
  project: Project;
  thread: Thread;
}

type SortBy = "name" | "recent" | "device";
type GroupBy = "project" | "device" | "none";

const COLLAPSED_KEY = "ew:collapsed";
const ARCHIVED_OPEN_KEY = "ew:archived-open";
// Devices start collapsed: what's kept is that they were opened.
const DEVICES_OPEN_KEY = "ew:devices-open";
// Read when drawing, not at load: plugins import parts of the sidebar.
/** Folders plugins pin at the top of Projects (Scratch), in order. */
const sidebarSections = () => BUILTIN.flatMap((p) => p.sidebar?.sections ?? []).sort((a, b) => a.order - b.order);
/** What plugins show on a thread's row (running processes). */
const threadBadges = () => BUILTIN.flatMap((p) => p.sidebar?.threadBadges ?? []);
const VIEW_KEY = "ew:sidebar-view";

interface SidebarView {
  sort: SortBy;
  group: GroupBy;
  /** Tuck done threads, and threads untouched for IDLE_AFTER_MS, under "done" and "idle" rows (on unless turned off). */
  hideIdle: boolean;
}

/** How the sidebar sorts, groups and filters projects and threads, remembered per browser. */
function useSidebarView() {
  const [view, setView] = useState<SidebarView>(() => {
    try {
      const v = JSON.parse(localStorage.getItem(VIEW_KEY) ?? "{}") as Partial<SidebarView>;
      return { sort: v.sort ?? "name", group: v.group ?? "project", hideIdle: v.hideIdle !== false };
    } catch {
      return { sort: "name", group: "project", hideIdle: true };
    }
  });
  useEffect(() => {
    try {
      localStorage.setItem(VIEW_KEY, JSON.stringify(view));
    } catch {
      // Only a convenience.
    }
  }, [view]);
  return {
    ...view,
    setSort: (sort: SortBy) => setView((v) => ({ ...v, sort })),
    setGroup: (group: GroupBy) => setView((v) => ({ ...v, group })),
    setHideIdle: (hideIdle: boolean) => setView((v) => ({ ...v, hideIdle })),
  };
}

/** The time, updated every minute, so threads go idle while the page stays open. */
function useMinute(): number {
  const [now, setNow] = useState(Date.now);
  useEffect(() => {
    const id = setInterval(() => setNow(Date.now()), 60_000);
    return () => clearInterval(id);
  }, []);
  return now;
}

const DAY_MS = 24 * 60 * 60 * 1000;
const IDLE_DAYS = Math.round(IDLE_AFTER_MS / DAY_MS);

function useCollapsed() {
  const [collapsed, setCollapsed] = useState<Set<string>>(() => {
    try {
      return new Set(JSON.parse(localStorage.getItem(COLLAPSED_KEY) ?? "[]") as string[]);
    } catch {
      return new Set();
    }
  });
  useEffect(() => {
    try {
      localStorage.setItem(COLLAPSED_KEY, JSON.stringify([...collapsed]));
    } catch {
      // Only a convenience.
    }
  }, [collapsed]);
  const toggle = (key: string) =>
    setCollapsed((prev) => {
      const next = new Set(prev);
      if (next.has(key)) next.delete(key);
      else next.add(key);
      return next;
    });
  return { collapsed, toggle };
}

const projectKey = (deviceId: string, projectId: string) => `${deviceId}/${projectId}`;
const connected = (e: Entry) => e.conn.state === "connected";
const hasFeature = (e: Entry, f: string) => e.info.data?.features?.includes(f as never) ?? false;
const deviceName = (e: Entry) => e.device.name || e.info.data?.hostname || "Device";
const projectLabel = (p: Project) => (p.isScratch ? "Scratch" : p.isHome ? "Home" : p.name);
/** When a thread was last used (a prompt sent, keys typed), or else created. */
const threadRecency = (t: Thread) => Math.max(t.lastOpenedAt ?? 0, t.createdAt);
/** A project is as recent as its most recent thread. */
const projectRecency = (r: ProjectRow) => Math.max(r.project.createdAt, ...r.threads.map(threadRecency));

/** Scratch, and home on a device that has Scratch: shown in the pinned Scratch folder and on the device's page. */
const isGeneral = (r: ProjectRow) => !!r.project.isScratch || (r.project.isHome && !!scratchProject(r.entry));

/** Projects by name, each device's home folder after them. */
const byProjectName = (a: ProjectRow, b: ProjectRow) =>
  Number(a.project.isHome) - Number(b.project.isHome) || a.project.name.localeCompare(b.project.name);
const byDeviceName = (a: { entry: Entry }, b: { entry: Entry }) =>
  deviceName(a.entry).localeCompare(deviceName(b.entry)) || a.entry.deviceId.localeCompare(b.entry.deviceId);

function compareProjects(sort: SortBy) {
  return (a: ProjectRow, b: ProjectRow) =>
    sort === "recent"
      ? projectRecency(b) - projectRecency(a)
      : sort === "device"
        ? byDeviceName(a, b) || byProjectName(a, b)
        : byProjectName(a, b) || byDeviceName(a, b);
}

function compareThreads(sort: SortBy) {
  return (a: ThreadListRow, b: ThreadListRow) =>
    sort === "recent"
      ? threadRecency(b.thread) - threadRecency(a.thread)
      : (sort === "device" && byDeviceName(a, b)) ||
        a.project.name.localeCompare(b.project.name) ||
        byDeviceName(a, b) ||
        a.thread.createdAt - b.thread.createdAt;
}

export function AppSidebar({
  className,
  debugDevice,
  onDebug,
}: {
  className?: string;
  debugDevice: string | null;
  onDebug: (deviceId: string) => void;
}) {
  const { devices, entries } = useFleet();
  const navigate = useNavigate();
  const openBeside = useOpenBeside();
  const { deviceId: activeDeviceId, threadId: activeThreadId } = useParams({ strict: false });
  const { collapsed, toggle } = useCollapsed();
  const view = useSidebarView();
  const [archivedOpen, setArchivedOpen] = useState(() => localStorage.getItem(ARCHIVED_OPEN_KEY) === "1");
  const [devicesCollapsed, setDevicesCollapsed] = useState(() => {
    try {
      return localStorage.getItem(DEVICES_OPEN_KEY) !== "1";
    } catch {
      return true;
    }
  });
  const [pending, setPending] = useState<Pending>(null);
  // Deleting a claude thread that has a worktree: also remove the worktree?
  const [removeWorktree, setRemoveWorktree] = useState(true);
  // Deleting a Scratch thread: also delete its folder? Off unless asked.
  const [removeScratch, setRemoveScratch] = useState(false);
  const [newProjectFor, setNewProjectFor] = useState<Entry | null>(null);
  const [actionError, setActionError] = useState<string | null>(null);
  // Which "idle" rows are open (by project key, or "all" for the ungrouped list); not remembered.
  const [idleOpen, setIdleOpen] = useState<ReadonlySet<string>>(() => new Set());
  const touches = useThreadTouches();
  const now = useMinute();

  const list = useMemo(() => [...entries.values()], [entries]);
  const multiDevice = (devices?.length ?? 0) > 1;

  const { projects, archived } = useMemo(() => {
    const projects: ProjectRow[] = [];
    const archived: ArchivedRow[] = [];
    for (const entry of list) {
      const byProject = new Map<string, Thread[]>();
      for (const t of entry.threads.data ?? []) {
        if (t.archivedAt) {
          archived.push({ entry, thread: t, project: entry.projects.data?.find((p) => p.id === t.projectId) });
          continue;
        }
        const ts = byProject.get(t.projectId) ?? [];
        ts.push(t);
        byProject.set(t.projectId, ts);
      }
      for (const project of entry.projects.data ?? []) {
        const threads = (byProject.get(project.id) ?? []).sort((a, b) => a.createdAt - b.createdAt);
        projects.push({ entry, project, threads });
      }
    }
    archived.sort((a, b) => (b.thread.archivedAt ?? 0) - (a.thread.archivedAt ?? 0));
    return { projects, archived };
  }, [list]);

  // What the list shows, per the sort and grouping picked in the header.
  const shown = useMemo(() => {
    const sorted = projects
      .map((r) =>
        view.sort === "recent"
          ? { ...r, threads: [...r.threads].sort((a, b) => threadRecency(b) - threadRecency(a)) }
          : r,
      )
      .sort(compareProjects(view.sort));
    if (view.group === "none") {
      const threads = sorted.filter((r) => !r.project.isScratch).flatMap(({ entry, project, threads }) =>
        threads.map((thread) => ({ entry, project, thread })),
      );
      return { group: "none" as const, threads: threads.sort(compareThreads(view.sort)) };
    }
    // Scratch and home have their own place, above (home moved there with Scratch).
    const listed = sorted.filter((r) => !isGeneral(r));
    if (view.group === "device") {
      const devices = [...list]
        .map((entry) => {
          const rows = listed.filter((r) => r.entry === entry);
          return { entry, rows, recent: Math.max(0, ...rows.map(projectRecency)) };
        })
        .filter((d) => d.rows.length > 0)
        .sort((a, b) => (view.sort === "recent" ? b.recent - a.recent : 0) || byDeviceName(a, b));
      return { group: "device" as const, devices };
    }
    return { group: "project" as const, projects: listed };
  }, [projects, list, view.sort, view.group]);

  const connectedEntries = list.filter(connected);
  // Projects a thread can be started in from the header: Scratch and home first, then by name.
  const pickable = useMemo(
    () =>
      projects
        .filter((r) => connected(r.entry))
        .sort((a, b) => Number(isGeneral(b)) - Number(isGeneral(a)) || Number(!!b.project.isScratch) - Number(!!a.project.isScratch) || byProjectName(a, b)),
    [projects],
  );
  const loading = devices === undefined || list.some((e) => e.conn.state === "connecting" && !e.projects.data);

  async function run(action: () => Promise<unknown>) {
    setActionError(null);
    try {
      await action();
    } catch (e) {
      setActionError(errorMessage(e));
    }
  }

  async function newThread(entry: Entry, projectId: string, kind: ThreadKind) {
    await run(async () => {
      const mode = kind === "claude" ? (await getPrefs()).defaultPermissionMode : undefined;
      const t = await entry.peer.call("threads.create", { projectId, kind, ...(mode ? { permissionMode: mode } : {}) });
      entry.threads.refetch();
      // A thread made on purpose gets a kept tab, not the preview.
      visitThread(entry.deviceId, t.id, t, { retain: true });
      const key = projectKey(entry.deviceId, projectId);
      if (collapsed.has(key)) toggle(key);
      await navigate({ to: "/d/$deviceId/t/$threadId", params: { deviceId: entry.deviceId, threadId: t.id } });
    });
  }

  async function setArchived(entry: Entry, thread: Thread, archived: boolean) {
    await run(async () => {
      await entry.peer.call("threads.archive", { id: thread.id, archived });
      entry.threads.refetch();
    });
  }

  const isActive = (entry: Entry, t: Thread) => entry.deviceId === activeDeviceId && t.id === activeThreadId;

  /**
   * Splits threads into those listed and those tucked under the "done" and
   * "idle" rows. The open thread is always listed.
   */
  const splitIdle = <R,>(rows: R[], of: (r: R) => { entry: Entry; thread: Thread }, after = IDLE_AFTER_MS) => {
    const listed: R[] = [];
    const done: R[] = [];
    const idle: R[] = [];
    // Pinned threads come first, in the order the list is otherwise in.
    const pinnedFirst = (rs: R[]) =>
      rs.filter((r) => of(r).thread.pinnedAt).concat(rs.filter((r) => !of(r).thread.pinnedAt));
    if (!view.hideIdle) return { listed: pinnedFirst(rows), done, idle };
    for (const r of rows) {
      const { entry, thread } = of(r);
      const local = touches[touchKey(entry.deviceId, thread.id)];
      if (isActive(entry, thread)) listed.push(r);
      else if (isDone(thread)) done.push(r);
      else (isIdle(thread, now, local, after) ? idle : listed).push(r);
    }
    return { listed: pinnedFirst(listed), done, idle };
  };
  /** The "done" and "idle" rows under a list, and the threads they show when open. */
  const tucked = <R,>(
    key: string,
    part: { done: R[]; idle: R[] },
    row: (r: R) => React.ReactNode,
    opts: { flat?: boolean; idleDays?: number } = {},
  ) => (
    <>
      {part.done.length > 0 && (
        <TuckedThreads
          kind="done"
          count={part.done.length}
          open={idleOpen.has(`done:${key}`)}
          onToggle={() => toggleIdle(`done:${key}`)}
          flat={opts.flat}
        />
      )}
      {idleOpen.has(`done:${key}`) && part.done.map(row)}
      {part.idle.length > 0 && (
        <TuckedThreads
          kind="idle"
          days={opts.idleDays ?? IDLE_DAYS}
          count={part.idle.length}
          open={idleOpen.has(key)}
          onToggle={() => toggleIdle(key)}
          flat={opts.flat}
        />
      )}
      {idleOpen.has(key) && part.idle.map(row)}
    </>
  );
  async function setDone(entry: Entry, thread: Thread, done: boolean) {
    await run(async () => {
      await entry.peer.call("threads.done", { id: thread.id, done });
      entry.threads.refetch();
    });
  }
  const toggleIdle = (key: string) =>
    setIdleOpen((prev) => {
      const next = new Set(prev);
      if (!next.delete(key)) next.add(key);
      return next;
    });
  /** How long a tucked thread has been done, or untouched. */
  const idleAge = (entry: Entry, t: Thread) => {
    const at = isDone(t) ? t.doneAt : lastTouched(t, touches[touchKey(entry.deviceId, t.id)]);
    return at === undefined ? undefined : { days: Math.floor((now - at) / DAY_MS), at };
  };

  async function setPinned(entry: Entry, thread: Thread, pinned: boolean) {
    await run(async () => {
      await entry.peer.call("threads.pin", { id: thread.id, pinned });
      entry.threads.refetch();
    });
  }

  const threadActions = (entry: Entry, t: Thread, idle = false) => (
    <>
      {hasFeature(entry, "pin") && (
        <>
          <DropdownMenuItem disabled={!connected(entry)} onSelect={() => setPinned(entry, t, !t.pinnedAt)}>
            {t.pinnedAt ? <PinOffIcon /> : <PinIcon />}
            {t.pinnedAt ? "Unpin" : "Pin"}
          </DropdownMenuItem>
          <DropdownMenuSeparator />
        </>
      )}
      {idle && !isDone(t) && !hasFeature(entry, "pin") && (
        <>
          <DropdownMenuItem onSelect={() => touchThread(entry.deviceId, t.id)}>
            <PinIcon />
            Keep in list
          </DropdownMenuItem>
          <DropdownMenuSeparator />
        </>
      )}
      {hasFeature(entry, "done") &&
        (t.doneAt ? (
          <DropdownMenuItem disabled={!connected(entry)} onSelect={() => setDone(entry, t, false)}>
            <RotateCcwIcon />
            Reopen
          </DropdownMenuItem>
        ) : (
          <DropdownMenuItem disabled={!connected(entry)} onSelect={() => setDone(entry, t, true)}>
            <CircleCheckIcon />
            Mark done
          </DropdownMenuItem>
        ))}
      <DropdownMenuItem
        className="pointer-coarse:hidden"
        disabled={entry.deviceId === activeDeviceId && t.id === activeThreadId}
        onSelect={() => openBeside(entry.deviceId, t.id)}
      >
        <LayoutGridIcon />
        Open beside
      </DropdownMenuItem>
      <DropdownMenuItem onSelect={() => setPending({ kind: "rename-thread", entry, thread: t })}>
        <PencilIcon />
        Rename
      </DropdownMenuItem>
      <DropdownMenuSeparator />
      {hasFeature(entry, "archive") ? (
        <DropdownMenuItem onSelect={() => setArchived(entry, t, true)}>
          <ArchiveIcon />
          Archive
        </DropdownMenuItem>
      ) : (
        <DropdownMenuItem
          variant="destructive"
          onSelect={() => {
            setRemoveWorktree(true);
            setRemoveScratch(false);
            setPending({ kind: "delete-thread", entry, thread: t });
          }}
        >
          <Trash2Icon />
          Delete thread
        </DropdownMenuItem>
      )}
    </>
  );

  function renderProject({ entry, project: p, threads: all }: ProjectRow, showDevice: boolean) {
    const key = projectKey(entry.deviceId, p.id);
    const isCollapsed = collapsed.has(key);
    const { listed, ...part } = splitIdle(all, (thread) => ({ entry, thread }));
    // The project's working set: pinned, open and recently touched; the rest under "N more".
    const { shown: threads, more } = view.hideIdle
      ? capThreads(listed, {
          keep: (t) => !!t.pinnedAt || isActive(entry, t),
          touched: (t) => lastTouched(t, touches[touchKey(entry.deviceId, t.id)]) ?? 0,
        })
      : { shown: listed, more: [] as Thread[] };
    const live = connected(entry);
    const claude = hasFeature(entry, "claude");
    return (
      <li key={key} className={cn(!live && "opacity-50")}>
        <div className="group flex h-7 items-center rounded-md pr-1 hover:bg-accent/60 pointer-coarse:h-10">
          <button
            type="button"
            onClick={() => toggle(key)}
            className="flex h-full min-w-0 flex-1 items-center gap-1.5 rounded-md pl-1.5 text-left focus-visible:ring-2 focus-visible:ring-ring/60 focus-visible:outline-none"
            aria-expanded={!isCollapsed}
            title={`${p.path} on ${deviceName(entry)}`}
          >
            <ChevronRightIcon
              className={cn(
                "size-3 shrink-0 text-muted-foreground transition-transform",
                !isCollapsed && "rotate-90",
              )}
            />
            <ProjectGlyph entry={entry} project={p} enabled={live && hasFeature(entry, "icons")} />
            <span className="truncate">{p.name}</span>
            <CloneBadge clone={entry.clones.data?.find((c) => c.projectId === p.id)} />
            {isCollapsed && threads.length > 0 && (
              <span className="text-xs text-muted-foreground tabular-nums">{threads.length}</span>
            )}
            {showDevice && (
              <span className="ml-auto max-w-[45%] shrink-0 truncate pl-1 text-[11px] text-muted-foreground pointer-fine:group-hover:hidden pointer-fine:group-has-data-[state=open]:hidden">
                {deviceName(entry)}
              </span>
            )}
          </button>
          <DropdownMenu>
            <DropdownMenuTrigger asChild>
              <Button
                variant="ghost"
                size="icon-sm"
                disabled={!live}
                className="hidden group-hover:inline-flex focus-visible:inline-flex data-[state=open]:inline-flex pointer-coarse:inline-flex pointer-coarse:size-8"
                aria-label={`New thread in ${p.name}`}
                title="New thread"
              >
                <PlusIcon />
              </Button>
            </DropdownMenuTrigger>
            <DropdownMenuContent align="start">
              <NewThreadItems entry={entry} claude={claude} onPick={(kind) => newThread(entry, p.id, kind)} />
            </DropdownMenuContent>
          </DropdownMenu>
          <DropdownMenu>
            <DropdownMenuTrigger asChild>
              <Button
                variant="ghost"
                size="icon-sm"
                disabled={!live}
                className="hidden group-hover:inline-flex focus-visible:inline-flex data-[state=open]:inline-flex pointer-coarse:inline-flex pointer-coarse:size-8"
                aria-label={`Actions for ${p.name}`}
              >
                <MoreHorizontalIcon />
              </Button>
            </DropdownMenuTrigger>
            <DropdownMenuContent align="start">
              <div className="max-w-64 truncate px-2 py-1 font-mono text-[11px] text-muted-foreground">
                {deviceName(entry)}:{p.path}
              </div>
              <DropdownMenuSeparator />
              <NewThreadItems entry={entry} claude={claude} onPick={(kind) => newThread(entry, p.id, kind)} />
              {!p.isHome && (
                <>
                  <DropdownMenuItem onSelect={() => setPending({ kind: "rename-project", entry, project: p })}>
                    <PencilIcon />
                    Rename
                  </DropdownMenuItem>
                  <DropdownMenuSeparator />
                  <DropdownMenuItem
                    variant="destructive"
                    onSelect={() => setPending({ kind: "delete-project", entry, project: p })}
                  >
                    <Trash2Icon />
                    Delete project
                  </DropdownMenuItem>
                </>
              )}
            </DropdownMenuContent>
          </DropdownMenu>
        </div>

        {!isCollapsed && (
          <ul className="flex flex-col gap-px pb-1">
            {threads.map((t) => (
              <ThreadRow
                key={t.id}
                deviceId={entry.deviceId}
                thread={t}
                active={isActive(entry, t)}
                actions={threadActions(entry, t)}
              />
            ))}
            {more.length > 0 && (
              <TuckedThreads kind="more" count={more.length} open={idleOpen.has(`more:${key}`)} onToggle={() => toggleIdle(`more:${key}`)} />
            )}
            {idleOpen.has(`more:${key}`) &&
              more.map((t) => (
                <ThreadRow key={t.id} deviceId={entry.deviceId} thread={t} active={isActive(entry, t)} actions={threadActions(entry, t)} />
              ))}
            {tucked(key, part, (t) => (
              <ThreadRow
                key={t.id}
                deviceId={entry.deviceId}
                thread={t}
                active={isActive(entry, t)}
                idle={idleAge(entry, t)}
                actions={threadActions(entry, t, true)}
              />
            ))}
            {all.length === 0 && live && (
              <li className="flex gap-1 pl-6">
                {(claude ? (["terminal", "claude"] as const) : (["terminal"] as const)).map((kind) => (
                  <button
                    key={kind}
                    type="button"
                    onClick={() => newThread(entry, p.id, kind)}
                    className="flex h-6 items-center gap-1.5 rounded-md px-1.5 text-xs text-muted-foreground hover:bg-accent/60 hover:text-foreground pointer-coarse:h-9 pointer-coarse:px-2.5"
                  >
                    <PlusIcon className="size-3" />
                    {kind === "claude" ? "Claude" : "Terminal"}
                  </button>
                ))}
              </li>
            )}
          </ul>
        )}
      </li>
    );
  }

  return (
    <aside className={cn("flex min-h-0 flex-col border-r bg-sidebar", className)}>
      <div className="flex h-10 shrink-0 items-center gap-3 border-b px-3">
        <Link
          to="/"
          className="shrink-0 rounded-sm focus-visible:ring-2 focus-visible:ring-ring/60 focus-visible:outline-none"
        >
          <Logo className="text-[13px]" />
        </Link>
        <AppVersion />
        <span className="ml-auto min-w-0">
          <HubStatus />
        </span>
        <SearchButton />
      </div>
      <div className="flex h-9 shrink-0 items-center pr-1.5 pl-3">
        <span className="text-xs font-medium text-muted-foreground">Projects</span>
        <DropdownMenu>
          <DropdownMenuTrigger asChild>
            <Button
              variant="ghost"
              size="icon-sm"
              className={cn(
                "ml-auto",
                (view.sort !== "name" || view.group !== "project" || !view.hideIdle) && "text-primary hover:text-primary",
              )}
              aria-label="Sort and group"
              title="Sort and group"
            >
              <ArrowDownUpIcon />
            </Button>
          </DropdownMenuTrigger>
          <DropdownMenuContent align="end">
            <DropdownMenuLabel>Sort by</DropdownMenuLabel>
            <DropdownMenuRadioGroup value={view.sort} onValueChange={(v) => view.setSort(v as SortBy)}>
              <DropdownMenuRadioItem value="name">Name</DropdownMenuRadioItem>
              <DropdownMenuRadioItem value="recent">Recent</DropdownMenuRadioItem>
              <DropdownMenuRadioItem value="device">Device</DropdownMenuRadioItem>
            </DropdownMenuRadioGroup>
            <DropdownMenuSeparator />
            <DropdownMenuLabel>Group by</DropdownMenuLabel>
            <DropdownMenuRadioGroup value={view.group} onValueChange={(v) => view.setGroup(v as GroupBy)}>
              <DropdownMenuRadioItem value="project">Project</DropdownMenuRadioItem>
              <DropdownMenuRadioItem value="device">Device</DropdownMenuRadioItem>
              <DropdownMenuRadioItem value="none">None</DropdownMenuRadioItem>
            </DropdownMenuRadioGroup>
            <DropdownMenuSeparator />
            <DropdownMenuCheckboxItem
              checked={view.hideIdle}
              onCheckedChange={(c) => view.setHideIdle(c === true)}
              title={`Tuck done threads under a "done" row, and threads untouched for ${IDLE_DAYS} days (a day in Scratch) under an "idle" row. Nothing in them is stopped or deleted.`}
            >
              Hide done and idle threads
            </DropdownMenuCheckboxItem>
          </DropdownMenuContent>
        </DropdownMenu>
        <DropdownMenu>
          <DropdownMenuTrigger asChild>
            <Button
              variant="ghost"
              size="icon-sm"
              disabled={pickable.length === 0}
              aria-label="New thread"
              title="New thread"
            >
              <MessageSquarePlusIcon />
            </Button>
          </DropdownMenuTrigger>
          <DropdownMenuContent align="end" className="max-h-[70vh] overflow-y-auto">
            {connectedEntries.map((e, i) => {
              const rows = pickable.filter((r) => r.entry === e);
              if (rows.length === 0) return null;
              const claude = hasFeature(e, "claude");
              return (
                <div key={e.deviceId}>
                  {i > 0 && <DropdownMenuSeparator />}
                  <DropdownMenuLabel>{multiDevice ? `New thread on ${deviceName(e)}` : "New thread in"}</DropdownMenuLabel>
                  {rows.map(({ project: p }) => (
                    <DropdownMenuSub key={p.id}>
                      <DropdownMenuSubTrigger title={p.path}>
                        <ProjectGlyph entry={e} project={p} enabled={hasFeature(e, "icons")} />
                        <span className="max-w-56 truncate">{projectLabel(p)}</span>
                      </DropdownMenuSubTrigger>
                      <DropdownMenuSubContent>
                        <NewThreadItems entry={e} claude={claude} onPick={(kind) => newThread(e, p.id, kind)} />
                      </DropdownMenuSubContent>
                    </DropdownMenuSub>
                  ))}
                </div>
              );
            })}
          </DropdownMenuContent>
        </DropdownMenu>
        {connectedEntries.length > 1 ? (
          <DropdownMenu>
            <DropdownMenuTrigger asChild>
              <Button variant="ghost" size="icon-sm" aria-label="New project" title="New project">
                <FolderPlusIcon />
              </Button>
            </DropdownMenuTrigger>
            <DropdownMenuContent align="end">
              <DropdownMenuLabel>New project on</DropdownMenuLabel>
              {connectedEntries.map((e) => (
                <DropdownMenuItem key={e.deviceId} onSelect={() => setNewProjectFor(e)}>
                  {deviceName(e)}
                </DropdownMenuItem>
              ))}
            </DropdownMenuContent>
          </DropdownMenu>
        ) : (
          <Button
            variant="ghost"
            size="icon-sm"
            disabled={connectedEntries.length === 0}
            onClick={() => setNewProjectFor(connectedEntries[0] ?? null)}
            aria-label="New project"
            title="New project"
          >
            <FolderPlusIcon />
          </Button>
        )}
      </div>

      <nav className="min-h-0 flex-1 overflow-y-auto px-1.5 py-1.5" aria-label="Projects and threads">
        {loading && projects.length === 0 && <SidebarSkeleton />}
        {sidebarSections().map(({ component: Section }, i) => (
          <Section
            key={i}
            entries={list}
            collapsed={collapsed}
            toggle={toggle}
            isActive={isActive}
            threadRow={(entry, t, opts) => (
              <ThreadRow
                key={t.id}
                deviceId={entry.deviceId}
                thread={t}
                active={isActive(entry, t)}
                idle={opts?.idle ? idleAge(entry, t) : undefined}
                detail={opts?.detail}
                flat={opts?.flat}
                actions={threadActions(entry, t, opts?.idle)}
              />
            )}
            split={(entry, threads, after) => splitIdle(threads, (thread) => ({ entry, thread }), after)}
            tucked={(key, entry, part, idleDays) =>
              tucked(
                key,
                part,
                (t) => (
                  <ThreadRow
                    key={t.id}
                    deviceId={entry.deviceId}
                    thread={t}
                    active={isActive(entry, t)}
                    idle={idleAge(entry, t)}
                    actions={threadActions(entry, t, true)}
                  />
                ),
                { idleDays },
              )
            }
            newThreadItems={(entry, onPick) => <NewThreadItems entry={entry} claude={hasFeature(entry, "claude")} onPick={onPick} />}
            onError={setActionError}
          />
        ))}
        {!loading && devices && devices.length > 0 && (shown.group === "none" ? projects.length === 0 : !projects.some((r) => !isGeneral(r))) && (
          <p className="px-2 py-1 text-xs text-muted-foreground">
            {connectedEntries.length === 0 ? "No device is connected." : "No projects yet."}
          </p>
        )}
        {shown.group === "project" && (
          <ul className="flex flex-col gap-px">{shown.projects.map((r) => renderProject(r, multiDevice))}</ul>
        )}
        {shown.group === "device" &&
          shown.devices.map(({ entry, rows }) => {
            const key = `device:${entry.deviceId}`;
            const isCollapsed = collapsed.has(key);
            return (
              <div key={key} className="not-first:mt-2">
                <button
                  type="button"
                  onClick={() => toggle(key)}
                  className="flex h-7 w-full items-center gap-1.5 rounded-md pl-1.5 text-xs font-medium text-muted-foreground hover:bg-accent/60 hover:text-foreground focus-visible:ring-2 focus-visible:ring-ring/60 focus-visible:outline-none pointer-coarse:h-9"
                  aria-expanded={!isCollapsed}
                >
                  <ChevronRightIcon className={cn("size-3 shrink-0 transition-transform", !isCollapsed && "rotate-90")} />
                  <MonitorIcon className="size-3.5 shrink-0" />
                  <span className="truncate">{deviceName(entry)}</span>
                  {isCollapsed && <span className="tabular-nums">{rows.length}</span>}
                </button>
                {!isCollapsed && <ul className="flex flex-col gap-px">{rows.map((r) => renderProject(r, false))}</ul>}
              </div>
            );
          })}
        {shown.group === "none" &&
          (() => {
            const { listed, ...part } = splitIdle(shown.threads, (r) => r);
            const row = ({ entry, project, thread: t }: ThreadListRow, isIdleRow: boolean) => (
              <ThreadRow
                key={`${entry.deviceId}/${t.id}`}
                deviceId={entry.deviceId}
                thread={t}
                active={isActive(entry, t)}
                flat
                dimmed={!connected(entry)}
                idle={isIdleRow ? idleAge(entry, t) : undefined}
                detail={[projectLabel(project), multiDevice ? deviceName(entry) : undefined].filter(Boolean).join(" · ")}
                actions={threadActions(entry, t, isIdleRow)}
              />
            );
            return (
              <ul className="flex flex-col gap-px">
                {listed.map((r) => row(r, false))}
                {tucked("all", part, (r) => row(r, true), { flat: true })}
                {!loading && shown.threads.length === 0 && projects.length > 0 && (
                  <li className="px-2 py-1 text-xs text-muted-foreground">No threads yet.</li>
                )}
              </ul>
            );
          })()}

        {archived.length > 0 && (
          <div className="mt-3">
            <button
              type="button"
              onClick={() => {
                const open = !archivedOpen;
                setArchivedOpen(open);
                try {
                  localStorage.setItem(ARCHIVED_OPEN_KEY, open ? "1" : "0");
                } catch {
                  // Only a convenience.
                }
              }}
              className="flex h-7 w-full items-center gap-1.5 rounded-md pl-1.5 text-xs text-muted-foreground hover:bg-accent/60 hover:text-foreground focus-visible:ring-2 focus-visible:ring-ring/60 focus-visible:outline-none"
              aria-expanded={archivedOpen}
            >
              <ChevronRightIcon className={cn("size-3 shrink-0 transition-transform", archivedOpen && "rotate-90")} />
              <ArchiveIcon className="size-3.5 shrink-0" />
              Archived
              <span className="tabular-nums">{archived.length}</span>
            </button>
            {archivedOpen && (
              <ul className="flex flex-col gap-px">
                {archived.map(({ entry, thread: t, project }) => (
                  <ThreadRow
                    key={`${entry.deviceId}/${t.id}`}
                    deviceId={entry.deviceId}
                    thread={t}
                    active={isActive(entry, t)}
                    detail={[project && projectLabel(project), multiDevice ? deviceName(entry) : undefined]
                      .filter(Boolean)
                      .join(" · ")}
                    actions={
                      <>
                        <DropdownMenuItem disabled={!connected(entry)} onSelect={() => setArchived(entry, t, false)}>
                          <ArchiveRestoreIcon />
                          Restore
                        </DropdownMenuItem>
                        <DropdownMenuSeparator />
                        <DropdownMenuItem
                          variant="destructive"
                          disabled={!connected(entry)}
                          onSelect={() => {
                            setRemoveWorktree(true);
            setRemoveScratch(false);
                            setPending({ kind: "delete-thread", entry, thread: t });
                          }}
                        >
                          <Trash2Icon />
                          Delete forever
                        </DropdownMenuItem>
                      </>
                    }
                  />
                ))}
              </ul>
            )}
          </div>
        )}
      </nav>

      {actionError && (
        <div className="flex items-start gap-2 border-t bg-destructive/10 px-3 py-2 text-xs text-destructive" role="alert">
          <span className="flex-1">{actionError}</span>
          <button type="button" onClick={() => setActionError(null)} aria-label="Dismiss">
            <XIcon className="size-3.5" />
          </button>
        </div>
      )}

      {list.length > 0 && (
        <div className="max-h-[40%] shrink-0 overflow-y-auto border-t py-1">
          <button
            type="button"
            onClick={() => {
              const next = !devicesCollapsed;
              setDevicesCollapsed(next);
              try {
                localStorage.setItem(DEVICES_OPEN_KEY, next ? "0" : "1");
              } catch {
                // Only a convenience.
              }
            }}
            className="flex h-6 w-full items-center gap-1.5 px-3 text-xs font-medium text-muted-foreground hover:text-foreground focus-visible:ring-2 focus-visible:ring-ring/60 focus-visible:outline-none pointer-coarse:h-8"
            aria-expanded={!devicesCollapsed}
          >
            <ChevronRightIcon className={cn("size-3 shrink-0 transition-transform", !devicesCollapsed && "rotate-90")} />
            Devices
            {devicesCollapsed && (
              <span className="tabular-nums">
                {connectedEntries.length}/{list.length} online
              </span>
            )}
          </button>
          {!devicesCollapsed && list.map((entry) => (
            <DeviceContext.Provider key={entry.deviceId} value={entry}>
              <DeviceRow
                debugging={debugDevice === entry.deviceId}
                onDebug={() => onDebug(entry.deviceId)}
                onNewProject={() => setNewProjectFor(entry)}
              />
            </DeviceContext.Provider>
          ))}
        </div>
      )}

      <SidebarFooter />

      {newProjectFor && (
        <NewProjectDialog
          peer={newProjectFor.peer}
          deviceId={newProjectFor.deviceId}
          home={newProjectFor.info.data?.home}
          canClone={hasFeature(newProjectFor, "clone")}
          canMkdir={hasFeature(newProjectFor, "mkdir")}
          open
          onOpenChange={(o) => !o && setNewProjectFor(null)}
          onCreated={(p) => {
            newProjectFor.projects.refetch();
            const key = projectKey(newProjectFor.deviceId, p.id);
            if (collapsed.has(key)) toggle(key);
          }}
        />
      )}

      <RenameDialog
        open={pending?.kind === "rename-project" || pending?.kind === "rename-thread"}
        onOpenChange={(o) => !o && setPending(null)}
        title={pending?.kind === "rename-project" ? "Rename project" : "Rename thread"}
        initial={
          pending?.kind === "rename-project"
            ? pending.project.name
            : pending?.kind === "rename-thread"
              ? pending.thread.name
              : ""
        }
        onSubmit={async (name) => {
          if (pending?.kind === "rename-project") {
            await pending.entry.peer.call("projects.rename", { id: pending.project.id, name });
            pending.entry.projects.refetch();
          } else if (pending?.kind === "rename-thread") {
            await pending.entry.peer.call("threads.rename", { id: pending.thread.id, name });
            pending.entry.threads.refetch();
          }
        }}
      />

      <ConfirmDialog
        open={pending?.kind === "delete-project" || pending?.kind === "delete-thread"}
        onOpenChange={(o) => !o && setPending(null)}
        title={
          pending?.kind === "delete-project"
            ? `Delete project ${pending.project.name}?`
            : pending?.kind === "delete-thread"
              ? `Delete thread ${pending.thread.name}?`
              : ""
        }
        confirmLabel="Delete"
        description={
          pending?.kind === "delete-project" ? (
            <p>
              Its threads, archived ones included, are deleted and any running shells or Claude sessions in them are
              stopped. Files in <code className="font-mono text-xs text-foreground">{pending.project.path}</code> on{" "}
              {deviceName(pending.entry)} are not touched.
            </p>
          ) : (
            <>
              <p>
                {pending?.kind === "delete-thread" && pending.thread.kind === "claude"
                  ? "Its conversation history in everywhere is deleted and Claude is stopped if it's running."
                  : "If its shell is running, it's killed."}{" "}
                This can't be undone.
              </p>
              {pending?.kind === "delete-thread" && pending.thread.scratchDir && (
                <label className="flex items-start gap-2 text-foreground">
                  <input
                    type="checkbox"
                    className="mt-0.5"
                    checked={removeScratch}
                    onChange={(e) => setRemoveScratch(e.target.checked)}
                  />
                  <span>
                    Also delete its Scratch folder and the files in it. Otherwise the folder stays.
                    <code className="mt-0.5 block font-mono text-xs break-all text-muted-foreground">
                      {pending.thread.scratchDir}
                    </code>
                  </span>
                </label>
              )}
              {pending?.kind === "delete-thread" && pending.thread.worktree && (
                <label className="flex items-start gap-2 text-foreground">
                  <input
                    type="checkbox"
                    className="mt-0.5"
                    checked={removeWorktree}
                    onChange={(e) => setRemoveWorktree(e.target.checked)}
                  />
                  <span>
                    Also delete its worktree, including uncommitted changes. The branch is kept.
                    <code className="mt-0.5 block font-mono text-xs break-all text-muted-foreground">
                      {pending.thread.worktree}
                    </code>
                  </span>
                </label>
              )}
            </>
          )
        }
        onConfirm={async () => {
          if (pending?.kind === "delete-project") {
            const { entry, project } = pending;
            await entry.peer.call("projects.delete", { id: project.id });
            entry.projects.refetch();
            entry.threads.refetch();
            const doomed = entry.threads.data?.some((t) => t.projectId === project.id && isActive(entry, t));
            if (doomed) await navigate({ to: "/" });
          } else if (pending?.kind === "delete-thread") {
            const { entry, thread } = pending;
            await entry.peer.call("threads.delete", {
              id: thread.id,
              keepWorktree: !removeWorktree,
              ...(thread.scratchDir && removeScratch ? { removeScratch: true } : {}),
            });
            entry.threads.refetch();
            if (isActive(entry, thread)) await navigate({ to: "/" });
          }
        }}
      />
    </aside>
  );
}

/** A device in the sidebar footer: its state, updates, and what's done per device. */
function DeviceRow({
  debugging,
  onDebug,
  onNewProject,
}: {
  debugging: boolean;
  onDebug: () => void;
  onNewProject: () => void;
}) {
  const entry = useDevice();
  const { device, conn, info, peer } = entry;
  const online = useDeviceOnline(device.id);
  const update = useUpdateCheck();
  const claudeUpdate = useClaudeUpdateCheck();
  const claudeAuth = useClaudeAuth();
  const live = conn.state === "connected";
  const [updating, setUpdating] = useState<"device" | "claude" | "signIn" | null>(null);
  const deviceUpdate = live && update.data?.available ? update.data : undefined;
  const claudeNew = live && claudeUpdate.data?.available ? claudeUpdate.data : undefined;
  const hasUpdate = !!deviceUpdate || !!claudeNew;
  const needsSignIn = live && signedOut(claudeAuth.data);
  const checkStatus = updateStatus(update);
  const status = needsSignIn
    ? "Claude Code signed out"
    : live
      ? info.data
        ? `${info.data.os}/${info.data.arch} · ${info.data.version}`
        : "Connected"
      : conn.state === "offline"
        ? "Offline"
        : conn.state === "failed"
          ? "Unreachable"
          : "Connecting…";

  return (
    <div>
      <div className="group flex h-8 items-center gap-2 rounded-md pr-1.5 pl-3 hover:bg-accent/40">
        <PresenceDot online={online} />
        <Link
          to="/d/$deviceId"
          params={{ deviceId: device.id }}
          className="flex min-w-0 flex-1 items-baseline gap-2 rounded-sm focus-visible:ring-2 focus-visible:ring-ring/60 focus-visible:outline-none"
          title={`Open ${deviceName(entry)}`}
        >
          <span className="truncate">{deviceName(entry)}</span>
          <span
            className={cn(
              "truncate text-[11px] text-muted-foreground",
              (conn.state === "failed" || needsSignIn) && "text-warn",
            )}
          >
            {status}
          </span>
        </Link>
        <DropdownMenu>
          <DropdownMenuTrigger asChild>
            <Button
              variant="ghost"
              size="icon-sm"
              className={cn(
                "relative opacity-0 group-hover:opacity-100 focus-visible:opacity-100 data-[state=open]:opacity-100 pointer-coarse:opacity-100",
                (debugging || hasUpdate || needsSignIn) && "opacity-100",
              )}
              aria-label={`Actions for ${deviceName(entry)}${needsSignIn ? " (Claude Code signed out)" : hasUpdate ? " (update available)" : ""}`}
              title={needsSignIn ? "Claude Code signed out" : hasUpdate ? "Update available" : undefined}
            >
              <MoreHorizontalIcon />
              {(hasUpdate || needsSignIn) && (
                <span
                  className={cn(
                    "absolute top-0.5 right-0.5 size-1.5 rounded-full",
                    needsSignIn ? "bg-warn" : "bg-primary",
                  )}
                />
              )}
            </Button>
          </DropdownMenuTrigger>
          <DropdownMenuContent align="end" side="top">
            <DropdownMenuItem disabled={!live} onSelect={onNewProject}>
              <FolderPlusIcon />
              New project…
            </DropdownMenuItem>
            {live &&
              devicePlugins(info.data).flatMap((p) =>
                (p.device?.menu ?? []).map((Item, i) => <Item key={`${p.id}:${i}`} entry={entry} />),
              )}
            {conn.state === "failed" && (
              <DropdownMenuItem onSelect={() => peer.retry()}>
                <RotateCcwIcon />
                Try connecting again
              </DropdownMenuItem>
            )}
            {live && info.data && (
              <>
                <DropdownMenuSeparator />
                {needsSignIn && (
                  <DropdownMenuItem className="text-warn" onSelect={() => setUpdating("signIn")}>
                    <KeyRoundIcon />
                    Sign in to Claude Code…
                  </DropdownMenuItem>
                )}
                {deviceUpdate && (
                  <DropdownMenuItem className="text-primary" onSelect={() => setUpdating("device")}>
                    <ArrowUpCircleIcon />
                    <span className="flex-1">Update everywhere to {deviceUpdate.latest}</span>
                    <span className="text-xs text-muted-foreground">{deviceUpdate.current}</span>
                  </DropdownMenuItem>
                )}
                {claudeNew && (
                  <DropdownMenuItem className="text-primary" onSelect={() => setUpdating("claude")}>
                    <ArrowUpCircleIcon />
                    <span className="flex-1">Update Claude Code to {claudeNew.latest}</span>
                    <span className="text-xs text-muted-foreground">{claudeNew.current}</span>
                  </DropdownMenuItem>
                )}
                <DropdownMenuItem
                  disabled={update.checking}
                  // Stays open, so the result shows.
                  onSelect={(e) => {
                    e.preventDefault();
                    info.refetch();
                    if (update.supported) update.check(true);
                    claudeUpdate.check(true);
                  }}
                >
                  <RotateCwIcon className={cn(update.checking && "animate-spin")} />
                  <span className="grid">
                    Check for updates
                    {checkStatus && (
                      <span className={cn("text-xs text-muted-foreground", update.error && "text-warn")}>
                        {checkStatus}
                      </span>
                    )}
                  </span>
                </DropdownMenuItem>
                {update.autoSupported && update.data && !update.data.reason && (
                  <DropdownMenuCheckboxItem
                    checked={!!update.data.auto}
                    // Stays open, so the result shows.
                    onSelect={(e) => e.preventDefault()}
                    onCheckedChange={(on) => void update.setAuto(on)}
                  >
                    <span className="grid">
                      Update when idle
                      <span className="text-xs text-muted-foreground">
                        {autoStatus(update) ??
                          (update.data.auto
                            ? "When no agent, process, terminal command or remote desktop is busy"
                            : "Off: updates only when you choose")}
                      </span>
                    </span>
                  </DropdownMenuCheckboxItem>
                )}
                <DropdownMenuSeparator />
              </>
            )}
            <DropdownMenuItem onSelect={onDebug}>
              <BugIcon />
              {debugging ? "Hide connection debug" : "Connection debug"}
            </DropdownMenuItem>
          </DropdownMenuContent>
        </DropdownMenu>
      </div>
      <DeviceUpdate update={update} open={updating === "device"} onOpenChange={(o) => setUpdating(o ? "device" : null)} />
      <ClaudeUpdate update={claudeUpdate} open={updating === "claude"} onOpenChange={(o) => setUpdating(o ? "claude" : null)} />
      <ClaudeSignIn
        auth={claudeAuth.data}
        open={updating === "signIn"}
        onOpenChange={(o) => setUpdating(o ? "signIn" : null)}
      />
    </div>
  );
}

function ThreadRow({
  deviceId,
  thread: t,
  active,
  detail,
  flat,
  dimmed,
  idle,
  actions,
}: {
  deviceId: string;
  thread: Thread;
  active: boolean;
  /** Listed under the idle row: how long since it was touched. */
  idle?: { days: number; at: number };
  /** Shown under the name (archived threads: their project and device). */
  detail?: string;
  /** Not nested under a project, so not indented. */
  flat?: boolean;
  /** Its device isn't connected. */
  dimmed?: boolean;
  actions: React.ReactNode;
}) {
  // Open beside the thread in focus.
  const grid = useThreadGrid();
  const beside = !active && grid.cells.length > 1 && grid.cells.some((c) => c.deviceId === deviceId && c.threadId === t.id);
  return (
    <li
      className={cn(
        "group flex items-center rounded-md pr-1",
        detail ? "min-h-7 py-0.5" : "h-7 pointer-coarse:h-10",
        active ? "bg-accent text-accent-foreground" : beside ? "bg-accent/40 hover:bg-accent/60" : "hover:bg-accent/60",
        dimmed && "opacity-50",
      )}
    >
      <Link
        to="/d/$deviceId/t/$threadId"
        params={{ deviceId, threadId: t.id }}
        // Opening a thread gives it the preview tab; a double-click keeps the tab, as in VS Code.
        onDoubleClick={() => retainThread(deviceId, t.id, t)}
        // Dragged onto the thread area, it opens there or beside the others.
        onDragStart={(e) => {
          e.dataTransfer.setData(THREAD_DRAG_TYPE, JSON.stringify({ deviceId, threadId: t.id }));
          threadDrag.start(deviceId, t.id);
        }}
        onDragEnd={() => threadDrag.end()}
        className={cn(
          "flex h-full min-w-0 flex-1 items-center gap-1.5 rounded-md focus-visible:ring-2 focus-visible:ring-ring/60 focus-visible:outline-none",
          flat ? "pl-2" : "pl-7",
        )}
      >
        <KindIcon kind={t.kind} deviceId={deviceId} className={cn("size-3.5 shrink-0", active ? "text-primary" : "text-muted-foreground")} />
        <span className="grid min-w-0">
          <span className="flex min-w-0 items-center gap-1">
            <span className={cn("truncate", !active && (idle ? "text-muted-foreground" : "text-foreground/85"))}>
              {t.name}
            </span>
            {t.pinnedAt && <PinIcon aria-label="Pinned" className="size-3 shrink-0 text-muted-foreground" />}
          </span>
          {detail && <span className="truncate text-[11px] text-muted-foreground">{detail}</span>}
        </span>
        {idle ? (
          <span className="ml-auto flex shrink-0 items-center gap-1.5 pl-1">
            <span
              className="text-[11px] text-muted-foreground tabular-nums"
              title={`${t.doneAt === idle.at ? "Done" : "Last touched"} ${new Date(idle.at).toLocaleString()}`}
            >
              {idle.days}d
            </span>
            <ThreadStatusDot thread={t} deviceId={deviceId} />
          </span>
        ) : (
          <ThreadStatusDot thread={t} deviceId={deviceId} />
        )}
      </Link>
      <DropdownMenu>
        <DropdownMenuTrigger asChild>
          <Button
            variant="ghost"
            size="icon-sm"
            className="ml-1 opacity-0 group-hover:opacity-100 focus-visible:opacity-100 data-[state=open]:opacity-100 pointer-coarse:size-8 pointer-coarse:opacity-100"
            aria-label={`Actions for ${t.name}`}
          >
            <MoreHorizontalIcon />
          </Button>
        </DropdownMenuTrigger>
        <DropdownMenuContent align="start">{actions}</DropdownMenuContent>
      </DropdownMenu>
    </li>
  );
}

/** The row that shows or hides a list's done or idle threads. */
function TuckedThreads({
  kind,
  days = IDLE_DAYS,
  count,
  open,
  onToggle,
  flat,
}: {
  kind: "done" | "idle" | "more";
  /** idle: after how many days untouched. */
  days?: number;
  count: number;
  open: boolean;
  onToggle: () => void;
  flat?: boolean;
}) {
  const Icon = kind === "done" ? CircleCheckIcon : kind === "more" ? ChevronsDownIcon : HistoryIcon;
  return (
    <li>
      <button
        type="button"
        onClick={onToggle}
        aria-expanded={open}
        title={
          kind === "more"
            ? `In use, but not among the ${PROJECT_CAP} most recently touched. Pin one to keep it in view.`
            : kind === "done"
            ? "Their work is done, said Claude (or you). Nothing in them is stopped or deleted; writing in one, or Reopen, puts it back in the list."
            : `Untouched for ${days === 1 ? "a day" : `${days} days`} or more. Nothing in them is stopped or deleted; opening one puts it back in the list.`
        }
        className={cn(
          "flex h-6 w-full items-center gap-1.5 rounded-md pr-2 text-xs text-muted-foreground hover:bg-accent/60 hover:text-foreground focus-visible:ring-2 focus-visible:ring-ring/60 focus-visible:outline-none pointer-coarse:h-9",
          flat ? "pl-2" : "pl-7",
        )}
      >
        <Icon className="size-3.5 shrink-0" />
        <span className="tabular-nums">
          {count} {kind}
        </span>
        <ChevronRightIcon className={cn("ml-auto size-3 shrink-0 transition-transform", open && "rotate-90")} />
      </button>
    </li>
  );
}

function NewThreadItems({ entry, claude, onPick }: { entry: Entry; claude: boolean; onPick: (kind: ThreadKind) => void }) {
  // Other thread kinds: other agents, installed plugins' (the two above are drawn as they are).
  const pluginKinds = (entry.info.data?.plugins ?? []).flatMap((p) =>
    (p.contributes.kinds ?? [])
      .filter((k) => k.thread && k.kind !== "terminal" && k.kind !== "claude")
      .map((k) => ({ ...k, Icon: pluginLogoIcon(k.icon ?? p.icon) })),
  );
  return (
    <>
      <DropdownMenuItem onSelect={() => onPick("terminal")}>
        <SquareTerminalIcon />
        New terminal
      </DropdownMenuItem>
      <DropdownMenuItem
        disabled={!claude}
        onSelect={() => onPick("claude")}
        title={claude ? undefined : "Update the daemon to use Claude threads (run `everywhere update` on the device)"}
      >
        <ClaudeIcon />
        {claude ? "New Claude thread" : "Claude needs a daemon update"}
      </DropdownMenuItem>
      {pluginKinds.map((k) => (
        <DropdownMenuItem key={k.kind} onSelect={() => onPick(k.kind)}>
          <k.Icon />
          New {k.title} thread
        </DropdownMenuItem>
      ))}
    </>
  );
}

const CLONE_STAGES: Record<CloneStatus["stage"], string> = {
  connecting: "Connecting",
  counting: "Counting",
  receiving: "Downloading",
  resolving: "Resolving",
  checkout: "Checking out",
};

/** A clone into the project: its progress, or why it failed. */
function CloneBadge({ clone }: { clone: CloneStatus | undefined }) {
  if (!clone || clone.phase === "done") return null;
  if (clone.phase === "failed") {
    return (
      <span className="shrink-0 text-[11px] text-destructive" title={clone.error}>
        Clone failed
      </span>
    );
  }
  const pct = clone.percent >= 0 ? ` ${clone.percent}%` : "";
  return (
    <span
      className="flex shrink-0 items-center gap-1 text-[11px] text-muted-foreground tabular-nums"
      title={`Cloning ${clone.url}${clone.detail ? ` — ${clone.detail}` : ""}`}
    >
      <LoaderIcon className="size-3 animate-spin" />
      {CLONE_STAGES[clone.stage]}
      {pct}
    </span>
  );
}

/** The project's favicon, or a folder (the home project: a house). */
function ProjectGlyph({ entry, project: p, enabled }: { entry: Entry; project: Project; enabled: boolean }) {
  const icon = useProjectIcon(entry.peer, entry.deviceId, p.id, enabled && !p.isHome);
  const [broken, setBroken] = useState<string | null>(null);
  if (icon && broken !== icon) {
    return (
      <img
        src={icon}
        alt=""
        className="size-3.5 shrink-0 rounded-[25%] object-contain"
        onError={() => setBroken(icon)}
      />
    );
  }
  const Icon = p.isHome ? HomeIcon : FolderIcon;
  return <Icon className="size-3.5 shrink-0 text-muted-foreground" />;
}

/** Mint means live (shell or idle claude); claude threads also show what they're doing. */
export function ThreadStatusDot({ thread: t, deviceId }: { thread: Thread; deviceId?: string }) {
  const dot = <ThreadDot thread={t} />;
  const badges = threadBadges();
  if (badges.length === 0) return dot;
  return (
    <span className="ml-auto flex shrink-0 items-center gap-1.5">
      {badges.map((Badge, i) => (
        <Badge key={i} thread={t} deviceId={deviceId} />
      ))}
      {dot}
    </span>
  );
}

function ThreadDot({ thread: t }: { thread: Thread }) {
  const s = t.agentStatus;
  if (s === "working" || s === "starting") {
    return <span className="ml-auto size-1.5 shrink-0 animate-pulse rounded-full bg-primary" title="Working" />;
  }
  if (s === "waiting") {
    return <span className="ml-auto size-1.5 shrink-0 rounded-full bg-warn" title="Waiting for you" />;
  }
  if (s === "error") {
    return <span className="ml-auto size-1.5 shrink-0 rounded-full bg-destructive" title="Stopped with an error" />;
  }
  if (!t.running) return null;
  return (
    <span
      className="ml-auto size-1.5 shrink-0 rounded-full bg-live"
      title={t.kind === "terminal" ? "Shell running" : "Running"}
      aria-label="running"
    />
  );
}

/** Settings and the signed-in account, at the bottom of the sidebar. */
function SidebarFooter() {
  const navigate = useNavigate();
  const user = useAuth()?.user;
  const installApp = useInstallApp();
  return (
    <div className="flex shrink-0 items-center gap-1 border-t px-1.5 py-1.5">
      <DropdownMenu>
        <DropdownMenuTrigger asChild>
          <Button variant="ghost" size="sm" className="min-w-0 flex-1 justify-start text-foreground">
            <UserIcon className="text-muted-foreground" />
            <span className="truncate">{user?.username ?? "Account"}</span>
            <ChevronsUpDownIcon className="ml-auto text-muted-foreground" />
          </Button>
        </DropdownMenuTrigger>
        <DropdownMenuContent align="start" side="top" className="w-56">
          <DropdownMenuLabel>Signed in as {user?.username}</DropdownMenuLabel>
          <DropdownMenuSeparator />
          {installApp && (
            <DropdownMenuItem onSelect={installApp}>
              <MonitorDownIcon />
              Install app
            </DropdownMenuItem>
          )}
          <DropdownMenuItem
            onSelect={async () => {
              await auth.logout();
              await navigate({ to: "/login" });
            }}
          >
            <LogOutIcon />
            Log out
          </DropdownMenuItem>
        </DropdownMenuContent>
      </DropdownMenu>
      <Button variant="ghost" size="sm" className="shrink-0" asChild>
        <Link to="/settings" activeProps={{ className: "bg-accent text-accent-foreground" }}>
          <SettingsIcon />
          Settings
        </Link>
      </Button>
    </div>
  );
}

function SidebarSkeleton() {
  return (
    <ul className="flex flex-col gap-2 px-2 py-1" aria-hidden>
      {[48, 32, 40].map((w) => (
        <li key={w} className="h-3 rounded bg-muted-foreground/10" style={{ width: `${w}%` }} />
      ))}
    </ul>
  );
}

/** Opens the search overlay; its title says the shortcut. */
function SearchButton() {
  const openSearch = useOpenSearch();
  const shortcut = formatShortcut(useSearchShortcut());
  return (
    <Button
      variant="ghost"
      size="icon-sm"
      className="-mr-1.5 shrink-0 pointer-coarse:size-8"
      onClick={openSearch}
      aria-label="Search threads"
      title={`Search every thread (${shortcut})`}
    >
      <SearchIcon />
    </Button>
  );
}
