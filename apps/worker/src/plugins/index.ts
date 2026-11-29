// The Worker's plugins, built in. Their daemon and web parts are the plugins
// of the same names on devices and in the app.

import { Hono } from "hono";
import { serveDashboardFrame } from "../dashboard";
import { serveFileFrame } from "../file-frame";
import { github as githubRoutes } from "../routes/github";
import { prompt } from "../routes/prompt";
import { speech } from "../routes/speech";
import type { App } from "../types";
import { agentSettings } from "../agents/keys";
import { mcp } from "../agents/mcp";
import { oauth } from "../agents/oauth";
import { agentKeys } from "./agent-keys";
import { claude } from "./claude";
import { pluginSettings } from "./plugin-settings";
import { push } from "./push";
import type { WorkerPlugin } from "./types";

const dashboardFrame = new Hono<App>();
dashboardFrame.get("/", serveDashboardFrame);
const fileFrame = new Hono<App>();
fileFrame.get("/", serveFileFrame);

export const WORKER_PLUGINS: readonly WorkerPlugin[] = [
  claude,
  // Forgets the API keys for other agents that version 0.34.0 kept.
  agentKeys,
  push,
  pluginSettings,
  // Connecting a GitHub account; cloning with its token goes through the hub to the clone plugin.
  { id: "github", routes: [{ path: "/api/github", app: githubRoutes }] },
  // Dictation and prompt rewrites in the composer, on Workers AI.
  { id: "speech", routes: [{ path: "/api/speech", app: speech }] },
  { id: "rewrite", routes: [{ path: "/api/prompt", app: prompt }] },
  // Connected agents: the MCP endpoint, its keys and OAuth (off until the user turns it on).
  {
    id: "agents",
    routes: [
      { path: "/", app: mcp },
      { path: "/", app: oauth },
      { path: "/api/agents", app: agentSettings },
    ],
  },
  // The sandboxed frame dashboards (and external plugins' web parts) run in.
  { id: "dashboards", routes: [{ path: "/dashboard", app: dashboardFrame }] },
  // The sandboxed frame an HTML file from a device is previewed in.
  { id: "file-preview", routes: [{ path: "/file-frame", app: fileFrame }] },
];
