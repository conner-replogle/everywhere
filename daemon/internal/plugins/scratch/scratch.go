// Package scratch is the Scratch plugin: Everywhere's own project for work
// outside any project, where each thread gets a folder of its own under the
// data directory, kept until the user deletes it. It tells claude where it
// is, moves work between Scratch and projects, and gives agents tools to
// make projects and start threads in them.
package scratch

import (
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"os/user"
	"path/filepath"
	"strings"

	"github.com/conner-replogle/everywhere/daemon/internal/plugin"
	"github.com/conner-replogle/everywhere/daemon/internal/protocol"
)

const (
	// handoffMessageMax and handoffMax bound the earlier conversation a
	// thread continued elsewhere starts with: per message, and in all.
	handoffMessageMax = 1500
	handoffMax        = 12000
	// scratchUsageMax is how many entries scratch.usage counts before it
	// gives up.
	scratchUsageMax = 200_000
)

// Plugin is the Scratch plugin.
type Plugin struct {
	h plugin.Host
}

// New makes the Scratch plugin.
func New() *Plugin { return &Plugin{} }

func (p *Plugin) Manifest() plugin.Manifest {
	return plugin.Manifest{
		ID: "scratch", Title: "Scratch", API: plugin.API, Builtin: true,
		Optional:    []string{"agent", "clone", "terminal"},
		Permissions: []string{plugin.PermFSWrite, plugin.PermAgentLaunch, plugin.PermAgentRead, plugin.PermAgentTools},
		Features:    []string{protocol.FeatureScratch},
	}
}

func (p *Plugin) Start(h plugin.Host) error {
	p.h = h
	h.HandleRPC("threads.promote", plugin.Params(func(_ plugin.RPCContext, r struct {
		ID   string `json:"id"`
		Name string `json:"name"`
	}) (any, error) {
		return p.promote(r.ID, r.Name)
	}))
	h.HandleRPC("threads.continueIn", plugin.Params(func(_ plugin.RPCContext, r struct {
		ID             string `json:"id"`
		ProjectID      string `json:"projectId"`
		PermissionMode string `json:"permissionMode"`
	}) (any, error) {
		return p.continueIn(r.ID, r.ProjectID, r.PermissionMode)
	}))
	h.HandleRPC("scratch.usage", plugin.Params(func(plugin.RPCContext, struct{}) (any, error) {
		return p.usage()
	}), plugin.Slow())
	// A Scratch thread's folder stays unless the user asked for it to go.
	plugin.Subscribe(h.Bus(), plugin.ThreadDeleted, func(e plugin.ThreadEvent) {
		if !e.Delete.RemoveScratch || e.Thread.ScratchDir == "" {
			return
		}
		if err := p.remove(e.Thread.ScratchDir); err != nil && e.Fail != nil {
			e.Fail(fmt.Errorf("the thread was deleted, but not its folder: %w", err))
		}
	})
	if _, ok := h.Service(plugin.ServiceAgent); ok {
		for _, t := range append(p.tools(), p.threadTools()...) {
			h.AddTools(plugin.Tool{Tool: t})
		}
	}
	h.ContributeAgent(func(l plugin.AgentLaunch) plugin.AgentContribution {
		if !l.Scratch {
			return plugin.AgentContribution{}
		}
		return plugin.AgentContribution{SystemPrompt: []string{p.prompt(l.Dir)}}
	})
	return nil
}

func (p *Plugin) Stop() {}

// promote makes a Scratch thread's folder a project, with the thread in it.
func (p *Plugin) promote(threadID, name string) (protocol.Project, error) {
	proj, err := p.h.Store().PromoteThread(threadID, name)
	if err != nil {
		return proj, err
	}
	p.h.Emit(protocol.RPCEvent{Event: protocol.EventProjectsChanged})
	p.h.Threads().Changed()
	return proj, nil
}

// continueIn starts a claude thread in another project that picks up where
// a claude thread left off: claude can't change directory mid-session, so
// the new one starts with the conversation so far.
func (p *Plugin) continueIn(threadID, projectID, mode string) (protocol.Thread, error) {
	agent, ok := plugin.Lookup[plugin.AgentService](p.h, plugin.ServiceAgent)
	claude, kindOK := p.h.Kind(protocol.ThreadClaude)
	if !ok || !kindOK {
		return protocol.Thread{}, errors.New("claude threads aren't available on this device")
	}
	from, err := p.h.Threads().Get(threadID)
	if err != nil {
		return from, err
	}
	if from.Kind != protocol.ThreadClaude {
		return protocol.Thread{}, errors.New("not a claude thread")
	}
	if from.ParentID != "" {
		return protocol.Thread{}, errors.New("continue the tab's thread instead")
	}
	if from.ProjectID == projectID {
		return protocol.Thread{}, errors.New("the thread is already in that project")
	}
	wd, err := p.h.Threads().Workdir(threadID)
	if err != nil {
		return protocol.Thread{}, err
	}
	events, err := agent.Conversation(threadID, 1000)
	if err != nil {
		return protocol.Thread{}, err
	}
	t, err := p.h.Store().CreateThread(projectID, from.Name, protocol.ThreadClaude)
	if err != nil {
		return t, err
	}
	err = claude.Created(t, plugin.CreateParams{PermissionMode: mode, Prompt: handoffPrompt(from.Name, wd.Path, events)})
	p.h.Threads().Changed()
	return t, err
}

// handoffPrompt is the first prompt of a thread that continues another:
// where that one worked and its conversation, the newest part if it's long.
func handoffPrompt(name, dir string, events []json.RawMessage) string {
	var msgs []string
	for _, e := range events {
		var ev protocol.AgentEvent
		if err := json.Unmarshal(e, &ev); err != nil || ev.ParentID != "" || strings.TrimSpace(ev.Text) == "" {
			continue
		}
		who := ""
		switch ev.Type {
		case "user":
			if strings.TrimSpace(ev.Text) == "/recap" {
				continue
			}
			who = "User"
		case "assistant":
			who = "Claude"
		default:
			continue
		}
		text := strings.TrimSpace(ev.Text)
		if r := []rune(text); len(r) > handoffMessageMax {
			text = string(r[:handoffMessageMax]) + " […]"
		}
		msgs = append(msgs, who+": "+text)
	}
	// Keep the newest messages that fit.
	total, first := 0, len(msgs)
	for first > 0 && total+len(msgs[first-1]) <= handoffMax {
		first--
		total += len(msgs[first]) + 2
	}
	var b strings.Builder
	fmt.Fprintf(&b, "This continues the Everywhere thread %q, which worked in %s on this device. ", name, dir)
	b.WriteString("Its files are still there. Here is its conversation so far, oldest first")
	if first > 0 {
		fmt.Fprintf(&b, " (the first %d messages are left out)", first)
	}
	b.WriteString(", with long messages cut.\n\n<previous-thread>\n")
	b.WriteString(strings.Join(msgs[first:], "\n\n"))
	b.WriteString("\n</previous-thread>\n\n")
	b.WriteString("Pick up where it left off. Start with a short summary of where things stand and what's next, ")
	b.WriteString("then carry on if the next step is clear, or ask.")
	return b.String()
}

// usage counts the files in Scratch, in all and per thread folder.
func (p *Plugin) usage() (protocol.ScratchUsage, error) {
	root := p.h.Store().ScratchRoot()
	u := protocol.ScratchUsage{Root: root, Folders: map[string]protocol.ScratchSize{}}
	seen := 0
	err := filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return nil // unreadable: skip it
		}
		if seen++; seen > scratchUsageMax {
			u.Truncated = true
			return filepath.SkipAll
		}
		rel, _ := filepath.Rel(root, path)
		top, _, _ := strings.Cut(rel, string(filepath.Separator))
		if top == "." {
			return nil
		}
		folder := filepath.Join(root, top)
		size := u.Folders[folder]
		if !d.IsDir() {
			if info, err := d.Info(); err == nil {
				size.Files++
				size.Bytes += info.Size()
				u.Files++
				u.Bytes += info.Size()
			}
		}
		// Folders are listed even while they're empty.
		u.Folders[folder] = size
		return nil
	})
	return u, err
}

// remove deletes a deleted thread's scratch folder, when asked to.
func (p *Plugin) remove(dir string) error {
	if dir == "" {
		return nil
	}
	if !p.h.Store().InScratch(dir) {
		return fmt.Errorf("%s isn't a scratch folder", dir)
	}
	return os.RemoveAll(dir)
}

// prompt is what a Scratch thread's claude is told about where it is,
// appended to its system prompt. The desktop plugin adds its tools.
func (p *Plugin) prompt(dir string) string {
	info := p.h.Info()
	who := "the device's user"
	if u, err := user.Current(); err == nil && u.Username != "" {
		who = u.Username
	}
	host := info.Hostname
	if host == "" {
		host = "this device"
	}
	var b strings.Builder
	fmt.Fprintf(&b, "You're working in Everywhere's Scratch mode on %s (%s/%s): general computer work outside any project, ", host, info.OS, info.Arch)
	b.WriteString("such as diagnosing a problem with the computer, looking something up on it, or a quick task with some files. ")
	b.WriteString("The user may be on another device (often a phone), using this computer remotely through Everywhere.\n\n")
	fmt.Fprintf(&b, "Your working directory, %s, is this thread's own scratch folder. ", dir)
	b.WriteString("Put files you make there (scripts, downloads, reports, converted files); it's kept until the user deletes it. ")
	b.WriteString("You can read and work anywhere on the computer as needed, but don't scatter files elsewhere unless asked.\n\n")
	if s, ok := plugin.Lookup[plugin.SudoService](p.h, plugin.ServiceSudo); ok && s.Usable() {
		fmt.Fprintf(&b, "You run as %s, without root. When something needs root, run it with sudo: the user approves each sudo command in the app.\n\n", who)
	} else {
		fmt.Fprintf(&b, "You run as %s, without root. sudo can't work here: no password prompt reaches you. ", who)
		b.WriteString("When something needs root, show the exact command in a fenced sh code block that starts with sudo, and say why: ")
		b.WriteString("the user can open it in a terminal tab with one click, check it and run it with their password.\n\n")
	}
	b.WriteString("Diagnose with read-only commands first (logs, status, listings) and explain what you find in plain terms. ")
	b.WriteString("Before you change the system (services, packages, settings, config files outside your folder, deleting anything), ")
	b.WriteString("say what you'll change and why, and how to undo it.\n\n")
	b.WriteString("When the user wants work done in a project (an existing one, a repository to clone, or a folder to make one of), ")
	b.WriteString("set it up with projects_list and project_create, then hand the work to a thread of its own there with thread_start, ")
	b.WriteString("rather than doing it from Scratch.")
	return b.String()
}
