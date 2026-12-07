package scratch

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"strings"
	"time"

	"github.com/conner-replogle/everywhere/daemon/internal/mcp"
	"github.com/conner-replogle/everywhere/daemon/internal/plugin"
	"github.com/conner-replogle/everywhere/daemon/internal/protocol"
)

const (
	readDefault = 40     // thread_read's entries by default
	readMax     = 500    // and at most
	readChars   = 60_000 // the most text it returns
	readLine    = 300    // a tool call's input or error is cut to this
	readEvents  = 5000   // the most log events it looks through
	termLines   = 200    // a terminal's lines by default
)

// threadTools let an agent see the device's other threads, read what they
// did and said, and message them: to pick up another agent's work, or
// coordinate with it.
func (p *Plugin) threadTools() []mcp.Tool {
	return []mcp.Tool{{
		Name:  "threads_list",
		Title: "List threads",
		Description: "List the Everywhere threads on this device (agent threads such as claude or antigravity, and terminals): id, name, kind, project, and what each is doing. " +
			"Your own thread is marked you: true. Read one with thread_read, for instance to pick up another agent's work in the same project.",
		InputSchema: json.RawMessage(`{"type": "object", "properties": {
  "projectId": {"type": "string", "description": "Only this project's threads (ids from projects_list)."},
  "sameProject": {"type": "boolean", "description": "Only the threads in your own thread's project."},
  "archived": {"type": "boolean", "description": "Include archived threads."}
}}`),
		Annotations: mcp.Annotations{ReadOnly: true},
		Call: func(_ context.Context, c mcp.Caller, args json.RawMessage) (*mcp.Result, error) {
			var a struct {
				ProjectID   string `json:"projectId"`
				SameProject bool   `json:"sameProject"`
				Archived    bool   `json:"archived"`
			}
			if err := unmarshalArgs(args, &a); err != nil {
				return nil, err
			}
			if a.SameProject {
				self, err := p.h.Threads().Get(c.ThreadID)
				if err != nil {
					return nil, err
				}
				a.ProjectID = self.ProjectID
			}
			return p.listThreads(c.ThreadID, a.ProjectID, a.Archived)
		},
	}, {
		Name:  "thread_read",
		Title: "Read a thread",
		Description: "Read another Everywhere thread: where it works and its status, then for an agent thread its conversation (the user's messages, the agent's replies and the tools it called, oldest first, the newest ones if it's long), or for a terminal its recent output. " +
			"Use it to hand off or continue work another agent started: its files are in the folder shown.",
		InputSchema: json.RawMessage(`{"type": "object", "properties": {
  "threadId": {"type": "string", "description": "The thread's id, from threads_list."},
  "limit": {"type": "integer", "minimum": 1, "maximum": 500, "description": "The most entries (an agent's messages and tool calls; a terminal's lines) to return, newest kept. Default 40 for an agent, 200 for a terminal."},
  "tools": {"type": "boolean", "description": "Include the agent's tool calls (default true); false for only the messages."}
}, "required": ["threadId"]}`),
		Annotations: mcp.Annotations{ReadOnly: true},
		Call: func(_ context.Context, c mcp.Caller, args json.RawMessage) (*mcp.Result, error) {
			a := struct {
				ThreadID string `json:"threadId"`
				Limit    int    `json:"limit"`
				Tools    *bool  `json:"tools"`
			}{}
			if err := unmarshalArgs(args, &a); err != nil {
				return nil, err
			}
			text, err := p.readThread(c.ThreadID, a.ThreadID, a.Limit, a.Tools == nil || *a.Tools)
			if err != nil {
				return nil, err
			}
			return mcp.Text(text), nil
		},
	}, {
		Name:  "thread_send",
		Title: "Message a thread",
		Description: "Send a message to another agent thread on this device, as a prompt it acts on (starting it if it's stopped); the user sees it in that thread, marked as from yours. " +
			"Use it when the user asks you to tell, ask or hand something to another thread. It knows nothing of this conversation, so say what it needs.",
		InputSchema: json.RawMessage(`{"type": "object", "properties": {
  "threadId": {"type": "string", "description": "The thread's id, from threads_list."},
  "text": {"type": "string", "description": "The message."}
}, "required": ["threadId", "text"]}`),
		Call: func(_ context.Context, c mcp.Caller, args json.RawMessage) (*mcp.Result, error) {
			var a struct {
				ThreadID string `json:"threadId"`
				Text     string `json:"text"`
			}
			if err := unmarshalArgs(args, &a); err != nil {
				return nil, err
			}
			if err := p.sendThread(c.ThreadID, a.ThreadID, a.Text); err != nil {
				return nil, err
			}
			return mcp.Text("Sent."), nil
		},
	}}
}

func unmarshalArgs(args json.RawMessage, v any) error {
	if len(args) == 0 || string(args) == "null" {
		return nil
	}
	return json.Unmarshal(args, v)
}

// listedThread is a thread as threads_list shows it.
type listedThread struct {
	ID          string `json:"id"`
	Name        string `json:"name"`
	Kind        string `json:"kind"`
	ProjectID   string `json:"projectId"`
	Project     string `json:"project"`
	You         bool   `json:"you,omitempty"`
	Running     bool   `json:"running"`
	AgentStatus string `json:"agentStatus,omitempty"`
	Goal        string `json:"goal,omitempty"`
	Processes   int    `json:"processes,omitempty"`
	Done        bool   `json:"done,omitempty"`
	Pinned      bool   `json:"pinned,omitempty"`
	Archived    bool   `json:"archived,omitempty"`
	Worktree    string `json:"worktree,omitempty"`
	Created     string `json:"created"`
	LastOpened  string `json:"lastOpened,omitempty"`
}

func (p *Plugin) listThreads(self, projectID string, archived bool) (*mcp.Result, error) {
	projects, err := p.h.Store().ListProjects()
	if err != nil {
		return nil, err
	}
	names := map[string]string{}
	for _, pr := range projects {
		names[pr.ID] = projectName(pr)
	}
	if projectID != "" && names[projectID] == "" {
		return nil, fmt.Errorf("no project %q (see projects_list)", projectID)
	}
	threads, err := p.h.Store().ListThreads(projectID)
	if err != nil {
		return nil, err
	}
	out := []listedThread{}
	for _, t := range threads {
		if t.ArchivedAt != nil && !archived {
			continue
		}
		if live, err := p.h.Threads().Live(t.ID); err == nil {
			t = live
		}
		lt := listedThread{
			ID: t.ID, Name: t.Name, Kind: t.Kind, ProjectID: t.ProjectID, Project: names[t.ProjectID],
			You: t.ID == self, Running: t.Running, AgentStatus: t.AgentStatus, Goal: t.Goal,
			Processes: t.Processes, Done: t.DoneAt != nil, Pinned: t.PinnedAt != nil,
			Archived: t.ArchivedAt != nil, Worktree: t.Worktree, Created: msTime(t.CreatedAt),
		}
		if t.LastOpenedAt != nil {
			lt.LastOpened = msTime(*t.LastOpenedAt)
		}
		out = append(out, lt)
	}
	return mcp.JSON(out)
}

func projectName(p protocol.Project) string {
	switch {
	case p.IsScratch:
		return "Scratch"
	case p.IsHome:
		return "Home"
	}
	return p.Name
}

func msTime(ms int64) string { return time.UnixMilli(ms).Format(time.RFC3339) }

// isAgent: the thread's kind is a coding agent's (claude, or one the agent
// view draws).
func (p *Plugin) isAgent(kind string) bool {
	if kind == protocol.ThreadClaude {
		return true
	}
	k, ok := p.h.Kind(kind)
	return ok && k.Thread && k.View == "agent"
}

func (p *Plugin) readThread(self, id string, limit int, tools bool) (string, error) {
	t, err := p.h.Threads().Live(id)
	if err != nil {
		return "", err
	}
	if t.ParentID != "" {
		return "", errors.New("that's a tab; read its thread instead")
	}
	var b strings.Builder
	fmt.Fprintf(&b, "Thread %q (%s", t.Name, t.Kind)
	if projects, err := p.h.Store().ListProjects(); err == nil {
		for _, pr := range projects {
			if pr.ID == t.ProjectID {
				fmt.Fprintf(&b, ", project %s", projectName(pr))
			}
		}
	}
	b.WriteString(")")
	if id == self {
		b.WriteString(", your own thread")
	}
	b.WriteString("\n")
	if wd, err := p.h.Threads().Workdir(id); err == nil {
		fmt.Fprintf(&b, "Works in: %s", wd.Path)
		if wd.Worktree {
			b.WriteString(" (a git worktree)")
		}
		b.WriteString("\n")
	}
	fmt.Fprintf(&b, "Status: %s\n\n", threadStatus(t))

	switch {
	case p.isAgent(t.Kind):
		agent, ok := plugin.Lookup[plugin.AgentService](p.h, plugin.ServiceAgent)
		if !ok {
			return "", errors.New("agent threads aren't available on this device")
		}
		if limit <= 0 {
			limit = readDefault
		}
		events, err := agent.Conversation(id, readEvents)
		if err != nil {
			return "", err
		}
		b.WriteString(transcript(events, min(limit, readMax), tools))
	case t.Kind == protocol.ThreadTerminal:
		term, ok := plugin.Lookup[plugin.TerminalService](p.h, plugin.ServiceTerminal)
		if !ok {
			return "", errors.New("terminals aren't available on this device")
		}
		if limit <= 0 {
			limit = termLines
		}
		out := lastLines(stripANSI(string(term.Scrollback(id))), min(limit, readMax*4))
		if strings.TrimSpace(out) == "" {
			b.WriteString("(no output: the shell isn't running, or has printed nothing)\n")
		} else {
			b.WriteString("Recent output:\n")
			b.WriteString(out)
		}
	default:
		return "", fmt.Errorf("a %s thread has nothing to read", t.Kind)
	}
	return b.String(), nil
}

func threadStatus(t protocol.Thread) string {
	var s []string
	switch {
	case t.ArchivedAt != nil:
		s = append(s, "archived")
	case t.AgentStatus != "":
		s = append(s, t.AgentStatus)
	case t.Running:
		s = append(s, "running")
	default:
		s = append(s, "stopped")
	}
	if t.DoneAt != nil {
		s = append(s, "marked done")
	}
	if t.Goal != "" {
		s = append(s, "goal "+t.Goal)
	}
	if t.Processes > 0 {
		s = append(s, fmt.Sprintf("%d processes running", t.Processes))
	}
	return strings.Join(s, ", ")
}

// transcript is an agent's log as text: the newest limit entries that fit
// in readChars, oldest first. Subagents' events and thinking are left out.
func transcript(events []json.RawMessage, limit int, tools bool) string {
	var entries []string
	for _, raw := range events {
		var ev protocol.AgentEvent
		if err := json.Unmarshal(raw, &ev); err != nil || ev.ParentID != "" {
			continue
		}
		text := strings.TrimSpace(ev.Text)
		var e string
		switch ev.Type {
		case "user":
			if text == "" {
				continue
			}
			who := "User"
			if ev.Via != "" {
				who += " (via " + ev.Via + ")"
			}
			e = who + ": " + text
		case "assistant":
			if text == "" {
				continue
			}
			e = "Agent: " + text
		case "tool":
			if !tools {
				continue
			}
			e = "→ " + ev.Name + " " + clip(compactJSON(ev.Input), readLine)
		case "toolResult":
			if !tools || !ev.IsError {
				continue
			}
			e = "  ✗ " + clip(strings.TrimSpace(ev.Output), readLine)
		case "files":
			var names []string
			for _, a := range ev.Attachments {
				names = append(names, a.Name)
			}
			e = "· shared " + strings.Join(names, ", ")
			if text != "" {
				e += ": " + text
			}
		case "turn":
			if ev.Status != "interrupted" && ev.Status != "error" {
				continue
			}
			e = "· turn " + ev.Status
			if text != "" {
				e += ": " + text
			}
		case "notice", "process":
			if text == "" {
				continue
			}
			e = "· " + clip(text, readLine)
		case "rewind":
			e = "· the conversation was rewound to before: " + clip(text, readLine)
		default:
			continue
		}
		entries = append(entries, e)
	}
	if len(entries) == 0 {
		return "(no conversation yet)\n"
	}
	first := max(0, len(entries)-limit)
	total := 0
	for i := len(entries) - 1; i >= first; i-- {
		if total += len(entries[i]) + 2; total > readChars {
			first = i + 1
			break
		}
	}
	var b strings.Builder
	if first > 0 {
		fmt.Fprintf(&b, "(%d earlier entries left out; raise limit to see more)\n\n", first)
	}
	b.WriteString(strings.Join(entries[first:], "\n\n"))
	b.WriteString("\n")
	return b.String()
}

func compactJSON(raw json.RawMessage) string {
	if len(raw) == 0 {
		return ""
	}
	var v any
	if err := json.Unmarshal(raw, &v); err != nil {
		return string(raw)
	}
	b, _ := json.Marshal(v)
	return string(b)
}

func clip(s string, n int) string {
	if r := []rune(s); len(r) > n {
		return string(r[:n]) + "…"
	}
	return s
}

var ansiRe = regexp.MustCompile(`\x1b\[[0-?]*[ -/]*[@-~]|\x1b\][^\x07\x1b]*(\x07|\x1b\\)|\x1b[@-Z\\-_]|\r`)

func stripANSI(s string) string { return ansiRe.ReplaceAllString(s, "") }

func lastLines(s string, n int) string {
	lines := strings.Split(strings.TrimRight(s, "\n "), "\n")
	if len(lines) > n {
		lines = lines[len(lines)-n:]
	}
	out := strings.Join(lines, "\n") + "\n"
	if len(out) > readChars {
		out = out[len(out)-readChars:]
	}
	return out
}

func (p *Plugin) sendThread(self, id, text string) error {
	if strings.TrimSpace(text) == "" {
		return errors.New("text is required")
	}
	if id == self {
		return errors.New("that's your own thread")
	}
	t, err := p.h.Threads().Get(id)
	if err != nil {
		return err
	}
	if t.ArchivedAt != nil {
		return errors.New("that thread is archived")
	}
	if !p.isAgent(t.Kind) {
		return fmt.Errorf("a %s thread can't be messaged", t.Kind)
	}
	agent, ok := plugin.Lookup[plugin.AgentService](p.h, plugin.ServiceAgent)
	if !ok {
		return errors.New("agent threads aren't available on this device")
	}
	from := "another thread"
	if f, err := p.h.Threads().Get(self); err == nil {
		from = fmt.Sprintf("the thread %q (id %s)", f.Name, f.ID)
	}
	return agent.Send(id, fmt.Sprintf("[Message from %s, sent with thread_send]\n\n%s", from, text))
}
