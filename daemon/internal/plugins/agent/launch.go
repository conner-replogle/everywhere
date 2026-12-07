package agent

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/conner-replogle/everywhere/daemon/internal/agent"
	"github.com/conner-replogle/everywhere/daemon/internal/harness"
	"github.com/conner-replogle/everywhere/daemon/internal/mcp"
	"github.com/conner-replogle/everywhere/daemon/internal/plugin"
)

// contributions are what plugins add to the thread's next process. Their
// Release must be called once it has ended.
func (p *Plugin) contributions(threadID, projectID string) plugin.AgentContribution {
	launch := plugin.AgentLaunch{ThreadID: threadID, ProjectID: projectID}
	if a, err := p.h.Store().AgentThread(threadID); err == nil {
		launch.Dir, launch.Scratch = a.Dir, a.Scratch
	}
	return p.h.AgentContributions(launch)
}

// contribEnv is a contribution's Env and Path as a Launch's Env.
func contribEnv(c plugin.AgentContribution) []string {
	var env []string
	for k, v := range c.Env {
		if k != "PATH" {
			env = append(env, k+"="+v)
		}
	}
	slices.Sort(env)
	if len(c.Path) > 0 {
		env = append(env, "PATH="+strings.Join(c.Path, string(os.PathListSeparator)))
	}
	return env
}

// claudeArgs gives a claude thread's process the daemon's MCP server, with
// a token of its own, lets it use the tools plugins marked safe without
// asking, and adds what plugins contribute (system prompt, directories,
// MCP servers, environment).
// The config goes in a private file: on the command line, other users on
// the machine could read the token from the process list.
func (p *Plugin) claudeArgs(threadID, projectID string) (agent.Launch, func(), error) {
	key, err := p.h.Threads().Owner(threadID)
	if err != nil {
		return agent.Launch{}, nil, err
	}
	contrib := p.contributions(threadID, projectID)
	endpoint, token, revokeToken, err := p.h.Tools().Grant(mcp.Caller{ThreadID: threadID, Browser: key})
	if err != nil {
		if contrib.Release != nil {
			contrib.Release()
		}
		return agent.Launch{}, nil, err
	}
	revoke := func() {
		revokeToken()
		if contrib.Release != nil {
			contrib.Release()
		}
	}
	servers := map[string]any{plugin.ToolServerName: map[string]any{
		"type":    "http",
		"url":     endpoint,
		"headers": map[string]string{"Authorization": "Bearer " + token},
	}}
	for name, s := range contrib.MCPServers {
		if name != plugin.ToolServerName {
			servers[name] = s
		}
	}
	cfg, err := json.Marshal(map[string]any{"mcpServers": servers})
	if err != nil {
		revoke()
		return agent.Launch{}, nil, err
	}
	if err := os.MkdirAll(p.mcpDir, 0o700); err != nil {
		revoke()
		return agent.Launch{}, nil, err
	}
	f, err := os.CreateTemp(p.mcpDir, threadID+"-*.json")
	if err != nil {
		revoke()
		return agent.Launch{}, nil, err
	}
	path := f.Name()
	_, werr := f.Write(cfg)
	if cerr := f.Close(); werr == nil {
		werr = cerr
	}
	release := func() {
		revoke()
		_ = os.Remove(path)
	}
	if werr != nil {
		release()
		return agent.Launch{}, nil, fmt.Errorf("writing mcp config: %w", werr)
	}
	allowed := slices.Compact(slices.Sorted(slices.Values(append(p.h.Tools().Allowed(), contrib.AllowedTools...))))
	args := []string{"--mcp-config", path, "--allowedTools", strings.Join(allowed, ",")}
	for _, d := range contrib.AddDirs {
		args = append(args, "--add-dir", d)
	}
	// The user's own, last: they speak for the user rather than a plugin.
	if s := p.instructions(); s != "" {
		contrib.SystemPrompt = append(contrib.SystemPrompt, instructionsHeader+s)
	}
	if len(contrib.SystemPrompt) > 0 {
		args = append(args, "--append-system-prompt", strings.Join(contrib.SystemPrompt, "\n\n"))
	}
	return agent.Launch{Args: args, Env: contribEnv(contrib)}, release, nil
}

// clearMCPConfigs removes configs left by a daemon that didn't exit
// cleanly; their tokens died with it.
func clearMCPConfigs(dir string) {
	paths, _ := filepath.Glob(filepath.Join(dir, "*.json"))
	for _, p := range paths {
		_ = os.Remove(p)
	}
}

// ClaudeArgs is what a claude process for the thread is started with, for tests.
func (p *Plugin) ClaudeArgs(threadID, projectID string) ([]string, func(), error) {
	l, release, err := p.claudeArgs(threadID, projectID)
	return l.Args, release, err
}

// harnessMCP gives another agent's thread the daemon's MCP server, with a
// token of its own, and the environment plugins contribute.
func (p *Plugin) harnessMCP(threadID, projectID string) (agent.Launch, func(), error) {
	key, err := p.h.Threads().Owner(threadID)
	if err != nil {
		return agent.Launch{}, nil, err
	}
	endpoint, token, revokeToken, err := p.h.Tools().Grant(mcp.Caller{ThreadID: threadID, Browser: key})
	if err != nil {
		return agent.Launch{}, nil, err
	}
	contrib := p.contributions(threadID, projectID)
	release := func() {
		revokeToken()
		if contrib.Release != nil {
			contrib.Release()
		}
	}
	return agent.Launch{
		MCP: []harness.MCPServer{{
			Name: plugin.ToolServerName, URL: endpoint,
			Headers: map[string]string{"Authorization": "Bearer " + token},
		}},
		Env: contribEnv(contrib),
	}, release, nil
}
