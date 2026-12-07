package plugin

import (
	"context"
	"encoding/json"
	"fmt"
	"time"

	"github.com/conner-replogle/everywhere/daemon/internal/protocol"
)

// Services plugins export for each other, by name. They're interfaces here,
// not the exporting plugin's types, so a plugin depends on what it uses and
// not on how another plugin is built.
const (
	ServiceAgent    = "agent"
	ServiceTerminal = "terminal"
	ServiceDesktop  = "desktop"
	ServiceClone    = "clone"
	ServiceSudo     = "sudo"
)

// AgentService is the agent (Claude Code) plugin's, for plugins that talk to
// a thread's claude or put things in its timeline.
type AgentService interface {
	// Notify tells a thread's claude about an event (a process's): wake
	// starts a turn now (resuming claude if it stopped); otherwise it waits
	// for the next prompt. text is shown in the timeline, prompt sent to claude.
	Notify(threadID, name, text, prompt string, wake bool)
	// Send sends a prompt, as the user would.
	Send(threadID, text string) error
	// MarkDone marks the thread done when its turn completes (afterTurn) or now.
	MarkDone(threadID string) (afterTurn bool, err error)
	// Goal is the thread's goal (goal mode), or nil.
	Goal(threadID string) (*protocol.AgentGoal, error)
	// GoalStatus is the status of the thread's goal, or "".
	GoalStatus(threadID string) string
	// UpdateGoal reports the goal complete, blocked or waiting, for the
	// thread's agent, and returns what to tell it. processes: some process
	// of the thread's runs (to wait on).
	UpdateGoal(threadID, status, reason string, processes bool) (string, error)
	// ScheduleWake wakes the thread's agent after in, for reason (0
	// cancels its wake), and returns when.
	ScheduleWake(threadID string, in time.Duration, reason string) (time.Time, error)
	// ShareFiles copies files into the thread's chat.
	ShareFiles(threadID, caption string, paths []string) ([]protocol.AgentAttachment, error)
	// Status reports whether the thread's claude runs, and its status.
	Status(threadID string) (running bool, status string)
	// Conversation is the thread's log, oldest first (up to limit events).
	Conversation(threadID string, limit int) ([]json.RawMessage, error)
	// Ask puts a question to the thread's user while its agent runs, shown
	// with the agent's own prompts as a pending request of a.Kind (which the
	// app must know how to draw). It returns their answer, or an error when
	// ctx ends, the agent stops or the thread closes first.
	Ask(ctx context.Context, threadID string, a AgentAsk) (AgentAnswer, error)
	// AddAgent adds a coding agent that speaks the Agent Client Protocol:
	// threads of its kind run it, drawn by the agent view. The kind is the
	// caller's (h is the caller's host); remove stops its threads and
	// forgets it, for when the caller stops.
	AddAgent(h Host, a AgentDef) (remove func())
}

// AgentAsk is a plugin's question for a thread's user.
type AgentAsk struct {
	// Kind is the pending request's kind, like "sudo"; not one of the
	// agent's own (tool, question, plan).
	Kind string
	// Input is what the app shows, kept in the thread's log with the answer.
	Input json.RawMessage
	// NeedsSecret: allowing takes something the user types (a password).
	NeedsSecret bool
}

// AgentAnswer is the user's answer to an AgentAsk.
type AgentAnswer struct {
	Decision string // allow | deny
	Message  string // deny: the user's reason, if they gave one
	// Secret is what the user typed, for the asking plugin only: it isn't
	// logged or kept anywhere.
	Secret string
}

// AgentDef is a coding agent another plugin adds.
type AgentDef struct {
	// Kind is its threads' kind.
	Kind  string
	Title string
	// Icon is its logo, a data: URL.
	Icon string
	// Command runs it as an ACP agent (in the thread's directory).
	Command []string
}

// TerminalService is the terminal plugin's.
type TerminalService interface {
	// Type types input into a terminal thread's shell (starting it at
	// cols×rows if it isn't running), without the writer role.
	Type(threadID string, input []byte, cols, rows uint16) error
	// Scrollback is the shell's recent output.
	Scrollback(threadID string) []byte
}

// SudoService is the sudo plugin's.
type SudoService interface {
	// Usable: an agent's sudo asks the user in the app here.
	Usable() bool
}

// DesktopService is the desktop plugin's.
type DesktopService interface {
	// Usable: remote desktop is enabled at the device and works here.
	Usable() bool
}

// CloneService is the clone plugin's.
type CloneService interface {
	// Clone creates a project at path (missing or empty) and clones remote
	// into it with the device's own git credentials, as projects.clone
	// does; done gets the clone's result.
	Clone(remote, path, name string) (p protocol.Project, done <-chan error, err error)
}

// Lookup finds a service of type T exported under name.
func Lookup[T any](h Host, name string) (T, bool) {
	var zero T
	v, ok := h.Service(name)
	if !ok {
		return zero, false
	}
	t, ok := v.(T)
	return t, ok
}

// MustLookup is Lookup for a service a plugin Requires; its absence is a
// bug in the start order.
func MustLookup[T any](h Host, name string) T {
	t, ok := Lookup[T](h, name)
	if !ok {
		panic(fmt.Sprintf("plugin %s: service %q missing", h.ID(), name))
	}
	return t
}
