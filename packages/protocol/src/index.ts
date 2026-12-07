// Wire protocol shared by the Worker, the web app and (mirrored by hand in)
// the Go daemon: daemon/internal/protocol. Keep the two in sync.

// ---------------------------------------------------------------------------
// Hub WebSocket (browser <-> AccountHub DO <-> daemon)
// ---------------------------------------------------------------------------

export interface IceCandidate {
  candidate: string;
  sdpMid?: string | null;
  sdpMLineIndex?: number | null;
  usernameFragment?: string | null;
}

export type SignalData =
  | {
      type: "offer" | "answer";
      sdp: string;
      /** An offer that's an ICE restart of the connection with this sid: a new route, its channels kept. */
      restart?: boolean;
    }
  | { type: "candidate"; candidate: IceCandidate }
  | { type: "bye" };

/**
 * Sent by a browser to the hub. `to` is a device id. `viewing` says which
 * thread the tab shows while it's visible and focused (null otherwise), so the
 * hub doesn't push notifications about a thread someone is looking at.
 * `active` says someone is using the tab and it shows alerts itself, so the
 * hub holds back push notifications altogether.
 */
export type ClientToHub =
  | { t: "signal"; to: string; sid: string; data: SignalData }
  | { t: "viewing"; deviceId: string; threadId: string; active?: boolean }
  | { t: "viewing"; deviceId: null; threadId: null; active?: boolean };

/** Sent by the hub to a browser. `from` is a device id. */
export type HubToClient =
  | { t: "presence"; online: string[] }
  | { t: "presence.update"; deviceId: string; online: boolean }
  | { t: "signal"; from: string; sid: string; data: SignalData }
  | { t: "error"; code: HubErrorCode; message: string; sid?: string }
  /** A daemon's notify, relayed so open tabs can show it in the app. */
  | HubAlert;

/** Sent by a daemon to the hub. `to` is a browser connection id. */
export type DaemonToHub =
  /** features: what the daemon supports over this socket; absent on older daemons. */
  | { t: "hello"; version: string; features?: HubFeature[] }
  | { t: "signal"; to: string; sid: string; data: SignalData }
  /** Answers an rpc request. */
  | { t: "rpc.result"; id: string; result?: unknown; error?: { message: string } }
  /** Something the user should hear about, sent as a push notification. */
  | HubNotify;

/**
 * A claude thread needs the user (a permission prompt, a question, a plan to
 * approve) or finished its turn. `threadId` is the thread or tab it happened
 * in; `parentId` is the tab's thread. Only names travel, never content.
 */
export interface HubNotify {
  t: "notify";
  threadId: string;
  parentId?: string;
  name: string;
  kind: NotifyKind;
  /** For kind "permission": the tool's name. */
  tool?: string;
}

/** signedOut: the device's Claude Code was refused for its credentials. */
export type NotifyKind = "permission" | "question" | "plan" | "done" | "error" | "signedOut";

/** A HubNotify as the hub passes it on to browsers, with the device it came from. */
export interface HubAlert extends Omit<HubNotify, "t"> {
  t: "alert";
  deviceId: string;
}

/** Whether the notify asks the user for something, rather than reporting the turn ended. */
export function notifyNeedsYou(kind: NotifyKind): boolean {
  return kind !== "done" && kind !== "error";
}

/** One line saying what happened, e.g. "Has a question for you". */
export function notifyText(n: Pick<HubNotify, "kind" | "tool">): string {
  switch (n.kind) {
    case "permission":
      return n.tool ? `Wants to use ${n.tool}` : "Needs your permission";
    case "question":
      return "Has a question for you";
    case "plan":
      return "Has a plan for you to review";
    case "done":
      return "Finished";
    case "error":
      return "Stopped with an error";
    case "signedOut":
      return "Claude Code needs you to sign in";
  }
}

/**
 * rpc: the daemon answers rpc requests (see RemoteMethods). claudeToken: it
 * takes the account's Claude token (agent.setToken), sent when it connects.
 * agents: it answers connected agents' requests (see AgentMethods) while
 * the device allows them. claudeInstructions: it takes the account's custom
 * instructions for Claude (agent.setInstructions), sent when it connects.
 * agentKeys (version 0.34.0 only): it took API keys for other agents
 * (agent.setKeys); it's now told to forget them.
 */
export type HubFeature = "rpc" | "claudeToken" | "pluginSettings" | "agents" | "claudeInstructions" | "agentKeys";

/** Sent by the hub to a daemon. `from` is a browser connection id. */
export type HubToDaemon =
  | { t: "signal"; from: string; sid: string; data: SignalData }
  /** The browser connection's session was signed out; close its peers. */
  | { t: "client.revoked"; connId: string }
  /**
   * A request from the Worker itself (see RemoteMethods), or with agent (the
   * client's name) from a connected agent (see AgentMethods); answered with
   * rpc.result.
   */
  | { t: "rpc"; id: string; method: string; params: unknown; agent?: string }
  | { t: "error"; code: HubErrorCode; message: string };

export type HubErrorCode = "device_offline" | "client_gone" | "daemon_too_old" | "bad_message" | "revoked";

/** Plain-text keepalive handled by the hub's auto-response (never wakes the DO). */
export const HUB_PING = "ping";
export const HUB_PONG = "pong";

// ---------------------------------------------------------------------------
// WebRTC data channels (browser <-> daemon)
// ---------------------------------------------------------------------------

export const CONTROL_CHANNEL = "control";
export const TERM_CHANNEL_PREFIX = "term:";
export const AGENT_CHANNEL_PREFIX = "agent:";
export const UPLOAD_CHANNEL_PREFIX = "upload:";
export const FILE_CHANNEL_PREFIX = "file:";
export const TCP_CHANNEL_PREFIX = "tcp:";
/** A process's output; the terminal channel's protocol. */
export const PROC_CHANNEL_PREFIX = "proc:";

export * from "./browser";
export * from "./desktop";

export interface DeviceInfo {
  hostname: string;
  home: string;
  os: string;
  arch: string;
  version: string;
  /** What the daemon supports beyond V1; absent on daemons older than this field. */
  features?: DeviceFeature[];
  /** The plugins running on the device (feature "plugins"); absent on older daemons. */
  plugins?: PluginInfo[];
}

/**
 * A plugin running on a device: what it is, what it uses of the device
 * (permissions), and what it serves. See PLUGINS.md.
 */
export interface PluginInfo {
  id: string;
  title: string;
  version?: string;
  /** The plugin API revision it's built for. */
  api: number;
  /** Compiled into the daemon (its web part ships with the app). */
  builtin?: boolean;
  requires?: string[];
  optional?: string[];
  permissions?: string[];
  contributes: PluginContributes;
  /** An external plugin with a web part the device builds (plugins.web). */
  web?: boolean;
  /** What the app draws its settings form from. */
  settings?: PluginSetting[];
  /** Its web part has a settings view too. */
  settingsPage?: boolean;
  /** What the app draws for it in its own places, from its methods' data. */
  ui?: PluginUI;
  /** An installed plugin's logo, a data: URL (SVG or PNG). */
  icon?: string;
}

/** An external plugin's plugin.json, as a registry lists it. */
export interface PluginManifest {
  id: string;
  title: string;
  version: string;
  api: number;
  description?: string;
  permissions?: string[];
  contributes: {
    rpc?: { method: string; remote?: boolean }[];
    tools?: { name: string; title?: string; description: string; ask?: boolean; readOnly?: boolean }[];
    kinds?: { kind: string; title: string; thread?: boolean }[];
    agents?: { kind: string; title: string }[];
  };
  settings?: PluginSetting[];
}

/** A registry plugin and how it stands on one device (plugins.catalog). */
export interface CatalogPlugin {
  manifest: PluginManifest;
  /** Its logo, a data: URL. */
  icon?: string;
  homepage?: string;
  /** The version installed on the device, if any. */
  installed?: string;
  enabled?: boolean;
  /** The registry has a newer version than the one installed from it. */
  update?: boolean;
  /** Why it can't be installed on the device. */
  problem?: string;
  /** Permissions only the device's CLI can grant: install it there. */
  localConsent?: string[];
}

/** plugins.catalog: the registry, as one device sees it. */
export interface PluginCatalog {
  registry: string;
  /** The device's platform, e.g. linux-amd64. */
  platform: string;
  plugins: CatalogPlugin[];
}

/** plugins.installed: an installed external plugin, running or not. */
export interface InstalledPlugin {
  id: string;
  title: string;
  version?: string;
  description?: string;
  permissions?: string[];
  enabled: boolean;
  running: boolean;
  error?: string;
}

export interface PluginSetting {
  key: string;
  type: "string" | "text" | "number" | "boolean" | "select" | "secret";
  title: string;
  description?: string;
  default?: unknown;
  options?: string[];
  /** device (the default): kept on the device. account: kept by the account, sent to every device. */
  scope?: "device" | "account";
}

/** A setting's value as the browser sees it: secrets only say whether they're set, and how they end. */
export interface PluginSettingView {
  value?: unknown;
  set: boolean;
  hint?: string;
}

/**
 * What a plugin shows in the app's own places. Sources name one of its
 * methods, which the app calls for data and again on "<id>.ui.changed",
 * "<id>.kv.changed" and threads.changed.
 */
export interface PluginUI {
  /** A sidebar section; the method answers PluginSidebar. */
  sidebar?: { method: string };
  /** Badges on thread rows; the method answers {threadId: PluginBadge}. */
  threadBadges?: { method: string };
  /** Buttons in a thread's header; the method gets {threadId} and answers PluginAction[]. */
  threadHeader?: { method: string };
  deviceMenu?: PluginAction[];
}

export interface PluginSidebar {
  title: string;
  rows: PluginSidebarRow[];
}

export interface PluginSidebarRow {
  label: string;
  detail?: string;
  badge?: PluginBadge;
  icon?: string;
  /** Opens this thread. */
  threadId?: string;
  action?: PluginAction;
}

export interface PluginBadge {
  text: string;
  tone?: "muted" | "live" | "warn";
}

/** Calls one of the plugin's methods (a thread header's also get threadId), opens one of its tab kinds, or a link. */
export interface PluginAction {
  label: string;
  icon?: string;
  call?: string;
  params?: unknown;
  openTab?: string;
  href?: string;
}

export interface PluginContributes {
  rpc?: string[];
  channels?: string[];
  sessions?: string[];
  kinds?: PluginKind[];
  tools?: string[];
}

export interface PluginKind {
  kind: string;
  /** Its name in menus (external plugins'). */
  title?: string;
  /** Threads can be of this kind; otherwise it's a tab kind only. */
  thread?: boolean;
  /** A thread has at most one tab of this kind. */
  single?: boolean;
  /** A view the app draws it with instead of a web part: "agent" is the agent view. */
  view?: "agent" | (string & {});
  /** Its logo, a data: URL, drawn in the text color. */
  icon?: string;
}

/**
 * claude: claude threads and the agent channel. update: device.checkUpdate and
 * device.update. worktrees: claude threads in their own git worktree, and
 * git.info. attachments: upload channels and attachments on send. history:
 * the agent attach limit and history paging. archive: threads.archive.
 * tabs: tabs.*, threads.workdir, fs.list and file channels. desktop:
 * desktop.info, desktop.start and desktop.stop (remote desktop). rewind: the
 * agent channel's rewind request. icons: projects.icon. clone: projects.clone,
 * clones.list and clones.changed. gitStatus: git.status, git.fetch, git.pull,
 * git.updateDefault and git.changed. claudeUpdate: agent.claudeVersion and
 * agent.updateClaude. mkdir: fs.mkdir. processes: processes.*,
 * processes.changed, proc channels and the processes tab. scratch: the
 * Scratch project (Project.isScratch) and its threads' own folders
 * (Thread.scratchDir), threads.promote, threads.continueIn,
 * threads.search, scratch.usage, threads.delete's removeScratch,
 * tabs.create's input and threads.create's prompt. claudeAuth:
 * agent.auth, agent.login, agent.loginCode, agent.loginCancel, claude.auth
 * and the signedOut turn kind. harnessAuth: agent.harnessAuth,
 * agent.harnessLogin, agent.harnessLoginCode and agent.harnessLoginCancel,
 * for other agents' sign-ins (changes come as claude.auth). harnessQueue: a
 * prompt sent while another agent works is passed on after the one before
 * it, in the same turn. done: Thread.doneAt, threads.done and the
 * agent's thread_done tool. agents: device.agents and device.setAgents
 * (connected agents' switch on the device) and the user event's via. pin:
 * Thread.pinnedAt and seenAt, threads.pin and threads.seen. search:
 * threads.search over an index of prompts, replies and tool calls, with
 * SearchHit's thread details, role and score, and its projectId and
 * includeArchived. autoUpdate: updating when idle (UpdateInfo.auto,
 * waiting, lastAuto; device.setAutoUpdate). goal: goal mode
 * (AgentState.goal, the agent request goal, /goal prompts and the agent's
 * goal_get and goal_update tools). sudo: agents' sudo asks the user
 * (AgentRequest kind sudo, answered with respond's password).
 */
export type DeviceFeature =
  | "plugins"
  | "claude"
  | "update"
  | "worktrees"
  | "attachments"
  | "history"
  | "archive"
  | "tabs"
  | "desktop"
  | "rewind"
  | "icons"
  | "clone"
  | "gitStatus"
  | "claudeUpdate"
  | "mkdir"
  | "processes"
  | "scratch"
  | "claudeAuth"
  | "done"
  | "claudeToken"
  | "agents"
  | "pin"
  | "search"
  | "autoUpdate"
  | "iceRestart"
  | "goal"
  | "harnessAuth"
  | "harnessQueue"
  | "sudo";

/**
 * What desktop.start captures: a monitor by name, or a window by id
 * (Hyprland's stableId). class and title find a desktop tab's window again
 * after its app restarted. Empty: the focused monitor. desktop "claude" is
 * Claude's own desktop, beside the user's; unset is the user's.
 */
export interface DesktopSource {
  desktop?: "claude";
  output?: string;
  window?: string;
  class?: string;
  title?: string;
}

/** desktop.info: whether remote desktop can be used on the device right now. */
export interface DesktopInfo {
  /** The device owner turned it on (`everywhere desktop enable`, run on the device). */
  enabled: boolean;
  /** The worker is installed and a Hyprland session is running; `reason` says why not. */
  available: boolean;
  reason?: string;
  /** Who is connected, if anyone. */
  viewer?: string;
}

export interface UpdateInfo {
  current: string;
  latest: string;
  available: boolean;
  /** Why this daemon can't update itself (e.g. a dev build). */
  reason?: string;
  /** autoUpdate: the daemon updates itself when idle. */
  auto?: boolean;
  /** autoUpdate: while an update is available and auto is on, what it's waiting for. */
  waiting?: string[];
  /** autoUpdate: the last update the daemon made by itself. */
  lastAuto?: { from: string; to: string; at: number };
}

/** agent.claudeVersion: the device's Claude Code and the newest release. */
export interface ClaudeVersion {
  current: string;
  latest: string;
  available: boolean;
  /** The claude executable. */
  path: string;
  /** agent.updateClaude runs `command`, the update of the installer that owns this install. */
  canUpdate: boolean;
  command?: string;
}

/** agent.auth: whether the device's Claude Code is signed in. */
export interface ClaudeAuth {
  signedIn: boolean;
  /** claude.ai, console, an API key's source, or none. */
  method: string;
  email?: string;
  org?: string;
  subscription?: string;
  /**
   * What claude said when a request was refused for its credentials, until a
   * sign-in or a turn that works. signedIn is false while it's set.
   */
  problem?: string;
  /** An agent.login is waiting for its code. */
  signingIn?: boolean;
  /** claudeToken: claude uses the account's Claude token (Settings), not its own sign-in. */
  token?: boolean;
}

/** agent.harnessAuth: whether another agent is signed in on the device. */
export interface HarnessAuth {
  kind: string;
  title: string;
  /** Its CLI is on the device; the rest is only known if so. */
  installed: boolean;
  /** It could say; signedIn means something only then. */
  known: boolean;
  signedIn: boolean;
  /** agent.harnessLogin can sign it in. */
  canSignIn: boolean;
  /** An agent.harnessLogin is waiting for its code. */
  signingIn?: boolean;
  /** Why it couldn't be asked, if it couldn't. */
  problem?: string;
}

export interface Project {
  id: string;
  name: string;
  path: string;
  isHome: boolean;
  /**
   * scratch: Everywhere's own project for work outside any project, in its
   * data directory. Each of its threads works in a folder of its own.
   */
  isScratch?: boolean;
  createdAt: number;
}

/** A clone into a new project (projects.clone). */
export interface CloneStatus {
  projectId: string;
  /** Without credentials. */
  url: string;
  path: string;
  phase: "running" | "done" | "failed";
  stage: "connecting" | "counting" | "receiving" | "resolving" | "checkout";
  /** Of the stage; -1 if unknown. */
  percent: number;
  /** e.g. "12.30 MiB | 5.00 MiB/s" */
  detail?: string;
  error?: string;
  startedAt: number;
  endedAt?: number;
}

/** An image file from a project, for a data: URL. */
export interface ProjectIcon {
  mime: string;
  /** The file, base64. */
  data: string;
  /** Changes when the file does. */
  rev: string;
}

/** A thread kind: the built-ins, or a plugin's (contributes.kinds with thread). */
export type ThreadKind = "terminal" | "claude" | (string & {});

/**
 * A claude thread's status:
 * - stopped: no claude process; the next message resumes the conversation
 * - starting: launching claude
 * - idle: claude is running, no turn in progress
 * - working: a turn is in progress
 * - waiting: a turn is blocked on the user (a permission prompt or question)
 * - error: claude failed to start or crashed; see AgentState.error
 */
export type AgentStatus = "stopped" | "starting" | "idle" | "working" | "waiting" | "error";

export interface Thread {
  id: string;
  projectId: string;
  kind: ThreadKind;
  name: string;
  createdAt: number;
  lastOpenedAt: number | null;
  /** A live shell (terminal) or claude process (claude). */
  running: boolean;
  /** Set for claude threads; see AgentState.status. */
  agentStatus?: AgentStatus;
  /** The status of an agent thread's goal, while its session is loaded (goal feature). */
  goal?: AgentGoalStatus;
  /** The git worktree a claude thread runs in, once created. */
  worktree?: string;
  /** archive: set while archived (hidden, its shell or claude stopped). */
  archivedAt?: number;
  /** processes: how many of its processes are running. */
  processes?: number;
  /** scratch: a Scratch thread's own folder, where it works; kept until deleted. */
  scratchDir?: string;
  /** done: when its agent said the work was done (thread_done), until someone works in it again. */
  doneAt?: number;
  /** pin: set while pinned: always listed, never tucked away as idle or done. */
  pinnedAt?: number;
  /** pin: when it was last opened, on any device. */
  seenAt?: number;
}

/** scratch.usage: what the Scratch folders hold, in all and per thread folder (by path). */
export interface ScratchUsage {
  root: string;
  files: number;
  bytes: number;
  folders: Record<string, { files: number; bytes: number }>;
  /** Too many files to count them all. */
  truncated?: boolean;
}

/** The tab kinds built-in plugins provide. */
export type BuiltinTabKind = ThreadKind | "browser" | "files" | "desktop" | "processes";

/** What a tab shows: a kind some plugin provides (see PluginInfo.contributes.kinds). */
export type TabKind = BuiltinTabKind | (string & {});

/**
 * A tab opened inside a thread. Terminal and claude tabs are threads of
 * their own, run where their thread runs (its worktree, if it has one).
 */
export interface Tab extends Omit<Thread, "kind" | "archivedAt"> {
  kind: TabKind;
  /** The thread the tab belongs to. */
  parentId: string;
  /** The tab's UI state, as its view saved it (tabs.setState). */
  tabState?: string;
}

/**
 * A command a thread runs in the background (a dev server, build, test run),
 * or a tracker: no command, progress the model reports itself.
 * - running, or for a tracker open
 * - exited: ended by itself (see exitCode)
 * - stopped: by the user, the model or the daemon
 * - failed: didn't start
 * - lost: the daemon went away while it ran
 * - done: a tracker marked done
 */
export type ProcessStatus = "running" | "exited" | "stopped" | "failed" | "lost" | "done";

export interface Process {
  id: string;
  threadId: string;
  name: string;
  /** Absent for a tracker. */
  command?: string;
  cwd?: string;
  status: ProcessStatus;
  exitCode?: number;
  /** The model asked to be told when it ends. */
  notify?: boolean;
  startedAt: number;
  endedAt?: number;
  checkpoints: ProcessCheckpoint[];
  stats: ProcessStat[];
  /** The phase it last reported. */
  statusText?: string;
  /** The terminal progress (OSC 9;4) it last reported. */
  progress?: ProcessProgress;
  /** Its web UI link the model chose, or else local URLs seen in its output. */
  urls?: string[];
  lastLine?: string;
  logPath?: string;
  /** Charts and tables the model asked to show. */
  widgets?: ProcessWidget[];
  /** Its dashboard: .everywhere/dashboards/<name> in the thread's directory. */
  dashboard?: string;
  /** What it reports as in its project's telemetry: a run of an experiment. */
  experiment?: string;
  run?: string;
  /** Its dashboard's own state (processes.setState), kept in the project. */
  dashboardState?: Record<string, unknown>;
  /** The directory its project's .everywhere is in. */
  home?: string;
}

/*
 * Telemetry: what processes report (POST $EVERYWHERE_TELEMETRY/log, /event,
 * /attach, OTLP), kept in their project's .everywhere/telemetry.db by run
 * and experiment, and queried by charts for just what they draw.
 */

export interface TelemetryRun {
  experiment: string;
  run: string;
  /** The process that ran it. */
  process?: string;
  startedAt: number;
  endedAt?: number;
  /** running, exited, exited 3, stopped, failed, done… */
  status: string;
}

export interface TelemetryMetric {
  name: string;
  /** Each label's values, e.g. run: ["train#1", "train#2"]. */
  labels: Record<string, string[]>;
  /** Some points have a step: draw it over steps. */
  steps: boolean;
}

export interface TelemetryCatalog {
  runs: TelemetryRun[];
  metrics: TelemetryMetric[];
}

export interface TelemetryQuery {
  metric: string;
  /** By label; a list matches any of its values. */
  where?: Record<string, string[]>;
  /** A series per value of these labels (default ["run"]). */
  groupBy?: string[];
  /** step, or time: seconds since the run started. Default: step if it has steps. */
  x?: "step" | "time";
  from?: number;
  to?: number;
  /** About how many points a series comes back as (the chart's width): default 400, at most 2000. */
  points?: number;
}

export interface TelemetrySeries {
  labels: Record<string, string>;
  /** [x, mean of the bucket]. */
  points: [number, number][];
  min: number[];
  max: number[];
}

export interface TelemetryResult {
  x: "step" | "time";
  series: TelemetrySeries[];
}

export interface TelemetryEvent {
  id: number;
  experiment: string;
  run: string;
  ts: number;
  kind: string;
  data: unknown;
}

/** An "attachment" event's data: a file a run uploaded (POST /attach). */
export interface TelemetryAttachment {
  /** Relative to the project. */
  path: string;
  name: string;
  type: string;
  size: number;
  step?: number;
  caption?: string;
}

/** Where a telemetry call looks: a process's project, or a thread's. */
export type TelemetryScope = { processId: string } | { threadId: string };

/** A process's dashboard, bundled; unchanged when the caller has this version. */
export interface DashboardBuild {
  version: string;
  unchanged?: boolean;
  js?: string;
  css?: string;
  errors?: string[];
}

/** A file a dashboard may read, to fetch with readFile. */
export interface DashboardFile {
  path: string;
  size: number;
  modTime: number;
  type: string;
}

export interface ProcessCheckpoint {
  label: string;
  /** Regex matched against output lines. */
  pattern?: string;
  notify?: boolean;
  /** Unix ms. */
  reachedAt?: number;
  /** How long after starting the previous run reached it, in ms. */
  prevMs?: number;
}

/** A number a process reports; a counter (with a bar) when it has a total. */
export interface ProcessStat {
  key: string;
  label?: string;
  unit?: string;
  value: number;
  total?: number;
  /** Per second. */
  rate?: number;
  /** Seconds left. */
  eta?: number;
  /** One sample a second, oldest first. */
  history?: number[];
  notifyWhen?: string;
  /** The telemetry metric that feeds it, if not its key. */
  metric?: string;
  /** The labels of the metric's points that feed it. */
  labels?: Record<string, string>;
}

/**
 * A chart or table on a process, fed by ::ew lines, process_report or its
 * stats. The fields used depend on kind.
 */
export interface ProcessWidget {
  id: string;
  kind: "line" | "bar" | "gauge" | "table";
  title?: string;
  unit?: string;
  /** The stats it shows: a line's series, a bar's categories. */
  stats?: string[];
  /** A gauge's stat. */
  stat?: string;
  /** line: what x is; without it, x is seconds since the start. */
  xLabel?: string;
  series?: ProcessSeries[];
  bars?: { label: string; value: number }[];
  /** gauge: below warn is fine, unless critical < warn (then low is bad). */
  value?: number;
  min?: number;
  max?: number;
  warn?: number;
  critical?: number;
  columns?: string[];
  rows?: (string | number | boolean)[][];
}

export interface ProcessSeries {
  key: string;
  label?: string;
  /** [x, y], oldest first. */
  points: [number, number][];
}

export interface ProcessProgress {
  state: "normal" | "error" | "indeterminate" | "paused";
  percent: number;
}

/** Where a thread works (threads.workdir). */
export interface Workdir {
  path: string;
  /** path is a git worktree (the thread's, or the one of the thread it's a tab of). */
  worktree: boolean;
}

export interface FsEntry {
  name: string;
  dir: boolean;
  size: number;
  /** Unix ms. */
  modTime: number;
}

export interface FsListing {
  path: string;
  parent: string | null;
  /** Directories first, then files, by name. */
  entries: FsEntry[];
}

export interface DirListing {
  path: string;
  parent: string | null;
  dirs: string[];
}

export interface CandidateInfo {
  type: string; // host | srflx | prflx | relay
  protocol: string; // udp | tcp
  address: string;
  port: number;
}

/** The daemon's view of one browser's peer connection, for the debug panel. */
export interface PeerDebug {
  sid: string;
  connectionState: string;
  iceConnectionState: string;
  selectedPair: { local: CandidateInfo; remote: CandidateInfo } | null;
  localCandidates: CandidateInfo[];
  remoteCandidates: CandidateInfo[];
  /** Network interfaces the daemon gathers candidates on, e.g. tailscale0 100.101.102.103. */
  interfaces: { name: string; addresses: string[] }[];
  openTerminals: number;
  connectedForMs: number;
}

/** Control-channel RPC methods: name -> [params, result]. */
export interface RpcMethods {
  "device.info": [Record<string, never>, DeviceInfo];
  /** force: skip the daemon's short-lived cache of the latest release. */
  "device.checkUpdate": [{ force?: boolean }, UpdateInfo];
  /** Installs the latest release, answers, then restarts into it (the connection drops). */
  "device.update": [Record<string, never>, { version: string }];
  /** autoUpdate: turns updating when idle on or off (not from the hub). */
  "device.setAutoUpdate": [{ enabled: boolean }, UpdateInfo];
  /** agents: whether connected agents can reach this device. */
  "device.agents": [Record<string, never>, AgentsInfo];
  /** agents: turns that on or off; only from a browser, never over the hub. */
  "device.setAgents": [{ enabled: boolean }, AgentsInfo];
  "projects.list": [Record<string, never>, Project[]];
  "projects.create": [{ path: string; name?: string }, Project];
  "projects.rename": [{ id: string; name: string }, Project];
  "projects.delete": [{ id: string }, Record<string, never>];
  /**
   * Creates a project at path (missing or an empty folder) and clones url
   * into it in the background, with the device's own git credentials;
   * clones.list follows it. The Worker relays GitHub clones with a token.
   */
  "projects.clone": [{ url: string; path: string; name?: string }, Project];
  /** Clones running, just finished, or failed (until their project is deleted). */
  "clones.list": [Record<string, never>, CloneStatus[]];
  /** The project's favicon or logo, found in its files; null if it has none. */
  "projects.icon": [{ id: string }, { icon: ProjectIcon | null }];
  "threads.list": [{ projectId?: string }, Thread[]];
  /**
   * permissionMode: a claude thread's starting mode (older daemons ignore it;
   * Scratch threads start in auto without one). prompt (scratch): a claude
   * thread's first prompt, sent right away.
   */
  "threads.create": [
    { projectId: string; name?: string; kind?: ThreadKind; permissionMode?: PermissionMode; prompt?: string },
    Thread,
  ];
  "threads.rename": [{ id: string; name: string }, Thread];
  /** archive: archiving stops the thread's shell or claude; history and worktree stay. */
  "threads.archive": [{ id: string; archived: boolean }, Thread];
  /** done: mark a thread done (put away in the sidebar), or reopen it. */
  "threads.done": [{ id: string; done: boolean }, Thread];
  /** pin: pins a thread (for a tab, its thread), or unpins it. */
  "threads.pin": [{ id: string; pinned: boolean }, Thread];
  /** pin: records the thread (for a tab, its thread) being opened, for idle threads on every device. */
  "threads.seen": [{ id: string }, Record<string, never>];
  /**
   * keepWorktree: leave a claude thread's worktree on disk (its branch is always kept).
   * removeScratch (scratch): also delete a Scratch thread's folder, which otherwise stays.
   */
  "threads.delete": [{ id: string; keepWorktree?: boolean; removeScratch?: boolean }, Record<string, never>];
  "threads.workdir": [{ id: string }, Workdir];
  /** scratch: threads whose name, or one of whose claude prompts or replies, contains every word of query, newest match first. */
  /**
   * Threads whose name, prompts, replies or tool calls contain every term
   * (a word or "quoted phrase", as a substring), best first. With feature
   * search: projectId narrows it; includeArchived (default true).
   */
  "threads.search": [{ query: string; limit?: number; projectId?: string; includeArchived?: boolean }, SearchHit[]];
  /**
   * scratch: makes a Scratch thread's folder a project (named name, else the
   * thread's name) and moves the thread there, still working in the same folder.
   */
  "threads.promote": [{ id: string; name?: string }, Project];
  /**
   * scratch: starts a claude thread in another project that carries on from
   * a claude thread, with its conversation so far as the first prompt.
   */
  "threads.continueIn": [{ id: string; projectId: string; permissionMode?: PermissionMode }, Thread];
  /** scratch: how much the Scratch folders hold. */
  "scratch.usage": [Record<string, never>, ScratchUsage];
  /** processes: a thread's (or its tab's thread's) processes, newest first. */
  "processes.list": [{ threadId: string }, Process[]];
  /** Starts a command for the thread; one that fails to start comes back failed. */
  "processes.start": [{ threadId: string; name: string; command: string; cwd?: string }, Process];
  "processes.stop": [{ id: string }, Record<string, never>];
  /** Starts it again the way it was last started. */
  "processes.restart": [{ id: string }, Process];
  /** Stops it if it's running and forgets it, with its log. */
  "processes.remove": [{ id: string }, Record<string, never>];
  /** Builds its dashboard; pass the version you have to get unchanged back. */
  "processes.dashboard": [{ id: string; version?: string }, DashboardBuild];
  /** Its output as plain lines. */
  "processes.output": [{ id: string; tail?: number; grep?: string }, string[]];
  /** Checks a file its dashboard asked for (relative to its directory, inside the thread's). */
  "processes.file": [{ id: string; path: string }, DashboardFile];
  /** An error its dashboard hit, for the model. */
  "processes.dashboardError": [{ id: string; message: string }, Record<string, never>];
  /** Sets a key of its dashboard's state; null removes it. Viewers hear processes.changed. */
  "processes.setState": [{ id: string; key: string; value: unknown }, Record<string, never>];
  /** An experiment's (or the project's) runs and metrics. */
  "telemetry.catalog": [TelemetryScope & { experiment?: string }, TelemetryCatalog];
  /** A metric, bucketed to about query.points points per series. */
  "telemetry.query": [TelemetryScope & { query: TelemetryQuery }, TelemetryResult];
  /** An experiment's events, newest first: of some runs and a kind, before an id. */
  "telemetry.events": [
    TelemetryScope & { experiment: string; runs?: string[]; kind?: string; before?: number; limit?: number },
    TelemetryEvent[],
  ];
  /** Forgets a run's data. */
  "telemetry.deleteRun": [TelemetryScope & { experiment: string; run: string }, Record<string, never>];
  "tabs.list": [{ threadId: string }, Tab[]];
  /** input (scratch): typed into a new terminal tab's shell without running it. */
  "tabs.create": [
    { threadId: string; kind: TabKind; name?: string; permissionMode?: PermissionMode; input?: string },
    Tab,
  ];
  /** Deletes the tab, stopping its shell or claude. Rename one with threads.rename. */
  "tabs.close": [{ id: string }, Record<string, never>];
  "tabs.setState": [{ id: string; state: string }, Record<string, never>];
  "fs.listDirs": [{ path: string }, DirListing];
  "fs.list": [{ path: string }, FsListing];
  /** Creates the folder name in the directory path, and lists the new folder. */
  "fs.mkdir": [{ path: string; name: string }, DirListing];
  "git.info": [{ projectId: string }, GitInfo];
  /**
   * Where a thread's checkout (its worktree, if any) or a project's stands.
   * Reading it keeps origin fetched in the background, about once a minute;
   * git.changed says when to read it again.
   */
  "git.status": [{ threadId?: string; projectId?: string }, GitStatus];
  "git.fetch": [{ threadId?: string; projectId?: string }, GitStatus];
  /** Fast-forwards the current branch to its upstream. */
  "git.pull": [{ threadId?: string; projectId?: string }, GitStatus];
  /** Fast-forwards the local default branch (e.g. main) to origin's. */
  "git.updateDefault": [{ threadId?: string; projectId?: string }, GitStatus];
  /** Claude Code's models and account, before any thread has started. */
  "agent.info": [Record<string, never>, AgentInfo];
  /** force: skip the daemon's hour-long cache of the newest release. */
  "agent.claudeVersion": [{ force?: boolean }, ClaudeVersion];
  /**
   * Runs the update of the installer that owns claude (see ClaudeVersion).
   * Open threads move to the new version when they're next idle.
   */
  "agent.updateClaude": [Record<string, never>, { version: string }];
  "agent.auth": [Record<string, never>, ClaudeAuth];
  /**
   * Starts signing Claude Code in (console: an Anthropic Console account
   * rather than a Claude subscription). url is the sign-in page, which can be
   * opened anywhere and ends on a code for agent.loginCode; none means claude
   * signed in without one. Replaces a sign-in already waiting.
   */
  "agent.login": [{ console?: boolean }, { url?: string }];
  /**
   * claudeToken: the account's Claude token (made with `claude setup-token`),
   * which the daemon gives every claude it starts as CLAUDE_CODE_OAUTH_TOKEN;
   * "" for none. The hub sends it; Settings is where it's set.
   */
  "agent.setToken": [{ token: string }, Record<string, never>];
  /** Finishes the waiting sign-in with the code from its page. Open threads switch over when next idle. */
  "agent.loginCode": [{ code: string }, ClaudeAuth];
  "agent.loginCancel": [Record<string, never>, Record<string, never>];
  /** harnessAuth: whether another agent (by its threads' kind) is signed in on the device. */
  "agent.harnessAuth": [{ kind: string }, HarnessAuth];
  /** Starts signing it in: a page to open anywhere, which ends on a code for agent.harnessLoginCode. */
  "agent.harnessLogin": [{ kind: string }, { url?: string }];
  /** The code from that page; the answer says whether it's signed in now. */
  "agent.harnessLoginCode": [{ kind: string; code: string }, HarnessAuth];
  "agent.harnessLoginCancel": [{ kind: string }, Record<string, never>];
  "debug.peer": [Record<string, never>, PeerDebug];
  /** The daemon's newest log lines, oldest first (lines: how many; all it keeps, 2000, by default). Older daemons don't have it. */
  "debug.logs": [{ lines?: number }, string[]];
  "desktop.info": [Record<string, never>, DesktopInfo];
  /**
   * Starts a remote desktop session on its own PeerConnection: sdp is its
   * offer (one recvonly video transceiver, data channels "input" and
   * "control"); the result carries the answer. A new session takes over from
   * the current one. mode: sharp | smooth | low; viewer names this browser;
   * source picks what to capture; tabId is the desktop tab showing it, so
   * closing the tab ends it.
   */
  "desktop.start": [
    { sdp: string; mode: string; viewer: string; source?: DesktopSource; tabId?: string },
    { id: string; sdp: string },
  ];
  /**
   * Trickle ICE: the browser's candidates go to the daemon with this; the
   * daemon's arrive as desktop.candidate events, possibly before
   * desktop.start answers.
   */
  "desktop.candidate": [{ id: string; candidate: IceCandidate }, Record<string, never>];
  "desktop.stop": [{ id: string }, Record<string, never>];
  /**
   * Opens a session of a kind a plugin serves (e.g. "desktop"): a
   * PeerConnection of its own, for media. sdp is the browser's offer; params
   * are the plugin's. The daemon's candidates arrive as rtc.candidate events;
   * rtc.closed says it ended on the device's side. Feature "plugins".
   */
  "rtc.open": [{ kind: string; sdp: string; params?: unknown }, { id: string; sdp: string }];
  "rtc.candidate": [{ id: string; candidate: IceCandidate }, Record<string, never>];
  "rtc.close": [{ id: string }, Record<string, never>];
}
export type RpcMethod = keyof RpcMethods;

/**
 * What the hub's rpc requests can call on a daemon: only what the Worker
 * itself needs (account secrets it keeps, and cloning with the GitHub token).
 */
export interface RemoteMethods {
  /** projects.clone, with a token answering git's HTTPS credential prompt. */
  "projects.clone": [{ url: string; path: string; name?: string; token?: string }, Project];
  "agent.setToken": RpcMethods["agent.setToken"];
  /** The account's custom instructions, added to every Claude thread's system prompt ("" for none). */
  "agent.setInstructions": [{ instructions: string }, Record<string, never>];
  /** Version 0.34.0's API keys for other agents, by kind: now only ever none, to forget them. */
  "agent.setKeys": [{ keys: Record<string, never> }, Record<string, never>];
  /** A plugin's account settings, whole (sealed in the hub, sent to each device that takes them). */
  "plugins.setAccountSettings": [{ id: string; values: Record<string, unknown> }, Record<string, never>];
  /** Whether the device lets connected agents in (so the Worker can say why not). */
  "device.agents": RpcMethods["device.agents"];
}
export type RemoteMethod = keyof RemoteMethods;

/** device.agents: whether a device lets connected agents in. */
export interface AgentsInfo {
  enabled: boolean;
}

/**
 * What a connected agent (an MCP client the account authorized) can call on
 * a daemon, relayed by the Worker as rpc with agent set. The daemon answers
 * only while the device allows connected agents (device.agents), and only
 * these: nothing that runs commands, reads files outside a thread's own
 * attachments, types into terminals or answers permission prompts.
 * threads.create takes only agent kinds, never bypassPermissions.
 */
export interface AgentMethods {
  "projects.list": RpcMethods["projects.list"];
  "projects.create": RpcMethods["projects.create"];
  "threads.list": RpcMethods["threads.list"];
  "threads.get": [{ threadId: string }, Thread];
  "threads.create": RpcMethods["threads.create"];
  "threads.rename": RpcMethods["threads.rename"];
  "threads.archive": RpcMethods["threads.archive"];
  "threads.search": RpcMethods["threads.search"];
  "fs.listDirs": RpcMethods["fs.listDirs"];
  /**
   * An agent thread's state and the newest limit (default 200, at most 1000)
   * events after afterSeq and before beforeSeq. waitMs: first wait up to that
   * long (at most 50s) for a turn in progress to finish or stop on a prompt.
   */
  "agent.read": [{ threadId: string; afterSeq?: number; beforeSeq?: number; limit?: number; waitMs?: number }, AgentRead];
  /** A prompt, with files (base64, 8 MB each, 16 MB in all), marked as the agent's (via). */
  "agent.send": [{ threadId: string; text: string; files?: AgentFile[] }, Record<string, never>];
  "agent.interrupt": [{ threadId: string }, Record<string, never>];
  /** Settings, as the agent channel's set* requests; never mode bypassPermissions. */
  "agent.configure": [
    {
      threadId: string;
      model?: string;
      mode?: PermissionMode;
      effort?: string;
      thinking?: boolean;
      workspace?: "local" | "worktree";
      baseBranch?: string;
    },
    AgentState,
  ];
  /** One of the thread's files (an upload or one an agent shared), base64; up to 8 MB. */
  "agent.file": [{ threadId: string; id: string }, { attachment: AgentAttachment; data: string }];
}
export type AgentMethod = keyof AgentMethods;

export interface AgentRead {
  thread: Thread;
  /** Without models and commands. */
  state: AgentState;
  /** Oldest first. */
  events: { seq: number; at: number; event: AgentEvent }[];
  /** There are older events before these. */
  more: boolean;
  /** The newest event's seq (afterSeq if none). */
  lastSeq: number;
}

/** A file a connected agent sends with a prompt. */
export interface AgentFile {
  name: string;
  mediaType: string;
  /** base64 */
  data: string;
}

export interface SearchHit {
  threadId: string;
  /** Around the best matching message; absent when only the name matched. */
  snippet?: string;
  /** When it last matched, or was last active. */
  at: number;
  // The rest with feature search.
  name?: string;
  kind?: ThreadKind;
  projectId?: string;
  projectName?: string;
  scratch?: boolean;
  archivedAt?: number;
  doneAt?: number;
  pinnedAt?: number;
  /** What the snippet is from; "name" when only the name matched. */
  role?: "user" | "assistant" | "tool" | "name";
  /** The tab the snippet's message is in, when not the thread itself. */
  tabId?: string;
  /** That message's place in its log. */
  seq?: number;
  /** How many of its messages matched. */
  matches?: number;
  /** Higher is better, about 0 to 1; comparable across devices. */
  score?: number;
}

export interface RpcRequest<M extends RpcMethod = RpcMethod> {
  id: number;
  method: M;
  params: RpcMethods[M][0];
}

export type RpcResponse =
  | { id: number; result: unknown }
  | { id: number; error: { message: string } };

/**
 * A piece of a control message too big for one data channel message; join
 * data from index 0 to count-1 and read the result as the message.
 */
export interface ControlChunk {
  chunk: number;
  index: number;
  count: number;
  data: string;
}

export type RpcEvent =
  | { event: "projects.changed" }
  | { event: "clones.changed" }
  | { event: "git.changed" }
  | { event: "threads.changed" }
  /** Plugins started or stopped on the device: device.info changed. */
  | { event: "plugins.changed" }
  /** The device's Claude Code was signed out or in, or a sign-in started or ended. */
  | { event: "claude.auth" }
  /** A thread's processes started, stopped or made progress (at most 4 a second). */
  | { event: "processes.changed"; threadId: string }
  /** A project's telemetry got new data: by experiment, the metrics that did. */
  | { event: "telemetry.changed"; home: string; experiments: Record<string, string[]> }
  /** One of a desktop session's ICE candidates (trickle ICE); see desktop.start. */
  | { event: "desktop.candidate"; id: string; candidate: IceCandidate }
  /** One of a plugin session's ICE candidates; see rtc.open. */
  | { event: "rtc.candidate"; id: string; candidate: IceCandidate }
  /** A plugin session ended on the device's side (taken over, or the plugin stopped). */
  | { event: "rtc.closed"; id: string; reason?: string };

/**
 * File channel `file:<id>`, one per read. The client sends `read`; the daemon
 * answers `start`, the file as binary chunks, then `end`, or `error` at any
 * point. Files over 25 MB are refused.
 */
export type FileClientMsg = { t: "read"; path: string };

export type FileDaemonMsg =
  | { t: "start"; path: string; size: number; modTime: number }
  | { t: "end" }
  | { t: "error"; message: string };

/**
 * TCP channel `tcp:<id>` (the tunnel plugin): a connection to one of the
 * device's own ports. The client sends `dial`; the daemon answers `open`,
 * then the connection's bytes go both ways as binary messages, until `end`
 * (the port closed it) or `error`. Only loopback hosts are allowed.
 */
export type TcpClientMsg = { t: "dial"; host: string; port: number };

export type TcpDaemonMsg = { t: "open" } | { t: "end" } | { t: "error"; message: string };

/**
 * Terminal channel `term:<threadId>`. Binary messages are raw PTY bytes in
 * both directions; string messages are JSON control frames below. The client
 * must send `attach` first; the daemon spawns the shell if it isn't running,
 * replays scrollback, then reports writer status.
 */
export type TermClientMsg =
  | { t: "attach"; cols: number; rows: number }
  | { t: "resize"; cols: number; rows: number }
  | { t: "takeover"; cols: number; rows: number };

export type TermDaemonMsg =
  | { t: "writer"; you: boolean }
  | { t: "exited"; code: number }
  | { t: "error"; message: string };

/**
 * Agent channel `agent:<threadId>` for claude threads: JSON text frames both
 * ways. The client sends `attach` first; the daemon replays persisted events
 * after `afterSeq`, sends `synced`, then the live state and every change.
 */
export type AgentClientMsg =
  /** limit (history): replay only the newest this many; the default is the most the daemon sends. */
  | { t: "attach"; afterSeq?: number; limit?: number }
  /** history: the page of events before beforeSeq, answered with a history frame. */
  | { t: "history"; beforeSeq: number; limit?: number }
  /** attachments: ids of finished uploads. */
  | { t: "send"; text: string; attachments?: string[] }
  | { t: "interrupt" }
  /** Stops the agent's process (ending a turn in progress) and starts it again on the same conversation. */
  | { t: "restart" }
  | {
      t: "respond";
      requestId: string;
      decision: "allow" | "allowSession" | "deny";
      /** deny: feedback for claude. */
      message?: string;
      /** question requests: question text -> chosen answer. */
      answers?: Record<string, string>;
      /** With allow, for a request that needs it (sudo's password): goes to the plugin that asked only, never logged. */
      secret?: string;
    }
  /** Claude's permission modes, or another agent's own (AgentState.modes). */
  | { t: "setMode"; mode: PermissionMode | (string & {}) }
  /** "" means claude's default model. */
  | { t: "setModel"; model: string }
  /** Before the first prompt only. baseBranch "" means the current branch. */
  | { t: "setWorkspace"; workspace: "local" | "worktree"; baseBranch?: string }
  /** "" means the model's default effort. */
  | { t: "setEffort"; effort: EffortLevel | "" }
  | { t: "setThinking"; thinking: boolean }
  /**
   * Rolls the conversation back to before the prompt with event id `id`,
   * forking claude's session there. files: also undo claude's file edits since
   * (only edits made through its edit tools, not by shell commands).
   */
  | { t: "rewind"; id: string; files?: boolean }
  /**
   * Goal mode: set gives the thread an objective (text) the daemon keeps it
   * working toward, turn after turn, for up to maxTurns turns.
   */
  | { t: "goal"; action: "set"; text: string; maxTurns?: number }
  | { t: "goal"; action: "pause" | "resume" | "clear" }
  /** Cancels the wake the agent scheduled (state.wake). */
  | { t: "cancelWake" };

export type EffortLevel = "low" | "medium" | "high" | "xhigh" | "max";

export type AgentDaemonMsg =
  | { t: "event"; seq: number; at: number; event: AgentEvent }
  /** truncated: there are older events than the ones replayed. */
  | { t: "synced"; truncated: boolean }
  /** Answers history: events oldest first; more when there are older ones still. */
  | { t: "history"; events: { seq: number; at: number; event: AgentEvent }[]; more: boolean }
  | { t: "state"; state: AgentState }
  /** Appends to state.streaming[key]; not persisted. */
  | { t: "delta"; key: string; kind: "text" | "thinking"; text: string }
  | { t: "error"; message: string };

export type PermissionMode = "default" | "acceptEdits" | "plan" | "auto" | "bypassPermissions";

export interface AgentState {
  status: AgentStatus;
  error?: string;
  sessionId?: string;
  /** Configured model; "" means claude's default. */
  model: string;
  /** The model the running session actually uses. */
  activeModel?: string;
  permissionMode: PermissionMode;
  pending: AgentRequest[];
  streaming: AgentStreaming[];
  models: AgentModel[];
  account?: { email?: string; subscriptionType?: string };
  /** Claude's latest rate_limit_info, passed through. */
  rateLimit?: unknown;
  workspace: AgentWorkspace;
  /** How full the context window is, when known. */
  context?: AgentContext;
  /** Configured effort; "" means the model's default. Absent on older daemons. */
  effort?: EffortLevel | "";
  /** Whether extended thinking is on. Absent on older daemons. */
  thinking?: boolean;
  /** Slash commands a prompt can start with. Absent on older daemons. */
  commands?: AgentCommand[];
  /** Claude's guess at the next prompt, until one is sent. */
  suggestion?: string;
  /** The plan's usage windows, when known. */
  limits?: AgentLimit[];
  /** Claude is summarizing the conversation to free context. */
  compacting?: boolean;
  /** The turn in progress is only a /recap (the thread shows idle elsewhere). */
  recapping?: boolean;
  /** The Claude Code version the thread's claude runs, or would start with. */
  claudeVersion?: string;
  /** Another agent's own modes (OpenCode's build and plan); permissionMode is one of them. */
  modes?: AgentMode[];
  /** Set when the thread runs another agent than Claude; the view shows only what it supports. */
  harness?: AgentHarness;
  /** The thread's goal, if it has one (goal mode). Absent on older daemons. */
  goal?: AgentGoal;
  /** When the agent asked to be woken (thread_wake), if it did. */
  wake?: AgentWake;
}

/** A wake the thread's agent scheduled: at `at` (unix ms) a turn starts with its reason. */
export interface AgentWake {
  at: number;
  reason: string;
}

/**
 * active: the daemon starts another turn whenever one ends. waiting: the
 * agent waits on a process of its own, which wakes it. paused: by the user,
 * or after no progress or a failed or stopped turn. blocked: the agent needs
 * the user. limited: it used its turns. complete: the agent checked the
 * objective was met.
 */
export type AgentGoalStatus = "active" | "waiting" | "paused" | "blocked" | "limited" | "complete";

/** A thread's goal: turns toward objective keep starting until it's complete, blocked or paused. */
export interface AgentGoal {
  objective: string;
  status: AgentGoalStatus;
  /** Why it stopped or waits. */
  reason?: string;
  /** Turns that ended while it was active, and where it stops. */
  turns: number;
  maxTurns: number;
  /** Turns in a row that used no tools. */
  stalls?: number;
  /**
   * Set once the agent reported the goal complete: "due" until the turn
   * that checks the claim starts, then "running". Only a claim made in that
   * turn completes the goal.
   */
  audit?: "due" | "running";
  /** Unix milliseconds. */
  setAt: number;
  updatedAt: number;
}

export interface AgentMode {
  value: string;
  label: string;
  description?: string;
}

export interface AgentHarness {
  kind: string;
  title: string;
  version?: string;
}

export interface AgentCommand {
  name: string;
  description: string;
  argumentHint?: string;
}

/** One rate-limit window of the claude.ai plan. */
export interface AgentLimit {
  /** five_hour | seven_day | seven_day_opus | ... */
  window: string;
  /** Fraction of the window used, 0-1. */
  used: number;
  /** Unix ms; 0 if unknown. */
  resetsAt: number;
}

export interface AgentWorkspace {
  mode: "local" | "worktree";
  baseBranch?: string;
  /** The worktree, once created. */
  path?: string;
  branch?: string;
  /** The thread has started, so the workspace is fixed. */
  locked: boolean;
}

export interface AgentContext {
  used: number;
  max: number;
  percentage: number;
  /** When it was measured (Unix ms): the conversation's last use. */
  updatedAt?: number;
}

/** A file uploaded for a prompt, or one an agent shared with attach_file (a "files" event). */
export interface AgentAttachment {
  id: string;
  name: string;
  /** video: only for shared files. */
  kind: "image" | "video" | "file";
  mediaType: string;
  size: number;
  /** A shared file's copy on the device, to read over a file channel. */
  path?: string;
}

export interface AgentInfo {
  available: boolean;
  /** Why claude isn't usable here. */
  error?: string;
  models: AgentModel[];
  account?: { email?: string; subscriptionType?: string };
  commands?: AgentCommand[];
  limits?: AgentLimit[];
}

export interface GitStatus {
  isRepo: boolean;
  /** "" when detached; head says where. */
  branch: string;
  /** Short commit; "" before the first commit. */
  head: string;
  upstream?: string;
  ahead: number;
  behind: number;
  staged: number;
  unstaged: number;
  untracked: number;
  conflicted: number;
  /** Lines added and removed against HEAD in tracked files. */
  insertions: number;
  deletions: number;
  /** A linked worktree, not the repo's main checkout. */
  worktree: boolean;
  root: string;
  /** origin's default branch, e.g. "main". */
  defaultBranch?: string;
  /** Commits origin's default branch has that the local one lacks; -1 without a local copy. */
  defaultBehind: number;
  /** HEAD against origin's default branch, when not on it. */
  aheadOfDefault: number;
  behindDefault: number;
  /** When origin was last fetched (Unix ms). */
  fetchedAt?: number;
  fetchError?: string;
  fetching?: boolean;
}

export interface GitInfo {
  isRepo: boolean;
  /** The checked-out branch; "" when detached. */
  current: string;
  branches: string[];
}

/**
 * Upload channel `upload:<id>` (id: 8-64 of [a-z0-9]), one per file. The client
 * sends UploadStart, the file as binary chunks, then {t:"end"}; the daemon
 * answers with UploadResult and the client closes the channel.
 */
export type UploadStart = { t: "start"; threadId: string; name: string; mediaType: string; size: number };
export type UploadResult = { t: "done"; attachment: AgentAttachment } | { t: "error"; message: string };

/** A prompt waiting for the user. */
export interface AgentRequest {
  id: string;
  /** Or a plugin's own kind. sudo: the agent's sudo wants the user's password; input is {@link SudoInput}. */
  kind: "tool" | "question" | "plan" | "sudo";
  toolName: string;
  toolUseId: string;
  input: unknown;
  title?: string;
  description?: string;
  decisionReason?: string;
  /** Whether "allow for this session" is offered. */
  canAllowSession: boolean;
}

/** A sudo request's input: the command sudo runs, sudo's prompt, and whether the last password was wrong. */
export interface SudoInput {
  command: string;
  prompt?: string;
  retry?: boolean;
}

export interface AgentStreaming {
  key: string;
  kind: "text" | "thinking";
  text: string;
}

export interface AgentModel {
  value: string;
  displayName: string;
  description?: string;
  /** The model id an alias (like default) stands for now. Absent on older daemons. */
  resolvedModel?: string;
  /** Effort levels the model accepts; absent when it has no effort control. */
  effortLevels?: EffortLevel[];
  /** Whether the model can think. */
  thinking?: boolean;
}

interface AgentEventBase {
  /** Set on events from a subagent: the id of the tool call that started it. */
  parentId?: string;
}

/** One persisted entry in a claude thread's log. */
export type AgentEvent = AgentEventBase &
  (
    /** text is absent when the prompt was only attachments. */
    /** via: the connected agent that sent it. */
    | { type: "user"; id: string; text?: string; attachments?: AgentAttachment[]; via?: string }
    | { type: "assistant" | "thinking"; id: string; text: string; streamKey?: string }
    /** id is the tool_use id; a toolResult with the same id follows. */
    | { type: "tool"; id: string; name: string; input: unknown }
    /** attachments: images in the result (a Read of an image, a screenshot), as claude saw them. */
    | { type: "toolResult"; id: string; output?: string; isError?: boolean; attachments?: AgentAttachment[] }
    | {
        type: "request";
        id: string;
        kind: AgentRequest["kind"];
        toolName: string;
        /** The tool call this prompt was about. */
        toolUseId: string;
        decision: "allow" | "allowSession" | "deny" | "canceled";
        answers?: Record<string, string>;
        text?: string;
        /** sudo requests: {command}. */
        input?: unknown;
      }
    | {
        type: "turn";
        status: "started" | "completed" | "interrupted" | "error";
        text?: string;
        /**
         * contextFull: an error because the conversation outgrew the context
         * window. signedOut: claude's credentials were refused. refreshBusy:
         * another claude was renewing the sign-in; the daemon retries the turn.
         */
        kind?: "contextFull" | "signedOut" | "refreshBusy";
        costUsd?: number;
        durationMs?: number;
      }
    /** kind compact: the conversation was compacted. */
    /** goal: the goal changed or a goal turn started (status is the goal's, if any); wake: a wake was set, canceled or fired. */
    | { type: "notice"; text: string; kind?: "compact" | "goal" | "wake"; status?: AgentGoalStatus | "cleared" }
    /**
     * The conversation was rolled back to before prompt `id` (whose text is
     * `text`): events from fromSeq up to this one were removed.
     */
    | { type: "rewind"; id: string; text: string; fromSeq: number; filesRestored?: number }
    /** What a local slash command (e.g. /cost) printed. */
    | { type: "commandOutput"; text: string }
    /**
     * Something one of the thread's processes did (name is the process's).
     * status says how claude hears of it: turn (in the turn running), wake
     * (in a turn it started), held (with the next prompt).
     */
    | { type: "process"; name: string; text: string; status: "turn" | "wake" | "held" }
    /** Files the agent showed the user (attach_file), with an optional caption. */
    | { type: "files"; text?: string; attachments: AgentAttachment[] }
  );
