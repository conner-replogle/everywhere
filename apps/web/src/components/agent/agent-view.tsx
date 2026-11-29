import type { AgentCommand, AgentLimit, AgentModel, AgentState, AgentStreaming, PermissionMode } from "@everywhere/protocol";
import {
  ArchiveRestoreIcon,
  ArrowUpIcon,
  ChevronDownIcon,
  PaperclipIcon,
  RotateCcwIcon,
  RotateCwIcon,
  SquareIcon,
  TargetIcon,
  XIcon,
} from "lucide-react";
import { useCallback, useEffect, useLayoutEffect, useMemo, useRef, useState } from "react";
import { ClaudeSignIn, SignedOutBanner, signedOut, useClaudeAuth } from "@/components/claude-auth";
import { HarnessSignedOutBanner, HarnessSignIn, harnessSignedOut, useHarnessAuth } from "@/components/harness-auth";
import { useDevice } from "@/components/device-context";
import { Button } from "@/components/ui/button";
import {
  Dialog,
  DialogContent,
  DialogDescription,
  DialogFooter,
  DialogHeader,
  DialogTitle,
} from "@/components/ui/dialog";
import {
  DropdownMenu,
  DropdownMenuContent,
  DropdownMenuItem,
  DropdownMenuLabel,
  DropdownMenuTrigger,
} from "@/components/ui/dropdown-menu";
import { type AgentThread, useAgentThread } from "@/lib/agent";
import { api } from "@/lib/api";
import { listenComposer, sendToComposer } from "@/lib/composer-inbox";
import { useDictation } from "@/lib/dictation";
import { loadDraft, saveDraft } from "@/lib/drafts";
import { type DevicePeer, useRpc } from "@/lib/peer";
import { rewriteContext } from "@/lib/rewrite";
import { cn, errorMessage } from "@/lib/utils";
import {
  AttachmentChips,
  ContextMeter,
  DictateButton,
  matchCommands,
  ReasoningMenu,
  RewriteButton,
  SlashMenu,
  UsageMeter,
  useAttachments,
  WorkspacePicker,
} from "./composer-parts";
import { GOAL_COMMAND, GoalBar, goalRunning } from "./goal";
import { PendingRequest } from "./pending";
import { ResumeBanner } from "./resume-banner";
import { useAutoRecap } from "./auto-recap";
import { PERMISSION_MODES } from "@/lib/permission-modes";
import { usePrefs } from "@/lib/prefs";
import type { TimelineFilter } from "@/plugins/types";
import { buildItems, type Item, RECAP_PROMPT, Timeline, type UserEvent } from "./timeline";
import { useCellFocused } from "@/components/cell-focus";


/** A tool call claude made, for plugins that react to it (see ThreadEvents["agent.toolUses"]). */
export interface ToolUse {
  name: string;
  input: unknown;
  at: number;
  /** Made in the last 30 s, not history being replayed. */
  recent: boolean;
}

/** Timeline items drawn at first; earlier ones load on request. */
const PAGE = 150;

// Features of the engine rather than of claude.
const shared = ["attachments", "history", "worktrees", "goal"];

const EMPTY_STREAMING: AgentStreaming[] = [];

export function AgentView({
  peer,
  threadId,
  projectId,
  generation,
  cwd,
  onToolUses,
  onInteract,
  aboveComposer,
  filters = [],
  archived,
  scratch,
}: {
  peer: DevicePeer;
  threadId: string;
  projectId: string;
  generation: number;
  /** The project directory, for showing paths relative to it. */
  cwd?: string;
  /** Called with the tool calls in new events (each batch oldest first), so plugins can react (open the browser…). */
  onToolUses?: (uses: ToolUse[]) => void;
  /** Called when the user acts in the thread: sends a prompt, answers claude, interrupts, changes a setting. */
  onInteract?: () => void;
  /** What plugins show above the composer (the thread's processes…). */
  aboveComposer?: React.ReactNode;
  /** Ways plugins offer to filter the timeline ("Changes to this computer"). */
  filters?: TimelineFilter[];
  /** Set while the thread is archived: its history shows, with a way back instead of the composer. */
  archived?: { onRestore: () => void; error: string | null };
  /** A Scratch thread: it works in a folder of its own. */
  scratch?: boolean;
}) {
  const agent = useAgentThread(peer, threadId, generation);
  const { state } = agent;
  // What the user sends; the automatic recap goes through agent.send instead.
  const user: AgentThread = {
    ...agent,
    send: (msg) => {
      onInteract?.();
      agent.send(msg);
    },
  };

  // Tell plugins about claude's tool calls, marking history being replayed.
  const seenSeq = useRef(0);
  const onToolUsesRef = useRef(onToolUses);
  onToolUsesRef.current = onToolUses;
  useEffect(() => {
    const fresh = agent.events.filter((e) => e.seq > seenSeq.current);
    if (!fresh.length) return;
    seenSeq.current = fresh[fresh.length - 1]!.seq;
    const uses: ToolUse[] = [];
    for (const e of fresh) {
      if (e.event.type === "tool") {
        uses.push({ name: e.event.name, input: e.event.input, at: e.at, recent: Date.now() - e.at < 30_000 });
      }
    }
    if (uses.length) onToolUsesRef.current?.(uses);
  }, [agent.events]);
  const deviceCtx = useDevice();
  const { info } = deviceCtx;
  // Another agent than Claude: what it supports, and its name.
  const harness = state?.harness;
  const name = harness?.title ?? "Claude";
  // Claude's features, as the device reports them; other agents run on the
  // same engine, so they share those that aren't claude's own.
  const features = (info.data?.features ?? []).filter((f) => !harness || shared.includes(f));
  // Before the thread has run, models and commands come from a probe of the device's claude.
  const needModels = features.includes("worktrees") && !!state && !harness && state.models.length === 0;
  const agentInfo = useRpc(peer, "agent.info", {}, [], needModels);
  const models = state?.models.length ? state.models : (agentInfo.data?.models ?? []);
  const canGoal = features.includes("goal");
  const agentCommands = state?.commands?.length ? state.commands : (agentInfo.data?.commands ?? []);
  // The daemon runs /goal itself, in place of any the agent has.
  const commands = useMemo(
    () => (canGoal ? [GOAL_COMMAND, ...agentCommands.filter((c) => c.name !== "goal")] : agentCommands),
    [canGoal, agentCommands],
  );
  const limits = state?.limits?.length ? state.limits : agentInfo.data?.limits;
  const unlocked = !!state && !state.workspace.locked;
  const git = useRpc(peer, "git.info", { projectId }, [], unlocked && features.includes("worktrees"));
  // Paths are shown relative to wherever claude works: the worktree, if any.
  const workdir = state?.workspace.path || cwd;
  const allItems = useMemo(() => buildItems(agent.events), [agent.events]);
  // Plugins' filters (Scratch's change trail), each with what it keeps.
  // The filters come as a new array each render; they change when their ids do.
  const filtersRef = useRef(filters);
  filtersRef.current = filters;
  const filterIds = filters.map((f) => f.id).join("\n");
  const filtered = useMemo(
    () =>
      filtersRef.current
        .map((f) => ({ filter: f, items: f.apply(allItems, workdir) as Item[] }))
        .filter((x) => x.items.length > 0),
    // eslint-disable-next-line react-hooks/exhaustive-deps
    [filterIds, allItems, workdir],
  );
  const [filterId, setFilterId] = useState<string | null>(null);
  const activeFilter = filtered.find((x) => x.filter.id === filterId);
  const [shown, setShown] = useState(PAGE);
  const items = useMemo(() => activeFilter?.items ?? allItems.slice(-shown), [activeFilter, allItems, shown]);
  const hidden = activeFilter ? 0 : allItems.length - items.length;
  const canPage = features.includes("history");
  const busy = state?.status === "working" || state?.status === "waiting" || state?.status === "starting";
  // /compact is a prompt like any other; offered only when one could be sent.
  const canCompact =
    !archived && !busy && agent.attached && agent.synced && !state?.pending.length && commands.some((c) => c.name === "compact");
  const compact = useCallback(() => user.send({ t: "send", text: "/compact" }), [user]);
  const cancelRecap = useCallback(() => agent.send({ t: "interrupt" }), [agent.send]);
  const openSignIn = useCallback(() => setSigningIn(true), []);
  const claudeAuth = useClaudeAuth();
  const [signingIn, setSigningIn] = useState(false);
  const onSignIn = !harness && signedOut(claudeAuth.data) ? openSignIn : undefined;
  // Another agent's sign-in on the device (Antigravity's with Google).
  const harnessAuth = useHarnessAuth(deviceCtx, harness?.kind ?? "", !!harness && !archived);
  const [harnessSigningIn, setHarnessSigningIn] = useState(false);
  const harnessOut = !!harness && harnessSignedOut(harnessAuth.data);
  const prefs = usePrefs();
  useAutoRecap({
    threadId,
    enabled: prefs.autoRecap,
    ready: !archived && agent.attached && agent.synced,
    state,
    events: agent.events,
    commands,
    send: () => agent.send({ t: "send", text: RECAP_PROMPT }),
  });

  // Rolling back puts the prompt back in the composer once the device has done it.
  const [rewindTo, setRewindTo] = useState<UserEvent | null>(null);
  const rewound = useRef<UserEvent | null>(null);
  const onRewind = useCallback((prompt: UserEvent) => setRewindTo(prompt), []);
  useEffect(() => {
    const prompt = rewound.current;
    if (!prompt) return;
    const done = agent.events.some((e) => e.event.type === "rewind" && e.event.id === prompt.id);
    if (!done) return;
    rewound.current = null;
    if (prompt.text) sendToComposer(threadId, { text: prompt.text, files: [] });
  }, [agent.events, threadId]);

  // Follow new output while the user is at the bottom.
  const scrollRef = useRef<HTMLDivElement>(null);
  const atBottom = useRef(true);
  const lastTop = useRef(0);
  // Set when earlier items are asked for, to keep the view where it was once
  // they're added above; a page from the device may arrive renders later.
  const heightBefore = useRef<number | null>(null);
  const firstKey = items[0]?.key;
  const lastFirstKey = useRef(firstKey);
  useLayoutEffect(() => {
    const el = scrollRef.current;
    const grewAbove = firstKey !== undefined && lastFirstKey.current !== undefined && firstKey < lastFirstKey.current;
    lastFirstKey.current = firstKey;
    if (!el) return;
    if (grewAbove && heightBefore.current !== null) {
      el.scrollTop += el.scrollHeight - heightBefore.current;
      heightBefore.current = null;
    } else if (atBottom.current) el.scrollTop = el.scrollHeight;
  }, [items, state?.streaming, firstKey]);
  // Layout that settles after a render (images, the composer growing, the
  // status bar appearing) would leave the view above the bottom until the
  // next render. The observer runs before paint, so it never shows.
  const contentRef = useRef<HTMLDivElement>(null);
  useLayoutEffect(() => {
    const el = scrollRef.current;
    const content = contentRef.current;
    if (!el || !content) return;
    const ro = new ResizeObserver(() => {
      if (atBottom.current) el.scrollTop = el.scrollHeight;
    });
    ro.observe(el);
    ro.observe(content);
    return () => ro.disconnect();
  }, []);
  const showEarlier = () => {
    heightBefore.current = scrollRef.current?.scrollHeight ?? null;
    if (hidden > 0) setShown((n) => n + PAGE);
    else {
      setShown(allItems.length + PAGE);
      agent.loadEarlier();
    }
  };

  return (
    <div className="flex h-full min-h-0 flex-col">
      <div
        ref={scrollRef}
        className="min-h-0 flex-1 overflow-y-auto overscroll-contain"
        onScroll={(e) => {
          const el = e.currentTarget;
          const gap = el.scrollHeight - el.scrollTop - el.clientHeight;
          // Any upward scroll unpins, however small: a touch drag moves a few pixels per event,
          // and a distance threshold alone would snap it back to the bottom on every streamed token.
          if (gap <= 1) atBottom.current = true;
          else if (el.scrollTop < lastTop.current) atBottom.current = false;
          else if (gap < 40) atBottom.current = true;
          lastTop.current = el.scrollTop;
        }}
      >
        <div ref={contentRef} className="mx-auto flex max-w-3xl flex-col gap-3 px-4 py-4">
          {hidden > 0 || (agent.truncated && canPage) ? (
            <Button
              variant="ghost"
              size="sm"
              className="self-center text-muted-foreground"
              disabled={agent.loadingEarlier || (hidden === 0 && !agent.attached)}
              onClick={showEarlier}
            >
              {agent.loadingEarlier ? "Loading earlier…" : hidden > 0 ? `Show earlier (${hidden})` : "Show earlier"}
            </Button>
          ) : (
            agent.truncated && <p className="text-center text-xs text-muted-foreground">Older messages aren't shown.</p>
          )}
          {filtered.length > 0 && (
            <div className="flex items-center gap-2 self-center rounded-full border px-1 py-0.5 text-xs text-muted-foreground">
              <button
                type="button"
                onClick={() => setFilterId(null)}
                className={cn("rounded-full px-2 py-0.5", !activeFilter ? "bg-secondary text-foreground" : "hover:text-foreground")}
                aria-pressed={!activeFilter}
              >
                Everything
              </button>
              {filtered.map(({ filter: f, items: kept }) => (
                <button
                  key={f.id}
                  type="button"
                  onClick={() => setFilterId(f.id)}
                  className={cn(
                    "rounded-full px-2 py-0.5",
                    activeFilter?.filter.id === f.id ? "bg-secondary text-foreground" : "hover:text-foreground",
                  )}
                  aria-pressed={activeFilter?.filter.id === f.id}
                  title={f.title}
                >
                  {f.label} ({kept.length})
                </button>
              ))}
            </div>
          )}
          {agent.synced && agent.events.length === 0 && <EmptyState scratch={scratch} name={harness?.title} />}
          <Timeline
            items={items}
            peer={peer}
            streaming={activeFilter ? EMPTY_STREAMING : (state?.streaming ?? EMPTY_STREAMING)}
            cwd={workdir}
            working={state?.status === "working"}
            compacting={state?.compacting}
            recapping={state?.recapping}
            onCancelRecap={archived ? undefined : cancelRecap}
            onCompact={canCompact ? compact : undefined}
            onSignIn={archived ? undefined : onSignIn}
            onRewind={features.includes("rewind") && !archived && !busy ? onRewind : undefined}
          />
        </div>
      </div>
      <ClaudeSignIn auth={claudeAuth.data} open={signingIn} onOpenChange={setSigningIn} />
      {harness && (
        <HarnessSignIn
          entry={deviceCtx}
          kind={harness.kind}
          title={harness.title}
          open={harnessSigningIn}
          onOpenChange={setHarnessSigningIn}
          onDone={harnessAuth.refetch}
        />
      )}
      <RewindDialog
        prompt={rewindTo}
        onClose={() => setRewindTo(null)}
        onRewind={(files) => {
          if (!rewindTo) return;
          rewound.current = rewindTo;
          user.send({ t: "rewind", id: rewindTo.id, files });
          setRewindTo(null);
        }}
      />

      {/* The composer sits a little above the bottom edge, where it's easier to see. */}
      <div className="shrink-0 bg-background">
        {archived ? (
          <div className="mx-auto flex max-w-3xl flex-wrap items-center gap-3 px-4 pt-1 pb-5 @min-[48rem]:pb-8">
            <p className="min-w-0 flex-1 text-[13px] text-muted-foreground">
              {archived.error ?? "This thread is archived. Restore it to keep going; {name} picks up where it left off."}
            </p>
            <Button size="sm" variant="secondary" onClick={archived.onRestore}>
              <ArchiveRestoreIcon />
              Restore
            </Button>
          </div>
        ) : (
          <div className="mx-auto grid max-w-3xl gap-2 px-4 pt-1 pb-5 @min-[48rem]:pb-8">
            {state?.pending.map((r) => (
              <PendingRequest key={r.id} request={r} cwd={workdir} respond={user.send} agent={harness?.title} />
            ))}
            {claudeAuth.data && onSignIn && <SignedOutBanner auth={claudeAuth.data} onSignIn={onSignIn} />}
            {harnessOut && harnessAuth.data && (
              <HarnessSignedOutBanner auth={harnessAuth.data} onSignIn={() => setHarnessSigningIn(true)} />
            )}
            <ResumeBanner threadId={threadId} context={state?.context} canCompact={canCompact} onCompact={compact} />
            {canGoal && (
              <GoalBar
                goal={state?.goal}
                wake={state?.wake}
                name={name}
                disabled={!agent.attached || !agent.synced}
                send={user.send}
              />
            )}
            {aboveComposer}
            <StatusBar agent={agent} name={name} />
            <Composer
              agent={user}
              busy={busy}
              peer={peer}
              threadId={threadId}
              models={models}
              commands={commands}
              onCompact={canCompact ? compact : undefined}
              limits={limits}
              git={git.data}
              canAttach={features.includes("attachments")}
              canGoal={canGoal}
              name={name}
            />
            {!harness && agentInfo.data && !agentInfo.data.available && (
              <p className="text-xs text-destructive">Claude isn't usable on this device: {agentInfo.data.error}</p>
            )}
          </div>
        )}
      </div>
    </div>
  );
}

function RewindDialog({
  prompt,
  onClose,
  onRewind,
}: {
  prompt: UserEvent | null;
  onClose: () => void;
  onRewind: (files: boolean) => void;
}) {
  return (
    <Dialog open={!!prompt} onOpenChange={(o) => !o && onClose()}>
      <DialogContent className="max-w-md">
        <DialogHeader>
          <DialogTitle>Roll back to before this message?</DialogTitle>
          <DialogDescription asChild>
            <div className="grid gap-2">
              {prompt?.text && (
                <p className="line-clamp-3 rounded-md bg-secondary px-3 py-2 whitespace-pre-wrap text-foreground">
                  {prompt.text}
                </p>
              )}
              <p>
                Claude forgets this message and everything after it, and the message goes back in the composer to
                edit. Restoring code also undoes Claude&apos;s file edits since then, though not changes made by
                commands it ran.
              </p>
            </div>
          </DialogDescription>
        </DialogHeader>
        <DialogFooter>
          <Button variant="ghost" onClick={onClose}>
            Cancel
          </Button>
          <Button variant="secondary" onClick={() => onRewind(false)}>
            Conversation only
          </Button>
          <Button variant="destructive" onClick={() => onRewind(true)}>
            Conversation and code
          </Button>
        </DialogFooter>
      </DialogContent>
    </Dialog>
  );
}

function EmptyState({ scratch, name }: { scratch?: boolean; name?: string }) {
  if (name) {
    return (
      <div className="py-16 text-center text-muted-foreground">
        <p className="text-[15px] text-foreground">{scratch ? "What do you need done on this computer?" : `Start a conversation with ${name}`}</p>
        <p className="mt-1">
          It runs on this device with your {name} setup, in {scratch ? "a fresh Scratch folder of its own" : "the project directory"}.
        </p>
      </div>
    );
  }
  return (
    <div className="py-16 text-center text-muted-foreground">
      <p className="text-[15px] text-foreground">
        {scratch ? "What do you need done on this computer?" : "Start a conversation with Claude"}
      </p>
      <p className="mt-1">
        {scratch
          ? "It runs on this device with your Claude login, in a fresh Scratch folder of its own that's kept until you delete it."
          : "It runs on this device with your Claude login, in the project directory or its own git worktree."}
      </p>
    </div>
  );
}

function StatusBar({ agent, name }: { agent: AgentThread; name: string }) {
  const { state } = agent;
  if (agent.closed) {
    return (
      <Notice tone="error">
        <span className="flex-1">Disconnected from this thread.</span>
        <Button size="sm" variant="secondary" onClick={agent.reconnect}>
          <RotateCcwIcon />
          Reconnect
        </Button>
      </Notice>
    );
  }
  if (agent.error) {
    return (
      <Notice tone="error">
        <span className="flex-1 whitespace-pre-wrap">{agent.error}</span>
        <button type="button" onClick={agent.dismissError} aria-label="Dismiss">
          <XIcon className="size-3.5" />
        </button>
      </Notice>
    );
  }
  if (state?.status === "error" && state.error) {
    return (
      <Notice tone="error">
        <span className="flex-1 whitespace-pre-wrap">
          {name} stopped: {state.error}
          <span className="text-muted-foreground"> Send a message to start it again.</span>
        </span>
        <Button size="sm" variant="secondary" onClick={() => agent.send({ t: "restart" })}>
          <RotateCwIcon />
          Restart
        </Button>
      </Notice>
    );
  }
  return null;
}

function Notice({ tone, children }: { tone: "error"; children: React.ReactNode }) {
  return (
    <div
      role="status"
      className={cn(
        "flex items-start gap-2 rounded-md px-3 py-2 text-[13px]",
        tone === "error" && "bg-destructive/10 text-destructive",
      )}
    >
      {children}
    </div>
  );
}

function Composer({
  agent,
  busy,
  peer,
  threadId,
  models,
  commands,
  onCompact,
  limits,
  git,
  canAttach,
  canGoal,
  name,
}: {
  agent: AgentThread;
  busy: boolean;
  peer: DevicePeer;
  threadId: string;
  models: AgentModel[];
  commands: AgentCommand[];
  onCompact?: () => void;
  limits: AgentLimit[] | undefined;
  git: Parameters<typeof WorkspacePicker>[0]["git"];
  canAttach: boolean;
  /** The device runs goals: the composer can set one. */
  canGoal: boolean;
  /** The agent's name, for the placeholder. */
  name: string;
}) {
  // Beside other threads, only the focused one's composer takes the keyboard on mount.
  const cellFocused = useCellFocused();
  // Kept per thread, so switching threads or tabs doesn't lose it.
  const [text, setText] = useState(() => loadDraft(threadId));
  useEffect(() => saveDraft(threadId, text), [threadId, text]);
  // The "/" command menu: open while the text is a bare "/word".
  const [slashIndex, setSlashIndex] = useState(0);
  const [slashDismissed, setSlashDismissed] = useState(false);
  const slashTyped = /^\/(\S*)$/.exec(text)?.[1];
  const slashMatches = slashTyped === undefined || slashDismissed ? [] : matchCommands(commands, slashTyped);
  useEffect(() => setSlashIndex(0), [slashTyped]);
  const [dragging, setDragging] = useState(false);
  const ref = useRef<HTMLTextAreaElement>(null);
  const fileInput = useRef<HTMLInputElement>(null);
  const files = useAttachments(peer, threadId);
  const { state } = agent;
  const ready = agent.attached && agent.synced;
  // A recap runs as a turn, but it's background work: no Stop, no "current turn".
  const recapping = !!state?.recapping;
  const active = busy && !recapping;
  // Goal mode: what's sent becomes the thread's goal, which the agent works
  // toward turn after turn. Only while no goal runs; then prompts join it.
  const [goalMode, setGoalMode] = useState(false);
  const settingGoal = goalMode && canGoal && !goalRunning(state?.goal);
  const suggestion = !busy && !settingGoal && text === "" ? state?.suggestion : undefined;
  const model = models.find((m) => m.value === (state?.model || "default"));

  // Drafts from the thread's other panels, like browser annotations.
  const addFiles = files.add;
  useEffect(
    () =>
      listenComposer(threadId, (d) => {
        if (d.files.length) addFiles(d.files);
        if (d.text) setText((t) => (t.trim() ? `${t.trimEnd()}\n\n${d.text}` : d.text));
        ref.current?.focus();
      }),
    [threadId, addFiles],
  );

  // Dictated text joins whatever's typed, on the same line.
  const addDictation = useCallback((said: string) => {
    setText((t) => (t.trim() ? `${t.trimEnd()} ${said}` : said));
    ref.current?.focus();
  }, []);
  // While dictating, the box shows the words as they come and is read-only;
  // they join the draft on Stop.
  const dictation = useDictation(addDictation);
  const dictating = dictation.state !== "idle";
  const shown = dictating && dictation.live ? (text.trim() ? `${text.trimEnd()} ${dictation.live}` : dictation.live) : text;

  // Rewrite: the draft goes to a small model with the recent conversation;
  // the box is read-only meanwhile, so the result can't clobber new typing.
  const [rewriting, setRewriting] = useState(false);
  const [beforeRewrite, setBeforeRewrite] = useState<string | null>(null);
  const [rewriteError, setRewriteError] = useState<string>();
  const rewrite = async () => {
    const draft = text.trim();
    if (!draft || rewriting) return;
    setRewriting(true);
    setRewriteError(undefined);
    try {
      const { text: better } = await api.rewritePrompt(draft, rewriteContext(agent.events));
      setBeforeRewrite(text);
      setText(better);
    } catch (e) {
      setRewriteError(errorMessage(e));
    } finally {
      setRewriting(false);
      ref.current?.focus();
    }
  };

  const acceptSuggestion = () => {
    if (!suggestion) return;
    setText(suggestion);
    // After the text renders, so the cursor lands at its end.
    requestAnimationFrame(() => {
      const el = ref.current;
      el?.focus();
      el?.setSelectionRange(suggestion.length, suggestion.length);
    });
  };

  // autoFocus misses a box that mounts disabled (not attached yet): focus it
  // once it's ready, unless something else has taken focus meanwhile.
  useEffect(() => {
    if (ready && cellFocused && (document.activeElement === document.body || !document.activeElement)) ref.current?.focus();
  }, [ready, cellFocused]);

  const pickCommand = (c: AgentCommand) => {
    setText(`/${c.name} `);
    setSlashDismissed(false);
    ref.current?.focus();
  };

  // Grow with the text, up to a limit; dictation keeps its newest words in view.
  useEffect(() => {
    const el = ref.current;
    if (!el) return;
    el.style.height = "auto";
    el.style.height = `${Math.min(el.scrollHeight, 240)}px`;
    if (dictating) el.scrollTop = el.scrollHeight;
  }, [shown, dictating]);

  // A prompt sent mid-recap would join the recap's turn; it's only a few seconds.
  // Other agents: on a device that takes them mid-turn, one sent now steers
  // the agent (Antigravity) or waits for it, in the same turn; before, nothing
  // could be sent mid-turn.
  const deviceFeatures = useDevice().info.data?.features;
  const queues = !!state?.harness && !!deviceFeatures?.includes("harnessQueue");
  const oneAtATime = !!state?.harness && active && !queues;
  const canSend =
    ready &&
    !dictating &&
    !recapping &&
    !oneAtATime &&
    !files.uploading &&
    (settingGoal ? text.trim() !== "" && files.ready.length === 0 : text.trim() !== "" || files.ready.length > 0);
  const submit = () => {
    if (!canSend) return;
    if (settingGoal) {
      agent.send({ t: "goal", action: "set", text: text.trim() });
      setText("");
      setBeforeRewrite(null);
      setGoalMode(false);
      return;
    }
    const attachments = files.ready.map((a) => a.id);
    agent.send({ t: "send", text: text.trim(), ...(attachments.length ? { attachments } : {}) });
    setText("");
    setBeforeRewrite(null);
    files.clear();
  };

  return (
    <div
      className={cn(
        "rounded-lg border border-input bg-card focus-within:ring-2 focus-within:ring-ring/40",
        dragging && "border-primary ring-2 ring-primary/40",
      )}
      onDragOver={(e) => {
        if (!canAttach || !e.dataTransfer.types.includes("Files")) return;
        e.preventDefault();
        setDragging(true);
      }}
      onDragLeave={() => setDragging(false)}
      onDrop={(e) => {
        setDragging(false);
        if (!canAttach || e.dataTransfer.files.length === 0) return;
        e.preventDefault();
        files.add(e.dataTransfer.files);
      }}
    >
      <AttachmentChips items={files.items} onRemove={files.remove} />
      <SlashMenu matches={slashMatches} active={slashIndex} onPick={pickCommand} onHover={setSlashIndex} />
      <div className="relative">
      <textarea
        ref={ref}
        value={shown}
        rows={1}
        autoFocus={cellFocused}
        disabled={!ready}
        readOnly={rewriting || dictating}
        onChange={(e) => {
          setText(e.target.value);
          setBeforeRewrite(null);
          if (!e.target.value.startsWith("/")) setSlashDismissed(false);
        }}
        onPaste={(e) => {
          if (!canAttach || e.clipboardData.files.length === 0) return;
          e.preventDefault();
          files.add(e.clipboardData.files);
        }}
        onKeyDown={(e) => {
          if (slashMatches.length > 0) {
            if (e.key === "ArrowDown" || e.key === "ArrowUp") {
              e.preventDefault();
              const n = slashMatches.length;
              setSlashIndex((i) => (i + (e.key === "ArrowDown" ? 1 : n - 1)) % n);
              return;
            }
            if ((e.key === "Enter" || e.key === "Tab") && !e.shiftKey && !e.nativeEvent.isComposing) {
              e.preventDefault();
              const c = slashMatches[slashIndex] ?? slashMatches[0];
              if (c) pickCommand(c);
              return;
            }
            if (e.key === "Escape") {
              e.preventDefault();
              setSlashDismissed(true);
              return;
            }
          }
          if (suggestion && (e.key === "Tab" || e.key === "ArrowRight")) {
            e.preventDefault();
            acceptSuggestion();
            return;
          }
          if (e.key === "Enter" && !e.shiftKey && !e.nativeEvent.isComposing) {
            e.preventDefault();
            submit();
          } else if (e.key === "Escape" && active) {
            e.preventDefault();
            agent.send({ t: "interrupt" });
          }
        }}
        placeholder={
          !ready
            ? "Connecting…"
            : settingGoal
              ? `Describe the goal: ${name} keeps working, turn after turn, until it's done`
              : active
                ? oneAtATime
                  ? `${name} is working… (Esc to stop)`
                  : state?.harness
                    ? `Tell ${name} something while it works… (Esc to stop)`
                    : "Add to the current turn… (Esc to stop)"
                : suggestion
                  ? suggestion
                  : `Ask ${name} to do something… (/ for commands)`
        }
        className={cn(
          "block max-h-60 w-full resize-none bg-transparent px-3 pt-2.5 pb-1 outline-none placeholder:text-muted-foreground disabled:opacity-50",
          suggestion && "pr-24",
        )}
      />
      {suggestion && ready && (
        // The suggestion is the placeholder; this puts it in the box.
        <Button
          variant="secondary"
          size="sm"
          className="absolute top-1.5 right-1.5 h-6 gap-1.5 px-2 text-xs"
          onClick={acceptSuggestion}
          title="Use this suggestion (Tab)"
        >
          Use
          <kbd className="rounded-sm border px-1 font-sans text-[10px] text-muted-foreground pointer-coarse:hidden">Tab</kbd>
        </Button>
      )}
      </div>
      <div className="flex items-end gap-1 px-1.5 pb-1.5">
        {/* The controls wrap; send/stop stays pinned bottom-right so it never lands on a row of its own. */}
        <div className="flex min-w-0 flex-1 flex-wrap items-center gap-1">
        {canAttach && (
          <>
            <Button
              variant="ghost"
              size="icon-sm"
              className="size-6"
              disabled={!ready}
              onClick={() => fileInput.current?.click()}
              aria-label="Attach files"
              title="Attach files (or paste, or drop them here)"
            >
              <PaperclipIcon />
            </Button>
            <input
              ref={fileInput}
              type="file"
              multiple
              hidden
              onChange={(e) => {
                if (e.target.files) files.add(e.target.files);
                e.target.value = "";
              }}
            />
          </>
        )}
        <DictateButton disabled={!ready} dictation={dictation} />
        {canGoal && !goalRunning(state?.goal) && (
          <Button
            variant="ghost"
            size="sm"
            className={cn("h-6 px-2 font-normal", settingGoal && "bg-secondary text-primary")}
            disabled={!ready}
            onClick={() => {
              setGoalMode((m) => !m);
              ref.current?.focus();
            }}
            aria-pressed={settingGoal}
            title={
              settingGoal
                ? "Goal mode: what you send becomes the thread's goal. Click to send a normal message."
                : `Set a goal: ${name} works toward it on its own, turn after turn, until it's done (or /goal)`
            }
          >
            <TargetIcon />
            Goal
          </Button>
        )}
        <RewriteButton
          rewriting={rewriting}
          canUndo={beforeRewrite !== null}
          error={rewriteError}
          disabled={!ready || text.trim() === ""}
          onRewrite={rewrite}
          onUndo={() => {
            setText(beforeRewrite ?? "");
            setBeforeRewrite(null);
          }}
          onClearError={() => setRewriteError(undefined)}
        />
        {state?.harness ? (
          state.modes?.length ? (
            <AgentModeMenu state={state} disabled={!ready} onPick={(mode) => agent.send({ t: "setMode", mode })} />
          ) : null
        ) : (
          <ModeMenu state={state} disabled={!ready} onPick={(mode) => agent.send({ t: "setMode", mode })} />
        )}
        <ModelMenu
          state={state}
          models={models}
          disabled={!ready}
          onPick={(model) => agent.send({ t: "setModel", model })}
        />
        {state?.thinking !== undefined && !state.harness && (
          <ReasoningMenu
            model={model}
            effort={state.effort ?? ""}
            thinking={state.thinking}
            disabled={!ready}
            onEffort={(effort) => agent.send({ t: "setEffort", effort })}
            onThinking={(thinking) => agent.send({ t: "setThinking", thinking })}
          />
        )}
        {/* One line that wraps as a piece, the branch name giving way first,
            so a meter never ends up alone on a row. */}
        <span className="flex max-w-full min-w-0 items-center gap-1">
          {state && !state.harness && (
            <WorkspacePicker
              workspace={state.workspace}
              git={git}
              disabled={!ready}
              onPick={(workspace, baseBranch) => agent.send({ t: "setWorkspace", workspace, baseBranch })}
            />
          )}
          <StatusText state={state} />
          {(state?.status === "idle" || state?.status === "working" || state?.status === "waiting") && (
            <Button
              variant="ghost"
              size="icon-sm"
              className="size-6 text-muted-foreground"
              disabled={!ready}
              onClick={() => agent.send({ t: "restart" })}
              aria-label={`Restart ${name}`}
              title={`Restart ${name} (stops any turn in progress; the conversation continues)`}
            >
              <RotateCwIcon />
            </Button>
          )}
          <UsageMeter limits={limits} />
          <ContextMeter context={state?.context} onCompact={onCompact} />
        </span>
        </div>
        {active ? (
          <Button
            size="icon-sm"
            variant="secondary"
            className="size-7 shrink-0"
            onClick={() => agent.send({ t: "interrupt" })}
            aria-label="Stop"
            title="Stop (Esc)"
          >
            <SquareIcon className="fill-current" />
          </Button>
        ) : (
          <Button
            size="icon-sm"
            className="size-7 shrink-0"
            disabled={!canSend}
            onClick={submit}
            aria-label="Send"
            title="Send (Enter)"
          >
            <ArrowUpIcon />
          </Button>
        )}
      </div>
    </div>
  );
}

function StatusText({ state }: { state: AgentState | null }) {
  if (state?.recapping) return null;
  const label = state?.compacting
    ? "Compacting…"
    : state?.status === "starting"
      ? "Starting Claude…"
      : state?.status === "waiting"
        ? "Waiting for you"
        : state?.status === "working"
          ? "Working…"
          : null;
  if (!label) return null;
  return (
    <span className={cn("ml-1 shrink-0 text-xs", state?.status === "waiting" ? "text-warn" : "text-muted-foreground")}>
      {label}
    </span>
  );
}

function ModeMenu({
  state,
  disabled,
  onPick,
}: {
  state: AgentState | null;
  disabled: boolean;
  onPick: (m: PermissionMode) => void;
}) {
  const current = PERMISSION_MODES.find((m) => m.value === state?.permissionMode) ?? PERMISSION_MODES[0]!;
  return (
    <DropdownMenu>
      <DropdownMenuTrigger asChild disabled={disabled}>
        <Button
          variant="ghost"
          size="sm"
          className={cn(
            "h-6 px-2 font-normal",
            current.value === "plan" && "text-primary",
            current.value === "bypassPermissions" && "text-destructive",
          )}
        >
          {current.label}
          <ChevronDownIcon className="size-3" />
        </Button>
      </DropdownMenuTrigger>
      <DropdownMenuContent align="start" side="top">
        <DropdownMenuLabel>Permissions</DropdownMenuLabel>
        {PERMISSION_MODES.map((m) => (
          <DropdownMenuItem key={m.value} onSelect={() => onPick(m.value)}>
            <div className="grid">
              <span className={cn(m.value === current.value && "text-primary")}>{m.label}</span>
              <span className="text-xs text-muted-foreground">{m.hint}</span>
            </div>
          </DropdownMenuItem>
        ))}
      </DropdownMenuContent>
    </DropdownMenu>
  );
}

/** Another agent's own modes (OpenCode's build and plan). */
function AgentModeMenu({ state, disabled, onPick }: { state: AgentState; disabled: boolean; onPick: (mode: string) => void }) {
  const modes = state.modes ?? [];
  const current = modes.find((m) => m.value === state.permissionMode);
  return (
    <DropdownMenu>
      <DropdownMenuTrigger asChild disabled={disabled}>
        <Button variant="ghost" size="sm" className="h-6 px-2 font-normal">
          {current?.label ?? (state.permissionMode || "Mode")}
          <ChevronDownIcon className="size-3" />
        </Button>
      </DropdownMenuTrigger>
      <DropdownMenuContent align="start" side="top">
        <DropdownMenuLabel>Mode</DropdownMenuLabel>
        {modes.map((m) => (
          <DropdownMenuItem key={m.value} onSelect={() => onPick(m.value)}>
            <div className="grid">
              <span className={cn(m.value === current?.value && "text-primary")}>{m.label}</span>
              {m.description && <span className="text-xs text-muted-foreground">{m.description}</span>}
            </div>
          </DropdownMenuItem>
        ))}
      </DropdownMenuContent>
    </DropdownMenu>
  );
}

/**
 * What the model button says: for claude's default, the model it stands for.
 * The running session's own model wins over the shared model list, whose
 * description of "default" can come from another claude (another sign-in).
 */
function modelName(m: AgentModel, models: AgentModel[], active?: string): string {
  if (m.value !== "default") return m.displayName;
  const resolved = active?.replace(/\[.*\]$/, "") || m.resolvedModel;
  const same = resolved && models.find((o) => o.value !== "default" && o.resolvedModel === resolved);
  if (same) return same.displayName;
  if (active) return active;
  return m.description?.split(" · ")[0] ?? m.displayName;
}

function ModelMenu({
  state,
  models,
  disabled,
  onPick,
}: {
  state: AgentState | null;
  models: AgentModel[];
  disabled: boolean;
  onPick: (model: string) => void;
}) {
  const configured = state?.model ?? "";
  const current = models.find((m) => m.value === (configured || "default"));
  const label = current ? modelName(current, models, state?.activeModel) : configured || "Default model";
  const [open, setOpen] = useState(false);
  const [query, setQuery] = useState("");
  // The menu focuses itself as it opens; the search field takes it after.
  const focusSearch = useCallback((el: HTMLInputElement | null) => {
    if (el) requestAnimationFrame(() => el.focus());
  }, []);
  const q = query.trim().toLowerCase();
  const shown = q
    ? models.filter((m) => [m.displayName, m.value, m.description ?? ""].some((s) => s.toLowerCase().includes(q)))
    : models;
  const pick = (m: AgentModel) => onPick(m.value === "default" ? "" : m.value);
  return (
    <DropdownMenu
      open={open}
      onOpenChange={(o) => {
        setOpen(o);
        if (!o) setQuery("");
      }}
    >
      <DropdownMenuTrigger asChild disabled={disabled || models.length === 0}>
        <Button
          variant="ghost"
          size="sm"
          className="h-6 max-w-48 px-2 font-normal"
          title={state?.activeModel ? `Running ${state.activeModel}` : undefined}
        >
          <span className="truncate">{label}</span>
          <ChevronDownIcon className="size-3" />
        </Button>
      </DropdownMenuTrigger>
      <DropdownMenuContent
        align="start"
        side="top"
        className="max-h-96 w-72 overflow-y-auto"
      >
        <DropdownMenuLabel className="flex items-baseline justify-between gap-4">
          Model
          {state?.harness ? (
            state.harness.version && (
              <span className="text-[11px] font-normal text-muted-foreground">
                {state.harness.title} {state.harness.version}
              </span>
            )
          ) : (
            state?.claudeVersion && (
              <span className="text-[11px] font-normal text-muted-foreground">Claude Code {state.claudeVersion}</span>
            )
          )}
        </DropdownMenuLabel>
        <div className="sticky top-0 z-10 bg-popover px-1 pb-1">
          <input
            ref={focusSearch}
            value={query}
            onChange={(e) => setQuery(e.target.value)}
            onKeyDown={(e) => {
              // The menu's own keys (typeahead, arrows) would take the field's.
              if (e.key === "ArrowDown") {
                e.preventDefault();
                e.currentTarget.closest("[role=menu]")?.querySelector<HTMLElement>("[role=menuitem]")?.focus();
              } else if (e.key === "Enter" && shown[0]) {
                e.preventDefault();
                pick(shown[0]);
                setOpen(false);
                setQuery("");
              }
              if (e.key !== "Escape") e.stopPropagation();
            }}
            placeholder="Search models"
            aria-label="Search models"
            className="h-7 w-full rounded-sm border border-input bg-transparent px-2 text-sm outline-none placeholder:text-muted-foreground focus-visible:border-ring"
          />
        </div>
        {shown.map((m) => (
          <DropdownMenuItem key={m.value} onSelect={() => pick(m)}>
            <div className="grid">
              <span className={cn(m === current && "text-primary")}>{m.displayName}</span>
              {m.description && <span className="text-xs text-muted-foreground">{m.description}</span>}
            </div>
          </DropdownMenuItem>
        ))}
        {shown.length === 0 && <div className="px-2 py-1.5 text-sm text-muted-foreground">No models match.</div>}
      </DropdownMenuContent>
    </DropdownMenu>
  );
}
