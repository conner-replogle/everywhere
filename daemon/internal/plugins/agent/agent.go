// Package agent is the agent plugin: coding agents' threads and tabs, all
// run by one engine (package agent) and drawn by the app's agent view:
// Claude Code's through package claude, others' (OpenCode, and those
// plugins add with AgentService.AddAgent) over the Agent Client Protocol
// through package harness. It also serves the
// upload: channel, signs claude in, and lets connected agents read and
// drive agent threads over the hub (connected.go). Other plugins reach agents through the AgentService it exports
// and add to claude's launch with ContributeAgent.
package agent

import (
	"context"
	"encoding/json"
	"fmt"
	"path/filepath"
	"strings"
	"time"

	"github.com/pion/webrtc/v4"

	"github.com/conner-replogle/everywhere/daemon/internal/agent"
	"github.com/conner-replogle/everywhere/daemon/internal/harness"
	"github.com/conner-replogle/everywhere/daemon/internal/plugin"
	"github.com/conner-replogle/everywhere/daemon/internal/protocol"
	"github.com/conner-replogle/everywhere/daemon/internal/store"
)

// Plugin is the agent plugin.
type Plugin struct {
	h      plugin.Host
	m      *agent.Manager
	mcpDir string
}

// New makes the agent plugin.
func New() *Plugin { return &Plugin{} }

func (p *Plugin) Manifest() plugin.Manifest {
	return plugin.Manifest{
		ID: "agent", Title: "Agents", API: plugin.API, Builtin: true,
		Permissions: []string{plugin.PermExec, plugin.PermFSWrite, plugin.PermAgentTools, plugin.PermRemote},
		Features: []string{protocol.FeatureClaude, protocol.FeatureWorktrees, protocol.FeatureAttachments, protocol.FeatureHistory,
			protocol.FeatureRewind, protocol.FeatureClaudeUpdate, protocol.FeatureClaudeAuth, protocol.FeatureToken, protocol.FeatureSearch, protocol.FeatureHarnessAuth, protocol.FeatureHarnessQueue},
	}
}

// Manager is the agent manager, for tests.
func (p *Plugin) Manager() *agent.Manager { return p.m }

func (p *Plugin) Start(h plugin.Host) error {
	p.h = h
	dataDir := h.DataDir()
	p.m = agent.NewManager(h.Store(), dataDir, h.Threads().Changed)
	p.m.AuthChanged = func() { h.Emit(protocol.RPCEvent{Event: protocol.EventClaudeAuth}) }
	p.m.Notify = h.Notify
	p.mcpDir = filepath.Join(dataDir, "mcp")
	clearMCPConfigs(p.mcpDir)
	p.m.ThreadArgs = p.claudeArgs
	h.Export(plugin.ServiceAgent, service{p})

	// Other agents: a thread kind each, for those installed here, run by
	// the same manager through their harness.
	p.m.ThreadMCP = p.harnessMCP
	for _, a := range harness.Available() {
		h.AddKind(p.agentKind(a))
	}

	h.AddKind(plugin.KindHandler{
		Kind: plugin.Kind{Kind: protocol.ThreadClaude, Thread: true},
		Created: func(t protocol.Thread, c plugin.CreateParams) error {
			if err := p.initialMode(t, c.PermissionMode); err != nil {
				return err
			}
			if strings.TrimSpace(c.Prompt) != "" {
				return p.m.Request(t.ID, protocol.AgentClientMsg{T: "send", Text: c.Prompt})
			}
			return nil
		},
		Status: func(t protocol.Thread) (bool, string) { return p.m.Status(t.ID) },
		Stop:   func(t protocol.Thread) { p.m.Kill(t.ID) },
		Delete: func(t protocol.Thread, d plugin.DeleteParams) func() {
			// Its record (the worktree) goes with the row; read it first.
			a, err := h.Store().AgentThread(t.ID)
			if err != nil {
				return func() { p.m.Kill(t.ID) }
			}
			return func() { p.m.Remove(t.ID, a, d.KeepWorktree) }
		},
	})
	plugin.Subscribe(h.Bus(), plugin.DaemonUpdating, func(struct{}) { p.m.MarkForContinuation() })

	h.HandleChannel(protocol.AgentChannelPrefix, func(ctx context.Context, c plugin.ChannelContext, dc *webrtc.DataChannel) {
		serveChannel(ctx, p.m, dc, c.Rest)
	})
	h.HandleChannel(protocol.UploadChannelPrefix, func(ctx context.Context, c plugin.ChannelContext, dc *webrtc.DataChannel) {
		serveUpload(ctx, p.m, dc, c.Rest)
	})

	type params struct {
		Force   bool   `json:"force"`
		Console bool   `json:"console"`
		Token   string `json:"token"`
		Code    string `json:"code"`
		// Instructions: agent.setInstructions.
		Instructions string `json:"instructions"`
		// Kind: agent.harness*, another agent's threads' kind.
		Kind string `json:"kind"`
	}
	rpc := func(method string, fn func(ctx context.Context, p params) (any, error), opts ...plugin.RPCOption) {
		h.HandleRPC(method, func(ctx context.Context, _ plugin.RPCContext, raw json.RawMessage) (any, error) {
			var ps params
			if err := plugin.Unmarshal(raw, &ps); err != nil {
				return nil, err
			}
			return fn(ctx, ps)
		}, opts...)
	}
	rpc("agent.info", func(context.Context, params) (any, error) {
		ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
		defer cancel()
		return p.m.Info(ctx), nil
	}, plugin.Slow())
	rpc("agent.claudeVersion", func(_ context.Context, ps params) (any, error) {
		return p.m.ClaudeVersion(context.Background(), ps.Force)
	}, plugin.Slow())
	rpc("agent.updateClaude", func(context.Context, params) (any, error) {
		return p.m.UpdateClaude(context.Background())
	}, plugin.Slow())
	rpc("agent.auth", func(context.Context, params) (any, error) {
		ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
		defer cancel()
		return p.m.ClaudeAuth(ctx)
	}, plugin.Slow())
	rpc("agent.login", func(_ context.Context, ps params) (any, error) {
		return p.m.StartLogin(context.Background(), ps.Console)
	}, plugin.Slow())
	rpc("agent.loginCode", func(_ context.Context, ps params) (any, error) {
		return p.m.FinishLogin(context.Background(), ps.Code)
	}, plugin.Slow())
	rpc("agent.loginCancel", func(context.Context, params) (any, error) {
		p.m.CancelLogin()
		return plugin.Empty{}, nil
	}, plugin.Slow())
	// The hub sends the account's Claude token with this.
	rpc("agent.setToken", func(_ context.Context, ps params) (any, error) {
		if err := p.m.SetToken(ps.Token); err != nil {
			return nil, err
		}
		h.Emit(protocol.RPCEvent{Event: protocol.EventClaudeAuth})
		return plugin.Empty{}, nil
	}, plugin.RemoteOnly())
	// Other agents' sign-ins (Antigravity's with Google), as claude's above.
	rpc("agent.harnessAuth", func(_ context.Context, ps params) (any, error) {
		return p.m.HarnessAuth(context.Background(), ps.Kind)
	}, plugin.Slow())
	rpc("agent.harnessLogin", func(_ context.Context, ps params) (any, error) {
		return p.m.StartHarnessLogin(context.Background(), ps.Kind)
	}, plugin.Slow())
	rpc("agent.harnessLoginCode", func(_ context.Context, ps params) (any, error) {
		return p.m.FinishHarnessLogin(context.Background(), ps.Kind, ps.Code)
	}, plugin.Slow())
	rpc("agent.harnessLoginCancel", func(_ context.Context, ps params) (any, error) {
		p.m.CancelHarnessLogin(ps.Kind)
		return plugin.Empty{}, nil
	}, plugin.Slow())
	// And the account's custom instructions, for claude's system prompt.
	rpc("agent.setInstructions", func(_ context.Context, ps params) (any, error) {
		if err := p.setInstructions(ps.Instructions); err != nil {
			return nil, err
		}
		return plugin.Empty{}, nil
	}, plugin.RemoteOnly())

	h.HandleRPC("threads.search", plugin.Params(func(_ plugin.RPCContext, s struct {
		Query     string `json:"query"`
		Limit     int    `json:"limit"`
		ProjectID string `json:"projectId"`
		// IncludeArchived defaults to true: search finds every thread there is.
		IncludeArchived *bool `json:"includeArchived"`
	}) (any, error) {
		return h.Store().SearchThreads(s.Query, store.SearchOptions{
			Limit:        min(max(s.Limit, 1), 100),
			ProjectID:    s.ProjectID,
			SkipArchived: s.IncludeArchived != nil && !*s.IncludeArchived,
		})
	}), plugin.Agent(), plugin.Slow())
	p.registerConnected(h)

	go p.m.ContinueMarked() // turns interrupted by an update
	return nil
}

func (p *Plugin) Stop() { p.m.Shutdown() }

// initialMode sets a new claude thread's permission mode, if one was asked for.
func (p *Plugin) initialMode(t protocol.Thread, mode string) error {
	if mode == "" {
		return nil
	}
	if !agent.ValidPermissionMode(mode) {
		return fmt.Errorf("unknown permission mode %q", mode)
	}
	return p.h.Store().SetAgentPermissionMode(t.ID, mode)
}

// service is the AgentService other plugins use.
// agentKind is the kind of another agent's threads.
func (p *Plugin) agentKind(a harness.Agent) plugin.KindHandler {
	return plugin.KindHandler{
		Kind: plugin.Kind{Kind: a.Kind, Title: a.Title, Thread: true, View: "agent", Icon: a.Icon},
		Created: func(t protocol.Thread, c plugin.CreateParams) error {
			if strings.TrimSpace(c.Prompt) != "" {
				return p.m.Request(t.ID, protocol.AgentClientMsg{T: "send", Text: c.Prompt})
			}
			return nil
		},
		Status: func(t protocol.Thread) (bool, string) { return p.m.Status(t.ID) },
		Stop:   func(t protocol.Thread) { p.m.Kill(t.ID) },
		Delete: func(t protocol.Thread, d plugin.DeleteParams) func() {
			a, err := p.h.Store().AgentThread(t.ID)
			if err != nil {
				return func() { p.m.Kill(t.ID) }
			}
			return func() { p.m.Remove(t.ID, a, d.KeepWorktree) }
		},
	}
}

type service struct{ p *Plugin }

func (s service) AddAgent(h plugin.Host, d plugin.AgentDef) func() {
	a := harness.Agent{Kind: d.Kind, Title: d.Title, Icon: d.Icon, Command: d.Command}
	forget := harness.Add(a)
	h.AddKind(s.p.agentKind(a))
	// Its threads stop with it; their history stays for when it's back.
	return func() {
		s.p.m.KillKind(a.Kind)
		forget()
	}
}

func (s service) Notify(threadID, name, text, prompt string, wake bool) {
	s.p.m.ProcessEvent(threadID, name, text, prompt, wake)
}

func (s service) Send(threadID, text string) error {
	return s.p.m.Request(threadID, protocol.AgentClientMsg{T: "send", Text: text})
}

func (s service) Ask(ctx context.Context, threadID string, a plugin.AgentAsk) (plugin.AgentAnswer, error) {
	ans, err := s.p.m.Ask(ctx, threadID, agent.Ask{Kind: a.Kind, Input: a.Input, NeedsSecret: a.NeedsSecret})
	return plugin.AgentAnswer{Decision: ans.Decision, Message: ans.Message, Secret: ans.Secret}, err
}

func (s service) MarkDone(threadID string) (bool, error) { return s.p.m.MarkDone(threadID) }

func (s service) Goal(threadID string) (*protocol.AgentGoal, error) { return s.p.m.Goal(threadID) }

func (s service) GoalStatus(threadID string) string { return s.p.m.GoalStatus(threadID) }

func (s service) UpdateGoal(threadID, status, reason string, processes bool) (string, error) {
	return s.p.m.UpdateGoal(threadID, status, reason, processes)
}

func (s service) ScheduleWake(threadID string, in time.Duration, reason string) (time.Time, error) {
	return s.p.m.ScheduleWake(threadID, in, reason)
}

func (s service) ShareFiles(threadID, caption string, paths []string) ([]protocol.AgentAttachment, error) {
	return s.p.m.ShareFiles(threadID, caption, paths)
}

func (s service) Status(threadID string) (bool, string) { return s.p.m.Status(threadID) }

func (s service) Conversation(threadID string, limit int) ([]json.RawMessage, error) {
	events, _, err := s.p.h.Store().AgentEvents(threadID, 0, 0, limit)
	if err != nil {
		return nil, err
	}
	out := make([]json.RawMessage, len(events))
	for i, e := range events {
		out[i] = e.Event
	}
	return out, nil
}

var _ plugin.AgentService = service{}
