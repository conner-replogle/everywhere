package sudo

import (
	"context"
	"encoding/json"
	"errors"
	"path/filepath"

	"github.com/conner-replogle/everywhere/daemon/internal/plugin"
	"github.com/conner-replogle/everywhere/daemon/internal/protocol"
)

// prompt tells claude how sudo works in its threads.
const prompt = "sudo works in your shell through Everywhere: when a command runs sudo, the user is shown that exact command in the app " +
	"and approves it by typing their password, which goes to sudo, never to you. Use sudo only for the steps that need root, " +
	"one command per sudo, and say what it does and why just before you run it. The user may take a while to answer, " +
	"so give a Bash call that uses sudo a long timeout (600000 ms) and don't run it in the background. " +
	"If sudo reports that the user declined, or that no password was provided, don't try again: ask the user how to go on. " +
	"Never try to read, store or work around the password."

// Plugin is the sudo plugin.
type Plugin struct {
	h plugin.Host
	b *Broker // nil where sudo can't ask the user here
}

// New makes the sudo plugin.
func New() *Plugin { return &Plugin{} }

func (p *Plugin) Manifest() plugin.Manifest {
	m := plugin.Manifest{
		ID: "sudo", Title: "sudo for agents", API: plugin.API, Builtin: true,
		Requires:    []string{"agent"},
		Permissions: []string{plugin.PermAgentLaunch},
	}
	if Supported() {
		m.Features = []string{protocol.FeatureSudo}
	}
	return m
}

func (p *Plugin) Start(h plugin.Host) error {
	p.h = h
	if Supported() {
		b, err := Start(filepath.Join(h.DataDir(), "sudo"), p.ask)
		if err != nil {
			return err
		}
		p.b = b
		h.ContributeAgent(p.contribute)
	}
	h.Export(plugin.ServiceSudo, service{p})
	return nil
}

func (p *Plugin) Stop() { p.b.Close() }

// contribute sets an agent's process up so its sudo asks for its thread.
func (p *Plugin) contribute(l plugin.AgentLaunch) plugin.AgentContribution {
	token, release := p.b.Grant(l.ThreadID)
	env, bin := p.b.Env(token)
	return plugin.AgentContribution{
		Env: env, Path: []string{bin}, Release: release,
		SystemPrompt: []string{prompt},
	}
}

// ask asks the thread's user about r, through its agent's pending requests.
func (p *Plugin) ask(ctx context.Context, threadID string, r Request) (string, error) {
	agent, ok := plugin.Lookup[plugin.AgentService](p.h, plugin.ServiceAgent)
	if !ok {
		return "", errors.New("agents aren't running")
	}
	input, err := json.Marshal(map[string]any{"command": r.Command, "prompt": r.Prompt, "retry": r.Retry})
	if err != nil {
		return "", err
	}
	ans, err := agent.Ask(ctx, threadID, plugin.AgentAsk{Kind: "sudo", Input: input, NeedsSecret: true})
	if err != nil {
		return "", err
	}
	if ans.Decision != "allow" {
		reason := "the user declined to run this with sudo"
		if ans.Message != "" {
			reason += ": " + ans.Message
		}
		return "", errors.New(reason)
	}
	return ans.Secret, nil
}

type service struct{ p *Plugin }

func (s service) Usable() bool { return s.p.b != nil }
