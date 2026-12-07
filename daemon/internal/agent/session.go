package agent

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strings"
	"sync/atomic"
	"time"

	"github.com/conner-replogle/everywhere/daemon/internal/claude"
	"github.com/conner-replogle/everywhere/daemon/internal/gitx"
	"github.com/conner-replogle/everywhere/daemon/internal/harness"
	"github.com/conner-replogle/everywhere/daemon/internal/protocol"
	"github.com/conner-replogle/everywhere/daemon/internal/store"
)

const (
	statusStopped  = "stopped"
	statusStarting = "starting"
	statusIdle     = "idle"
	statusWorking  = "working"
	statusWaiting  = "waiting"
	statusError    = "error"

	replayLimit    = 5000
	startTimeout   = time.Minute
	controlTimeout = 5 * time.Second
	maxOutputBytes = 32 << 10 // per tool result
	maxInputBytes  = 64 << 10 // per tool input
	maxInputString = 16 << 10 // per string inside an oversized tool input
	maxTitleRunes  = 60
	titleTimeout   = 30 * time.Second
	// A first prompt shorter than this rarely says what the thread is about
	// ("fix this"), so it's named again once claude has replied.
	vagueWords = 6
	// How much of the first prompt and reply a renaming sees.
	maxTitleContext = 4000

	workspaceLocal    = "local"
	workspaceWorktree = "worktree"

	// What a turn interrupted by a daemon update is continued with, as in
	// t3code.
	continuePrompt = "Continue where you left off."
)

var (
	permissionModes = []string{"default", "acceptEdits", "plan", "auto", "bypassPermissions"}
	effortLevels    = []string{"low", "medium", "high", "xhigh", "max"}
	// defaultThreadName matches names the store generates, which a first
	// prompt replaces.
	defaultThreadName = regexp.MustCompile(`^[a-z][a-z0-9-]* \d+$`)
)

type published struct {
	running bool
	status  string
	goal    string // the goal's status, or ""
}

// session is one claude thread. Everything below the channels is owned by
// the run goroutine; other goroutines reach it through do.
type session struct {
	m        *Manager
	threadID string
	// agent is the agent the thread runs through a harness; nil for claude.
	agent *harness.Agent
	// recapping: the turn in progress is only a /recap, shown as a quiet
	// background task (the thread stays idle to everyone else).
	recapping bool
	cmds      chan func()
	quit      chan struct{}
	exited    chan struct{}
	pub       atomic.Pointer[published]

	proc        process
	procMsgs    <-chan claude.Message
	releaseArgs func() // from Manager.ThreadArgs, for the running process
	// The claude build the running process is (see Manager.noteBuild), and
	// its version.
	procBuild   string
	procVersion string
	procAuth    int  // the sign-in it started under (Manager.authGeneration)
	authFailed  bool // claude's credentials were refused this turn
	// refreshBusy: this turn lost the race to renew claude's sign-in, and is
	// retried by refreshRetry after refreshRetries tries so far.
	refreshBusy    bool
	refreshRetries int
	refreshRetry   *time.Timer
	clients        map[Client]bool
	state          protocol.AgentState
	streamBufs     map[string]*strings.Builder
	pending        map[string]*claude.PermissionRequest
	asks           map[string]*pendingAsk // plugins' questions waiting for the user (ask.go)
	turnActive     bool
	interrupted    bool // the user stopped the current turn
	// doneAfterTurn: the agent called thread_done; the thread is done if
	// this turn completes and no prompt joined it.
	doneAfterTurn bool
	stopping      bool // we're closing the process on purpose
	msgID         string
	idle          *time.Timer
	titled        bool
	// autoName is the name the daemon gave the thread, while it has it. A
	// generated title only replaces this, never a name the user chose.
	autoName string
	// refineTitle is the first prompt, while the thread should be named
	// again when its first turn ends.
	refineTitle string
	titleGen    int    // bumped per title request, so only the latest applies
	firstReply  string // claude's last top-level text in the current turn
	// held are process events waiting for the next prompt.
	held []string
	// goalTimer starts the goal's next turn (see goal.go); turnTools counts
	// the current turn's tool calls, and goalNotify, if set, is the push
	// notification kind its end sends in place of done.
	goalTimer  *time.Timer
	turnTools  int
	goalNotify string
	// wakeTimer fires state.Wake.
	wakeTimer *time.Timer
}

func newSession(m *Manager, threadID string, a store.AgentThread) *session {
	var usage *protocol.AgentContext
	if a.Context != nil {
		usage = new(protocol.AgentContext)
		if json.Unmarshal(a.Context, usage) != nil {
			usage = nil
		}
	}
	s := &session{
		m:        m,
		threadID: threadID,
		cmds:     make(chan func(), 64),
		quit:     make(chan struct{}),
		exited:   make(chan struct{}),
		clients:  map[Client]bool{},
		pending:  map[string]*claude.PermissionRequest{},
		asks:     map[string]*pendingAsk{},
		state: protocol.AgentState{
			Status:         statusStopped,
			SessionID:      a.SessionID,
			Model:          a.Model,
			PermissionMode: a.PermissionMode,
			Pending:        []protocol.AgentRequest{},
			Streaming:      []protocol.AgentStreaming{},
			Workspace: protocol.AgentWorkspace{
				Mode:       a.Workspace,
				BaseBranch: a.BaseBranch,
				Path:       a.Worktree,
				Branch:     a.Branch,
				Locked:     a.SessionID != "" || a.Worktree != "",
			},
			Context:  usage,
			Effort:   a.Effort,
			Thinking: a.Thinking,
			Goal:     loadGoal(a.Goal),
			Wake:     loadWake(a.Wake),
		},
	}
	if agent, ok := harness.ByKind(a.Kind); ok {
		s.agent = &agent
		s.state.Harness = &protocol.AgentHarness{Kind: agent.Kind, Title: agent.Title}
		s.state.Models, s.state.Commands = []protocol.AgentModel{}, []protocol.AgentCommand{}
		// An agent's modes are known once it starts, or from the last of its
		// kind that did. A mode it doesn't have (claude's, kept for a thread
		// from before agents' threads had their own) isn't shown.
		if c, ok := m.agentConfigLocked(agent.Kind); ok { // newSession runs with m.mu held
			if !offersMode(c.Modes, s.state.PermissionMode) {
				s.state.PermissionMode = ""
			}
			s.applyAgentConfig(c)
		}
	}
	s.pub.Store(&published{status: statusStopped, goal: goalStatus(s.state.Goal)})
	s.armWake()
	return s
}

// name is the agent's name, for messages.
func (s *session) name() string {
	if s.agent != nil {
		return s.agent.Title
	}
	return "Claude"
}

// do runs f on the session goroutine. It's dropped if the session has
// stopped.
func (s *session) do(f func()) {
	select {
	case s.cmds <- f:
	case <-s.exited:
	}
}

// call runs f on the session goroutine and waits for it.
func (s *session) call(f func()) {
	done := make(chan struct{})
	s.do(func() {
		defer close(done)
		f()
	})
	select {
	case <-done:
	case <-s.exited:
	}
}

func (s *session) stop() {
	close(s.quit)
	<-s.exited
}

func (s *session) run() {
	defer close(s.exited)
	for {
		var idle <-chan time.Time
		if s.idle != nil {
			idle = s.idle.C
		}
		select {
		case f := <-s.cmds:
			f()
		case msg, ok := <-s.procMsgs:
			if ok {
				s.handleMessage(msg)
			} else {
				s.onExit()
			}
		case <-idle:
			s.idle = nil
			if s.proc != nil && s.state.Status == statusIdle {
				slog.Info("stopping idle claude", "thread", s.threadID)
				s.closeProc()
			}
		case <-s.quit:
			s.cancelGoalTimer()
			if s.wakeTimer != nil {
				s.wakeTimer.Stop()
			}
			if s.proc != nil {
				s.closeProc()
				for range s.procMsgs {
				}
				s.release()
			}
			for c := range s.clients {
				c.Send(errorMsg("this thread was closed"))
			}
			return
		}
	}
}

// --- client requests --------------------------------------------------------

func (s *session) attach(c Client, afterSeq int64, limit int) {
	events, truncated, err := s.m.store.AgentEvents(s.threadID, afterSeq, 0, pageLimit(limit))
	if err != nil {
		c.Send(errorMsg(err.Error()))
		return
	}
	for _, e := range events {
		c.Send(protocol.AgentEventMsg{T: "event", Seq: e.Seq, At: e.At, Event: e.Event})
	}
	c.Send(protocol.AgentSyncedMsg{T: "synced", Truncated: truncated})
	c.Send(s.stateMsg())
	s.clients[c] = true
}

// history sends the page of events before beforeSeq to c alone.
func (s *session) history(c Client, beforeSeq int64, limit int) {
	events, more, err := s.m.store.AgentEvents(s.threadID, 0, beforeSeq, pageLimit(limit))
	if err != nil {
		c.Send(errorMsg(err.Error()))
		return
	}
	msg := protocol.AgentHistoryMsg{T: "history", Events: make([]protocol.AgentLoggedEvent, len(events)), More: more}
	for i, e := range events {
		msg.Events[i] = protocol.AgentLoggedEvent{Seq: e.Seq, At: e.At, Event: e.Event}
	}
	c.Send(msg)
}

// pageLimit caps a client's requested page size; 0 asks for the most.
func pageLimit(limit int) int {
	if limit <= 0 || limit > replayLimit {
		return replayLimit
	}
	return limit
}

func (s *session) handle(c Client, msg protocol.AgentClientMsg) {
	var err error
	switch msg.T {
	case "history":
		// Only reads the log: nothing changed for other clients.
		s.history(c, msg.BeforeSeq, msg.Limit)
		return
	case "send":
		s.refreshRetries = 0 // the user's prompt gets retries of its own
		err = s.send(msg.Text, msg.Attachments, msg.Via)
	case "interrupt":
		s.interrupt()
	case "restart":
		err = s.restart()
	case "respond":
		err = s.respond(msg)
	case "setMode":
		err = s.setMode(msg.Mode)
	case "setModel":
		err = s.setModel(msg.Model)
	case "setWorkspace":
		err = s.setWorkspace(msg.Workspace, msg.BaseBranch)
	case "setEffort":
		err = s.setEffort(msg.Effort)
	case "rewind":
		err = s.rewind(msg.ID, msg.Files)
	case "setThinking":
		if msg.Thinking == nil {
			err = errors.New("setThinking needs thinking")
		} else {
			err = s.setThinking(*msg.Thinking)
		}
	case "goal":
		err = s.goalCommand(msg.Action, msg.Text, msg.MaxTurns)
	case "cancelWake":
		s.setWake(nil)
	default:
		err = fmt.Errorf("unknown request %q", msg.T)
	}
	if err != nil {
		c.Send(errorMsg(err.Error()))
	}
	s.changed()
}

// via names the connected agent that sent it, if one did.
func (s *session) send(text string, attachmentIDs []string, via string) error {
	text = strings.TrimSpace(text)
	if text == "" && len(attachmentIDs) == 0 {
		return nil
	}
	if len(attachmentIDs) == 0 {
		if ok, err := s.goalSlashCommand(text); ok {
			return err
		}
	}
	files, err := s.m.attachments.resolve(s.threadID, attachmentIDs)
	if err != nil {
		return err
	}
	// Decided before claude starts, so starting it is quiet too; a real
	// prompt joining the turn makes it a real turn.
	s.recapping = !s.turnActive && text == recapPrompt && len(files) == 0
	s.state.Recapping = s.recapping
	if err := s.ensureProc(); err != nil {
		s.recapping, s.state.Recapping = false, false
		return err
	}
	content, err := promptContent(text, files)
	if err != nil {
		return err
	}
	// A /recap must stay a slash command, so held events wait for a real prompt.
	sentHeld := !s.recapping && len(s.held) > 0
	if sentHeld {
		content = append(s.heldBlocks(), content...)
	}
	id := newUUID()
	if !s.turnActive {
		s.beginTurn()
	} else if !s.recapping {
		s.doneAfterTurn = false // a new ask: the work isn't done
	}
	ev := protocol.AgentEvent{Type: "user", ID: id, Text: text, Via: via}
	for _, f := range files {
		ev.Attachments = append(ev.Attachments, f.AgentAttachment)
	}
	s.emit(ev)
	s.changed()
	err = s.proc.Send(claude.UserMessage{UUID: id, Content: content})
	if err == nil {
		if sentHeld {
			s.held = nil
		}
		s.maybeTitle(text, files)
		if !s.recapping {
			if err := s.m.store.TouchThread(s.threadID); err != nil {
				slog.Warn("touch thread", "thread", s.threadID, "err", err)
			}
			s.m.onChange()
		}
	}
	return err
}

// processEvent tells claude about something one of the thread's processes
// did. One it asked for (wake) joins the turn in progress (claude reads it
// after the next tool result) or starts one. Anything else waits for the
// next prompt: sent during a turn, it could arrive as the turn ends and
// start one of its own.
func (s *session) processEvent(name, text, prompt string, wake bool) {
	// Status says how claude hears of it: in this turn, in a new one, or with
	// the next prompt.
	status := "held"
	switch {
	case wake && s.turnActive && s.proc != nil:
		status = "turn"
	case wake:
		status = "wake"
	}
	s.emit(protocol.AgentEvent{Type: "process", Name: name, Text: text, Status: status})
	switch status {
	case "turn":
		if err := s.proc.Send(claude.UserMessage{Content: []claude.ContentBlock{claude.Text(prompt)}}); err != nil {
			slog.Warn("sending process event", "thread", s.threadID, "err", err)
			s.held = append(s.held, prompt)
		}
	case "wake":
		s.held = append(s.held, prompt)
		if err := s.ensureProc(); err != nil {
			s.emit(protocol.AgentEvent{Type: "notice", Text: "Couldn't start claude for a process event: " + err.Error()})
			break
		}
		s.beginTurn()
		if err := s.proc.Send(claude.UserMessage{Content: s.heldBlocks()}); err != nil {
			slog.Warn("sending process event", "thread", s.threadID, "err", err)
			break
		}
		s.held = nil
	default:
		s.held = append(s.held, prompt)
	}
	s.changed()
}

// heldBlocks are the held process events as prompt content.
func (s *session) heldBlocks() []claude.ContentBlock {
	blocks := make([]claude.ContentBlock, 0, len(s.held))
	for _, h := range s.held {
		blocks = append(blocks, claude.Text(h))
	}
	return blocks
}

// continueTurn restarts a turn that a daemon update interrupted.
func (s *session) continueTurn() {
	if err := s.ensureProc(); err != nil {
		s.emit(protocol.AgentEvent{Type: "notice", Text: "Couldn't continue after the daemon update: " + err.Error()})
		s.changed()
		return
	}
	if !s.turnActive {
		s.beginTurn()
	}
	s.emit(protocol.AgentEvent{Type: "notice", Text: "Continuing after the daemon update"})
	if err := s.proc.Send(claude.UserMessage{Content: []claude.ContentBlock{claude.Text(continuePrompt)}}); err != nil {
		slog.Warn("continuing claude turn", "thread", s.threadID, "err", err)
	}
	s.changed()
}

func (s *session) ensureProc() error {
	if s.proc != nil && s.stopping && !s.turnActive {
		// It's on its way out between turns (for a new build, sign-in or
		// key, or idle): a prompt now goes to the one that follows it, not
		// to it as it ends.
		for range s.procMsgs {
		}
		s.onExit()
	}
	if s.proc != nil {
		return nil
	}
	a, err := s.m.store.AgentThread(s.threadID)
	if err != nil {
		return err
	}
	s.state.Status, s.state.Error = statusStarting, ""
	s.changed()

	ctx, cancel := context.WithTimeout(context.Background(), startTimeout)
	defer cancel()
	fail := func(err error) error {
		s.state.Status, s.state.Error = statusError, err.Error()
		return err
	}
	dir, err := s.workdir(ctx, a)
	if err != nil {
		return fail(err)
	}
	attachDir, err := s.m.attachments.dir(s.threadID)
	if err != nil {
		return fail(err)
	}
	if s.agent != nil {
		return s.startAgent(ctx, a, dir, fail)
	}
	var extra Launch
	if s.m.ThreadArgs != nil {
		// Without them claude still works, just without the daemon's tools.
		if extra, s.releaseArgs, err = s.m.ThreadArgs(s.threadID, a.ProjectID); err != nil {
			slog.Warn("preparing claude's extra flags", "thread", s.threadID, "err", err)
			extra, s.releaseArgs = Launch{}, nil
		}
	}
	p, err := s.m.start(ctx, claude.Options{
		Dir:            dir,
		Model:          a.Model,
		PermissionMode: a.PermissionMode,
		Resume:         a.SessionID,
		ResumeAt:       a.ResumeAt,
		// The fork's id arrives with the init message, which clears ResumeAt.
		ForkSession:       a.ResumeAt != "",
		FileCheckpointing: true,                // for rewinds that restore files
		AddDirs:           []string{attachDir}, // so claude can read attached files
		Settings:          sessionSettings(a.Effort, a.Thinking),
		// Predicted next prompts, shown as a hint in the composer.
		PromptSuggestions: true,
		Args:              extra.Args,
		Env:               extra.Env, // over the login environment (threadEnv)
	})
	if err != nil {
		s.release()
		return fail(err)
	}
	s.proc, s.procMsgs = p, p.Messages()
	s.procBuild, s.procVersion = s.m.currentBuild()
	s.procAuth = s.m.authGeneration()
	s.m.noteInit(p.Init())
	s.state.Status = statusIdle
	s.state.Workspace.Locked = true
	s.refreshContext()
	s.refreshLimits()
	return nil
}

// sessionSettings is the flag-settings layer a thread starts with.
func sessionSettings(effort string, thinking bool) map[string]any {
	settings := map[string]any{}
	if effort != "" {
		settings["effortLevel"] = effort
	}
	if !thinking {
		settings["alwaysThinkingEnabled"] = false
	}
	return settings
}

// refreshLimits asks claude for the plan's usage windows, so they show
// before the first turn reports them.
func (s *session) refreshLimits() {
	if s.agent != nil {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), controlTimeout)
	defer cancel()
	if u, err := s.proc.Usage(ctx); err == nil {
		s.m.setLimits(limitsFromUsage(u))
	}
}

func (s *session) setEffort(effort string) error {
	if s.agent != nil {
		return fmt.Errorf("%s has no effort setting", s.agent.Title)
	}
	if effort != "" && !slices.Contains(effortLevels, effort) {
		return fmt.Errorf("unknown effort %q", effort)
	}
	if s.proc != nil {
		ctx, cancel := context.WithTimeout(context.Background(), controlTimeout)
		defer cancel()
		var v any = effort
		if effort == "" {
			v = nil // back to the model's default
		}
		if err := s.proc.ApplyFlagSettings(ctx, map[string]any{"effortLevel": v}); err != nil {
			return err
		}
	}
	if err := s.m.store.SetAgentEffort(s.threadID, effort); err != nil {
		return err
	}
	s.state.Effort = effort
	return nil
}

func (s *session) setThinking(on bool) error {
	if s.agent != nil {
		return fmt.Errorf("%s has no thinking setting", s.agent.Title)
	}
	if s.proc != nil {
		ctx, cancel := context.WithTimeout(context.Background(), controlTimeout)
		defer cancel()
		if err := s.proc.ApplyFlagSettings(ctx, map[string]any{"alwaysThinkingEnabled": on}); err != nil {
			return err
		}
	}
	if err := s.m.store.SetAgentThinking(s.threadID, on); err != nil {
		return err
	}
	s.state.Thinking = on
	return nil
}

// workdir is where claude runs: the project directory, or the thread's
// worktree, which the first start creates.
func (s *session) workdir(ctx context.Context, a store.AgentThread) (string, error) {
	if a.Workspace != workspaceWorktree {
		return a.Dir, nil
	}
	// The project may be a subdirectory of its repository; run in the same
	// subdirectory of the worktree.
	prefix, err := gitx.Prefix(ctx, a.Dir)
	if err != nil {
		return "", fmt.Errorf("worktree mode needs a git repository: %w", err)
	}
	if a.Worktree != "" {
		if err := gitx.EnsureWorktree(ctx, a.Dir, a.Worktree, a.Branch); err != nil {
			return "", err
		}
		return filepath.Join(a.Worktree, prefix), nil
	}
	base := a.BaseBranch
	if base == "" {
		base = gitx.CurrentBranch(ctx, a.Dir)
	}
	if base == "" {
		base = "HEAD"
	}
	path := filepath.Join(s.m.WorktreeDir, filepath.Base(a.Dir)+"-"+a.ProjectID, s.threadID)
	branch := "everywhere/" + s.threadID
	if err := gitx.AddWorktree(ctx, a.Dir, path, branch, base); err != nil {
		return "", err
	}
	if err := s.m.store.SetAgentWorktree(s.threadID, path, branch); err != nil {
		return "", err
	}
	s.state.Workspace.Path, s.state.Workspace.Branch = path, branch
	s.emit(protocol.AgentEvent{Type: "notice", Text: fmt.Sprintf("Working in a new worktree on branch %s, from %s", branch, base)})
	return filepath.Join(path, prefix), nil
}

func (s *session) setWorkspace(mode, baseBranch string) error {
	if s.state.Workspace.Locked {
		return errors.New("the workspace can't change once the thread has started")
	}
	switch mode {
	case workspaceLocal:
		baseBranch = ""
	case workspaceWorktree:
		a, err := s.m.store.AgentThread(s.threadID)
		if err != nil {
			return err
		}
		ctx, cancel := context.WithTimeout(context.Background(), controlTimeout)
		defer cancel()
		if !gitx.IsRepo(ctx, a.Dir) {
			return errors.New("worktrees need the project to be a git repository")
		}
	default:
		return fmt.Errorf("unknown workspace %q", mode)
	}
	if err := s.m.store.SetAgentWorkspace(s.threadID, mode, baseBranch); err != nil {
		return err
	}
	s.state.Workspace.Mode, s.state.Workspace.BaseBranch = mode, baseBranch
	return nil
}

// refreshContext asks claude how full the context window is.
func (s *session) refreshContext() {
	if s.proc == nil {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), controlTimeout)
	defer cancel()
	u, err := s.proc.ContextUsage(ctx)
	if err != nil {
		slog.Debug("claude context usage", "thread", s.threadID, "err", err)
		return
	}
	s.setContext(u.TotalTokens, u.MaxTokens)
	if raw, err := json.Marshal(s.state.Context); err == nil {
		if err := s.m.store.SetAgentContext(s.threadID, raw); err != nil {
			slog.Warn("saving context usage", "thread", s.threadID, "err", err)
		}
	}
}

func (s *session) setContext(used, max int) {
	if max <= 0 {
		return
	}
	s.state.Context = &protocol.AgentContext{
		Used: used, Max: max, Percentage: float64(used) * 100 / float64(max), UpdatedAt: time.Now().UnixMilli(),
	}
}

func (s *session) interrupt() {
	if s.proc == nil || !s.turnActive {
		return
	}
	s.interrupted = true
	ctx, cancel := context.WithTimeout(context.Background(), controlTimeout)
	defer cancel()
	if err := s.proc.Interrupt(ctx); err != nil {
		// A stuck CLI; the next prompt resumes the conversation.
		slog.Warn("claude interrupt failed, stopping it", "thread", s.threadID, "err", err)
		s.closeProc()
	}
}

// restart stops the thread's process, ending any turn in progress, and
// starts a new one on the same conversation: for a stuck process, or to
// pick up changed settings, MCP servers or a new claude build.
func (s *session) restart() error {
	if s.proc != nil {
		s.stopProc()
	}
	if err := s.ensureProc(); err != nil {
		return err
	}
	s.emit(protocol.AgentEvent{Type: "notice", Text: "Restarted " + s.name()})
	return nil
}

// rewind rolls the conversation back to before the prompt with event id
// id, and with files, the files claude edited since. The conversation is cut
// by forking claude's session just before the prompt on its next start;
// the log loses the prompt and everything after it.
func (s *session) rewind(id string, files bool) error {
	if s.agent != nil {
		return fmt.Errorf("%s threads can't be rolled back", s.agent.Title)
	}
	if s.turnActive {
		return errors.New("stop claude before rolling back")
	}
	promptSeq, err := s.m.store.AgentPromptSeq(s.threadID, id)
	if err != nil {
		return fmt.Errorf("that message can't be rolled back to: %w", err)
	}
	var at string
	if s.state.SessionID != "" {
		if at, err = s.m.forkPoint(s.state.SessionID, id); err != nil {
			return fmt.Errorf("finding the message in claude's transcript: %w", err)
		}
	}
	restored := 0
	if files {
		if restored, err = s.rewindFiles(id); err != nil {
			return err
		}
	}
	// The running process holds the whole conversation; the next prompt
	// starts one on the fork.
	if s.proc != nil {
		s.stopProc()
	}
	if at == "" {
		// The prompt started the conversation: start a new one.
		err = s.m.store.SetAgentSessionID(s.threadID, "")
		s.state.SessionID = ""
	} else {
		err = s.m.store.SetAgentResumeAt(s.threadID, at)
	}
	if err != nil {
		return err
	}

	// The prompt's text, and the turn it started if it did.
	var text string
	fromSeq := promptSeq
	events, _, _ := s.m.store.AgentEvents(s.threadID, promptSeq-2, promptSeq+1, 2)
	for _, e := range events {
		var ev protocol.AgentEvent
		if json.Unmarshal(e.Event, &ev) != nil {
			continue
		}
		if e.Seq == promptSeq {
			text = ev.Text
		} else if ev.Type == "turn" && ev.Status == "started" {
			fromSeq = e.Seq
		}
	}
	// Logged before the cut, so seqs keep counting up from it.
	toSeq := s.emit(protocol.AgentEvent{Type: "rewind", ID: id, Text: text, FromSeq: fromSeq, FilesRestored: restored})
	if toSeq > 0 {
		if err := s.m.store.DeleteAgentEvents(s.threadID, fromSeq, toSeq); err != nil {
			slog.Warn("removing rolled back events", "thread", s.threadID, "err", err)
		}
	}
	s.state.Suggestion = ""
	return nil
}

// rewindFiles restores the files claude edited since prompt id and returns
// how many changed. It checks with a dry run first, so nothing is touched
// when claude can't restore them all.
func (s *session) rewindFiles(id string) (int, error) {
	if err := s.ensureProc(); err != nil {
		return 0, err
	}
	ctx, cancel := context.WithTimeout(context.Background(), controlTimeout)
	defer cancel()
	r, err := s.proc.RewindFiles(ctx, id, true)
	if err == nil && !r.CanRewind {
		msg := r.Error
		if msg == "" {
			msg = "claude has no checkpoint for that message"
		}
		err = errors.New(msg)
	}
	if err != nil {
		return 0, fmt.Errorf("couldn't restore files: %w", err)
	}
	// Only a dry run reports what changes.
	n := len(r.FilesChanged)
	if n == 0 {
		return 0, nil
	}
	if r, err = s.proc.RewindFiles(ctx, id, false); err == nil && !r.CanRewind {
		err = errors.New(r.Error)
	}
	if err != nil {
		return 0, fmt.Errorf("couldn't restore files: %w", err)
	}
	return n, nil
}

// stopProc closes the process and handles what it still had to say.
func (s *session) stopProc() {
	s.closeProc()
	for msg := range s.procMsgs {
		s.handleMessage(msg)
	}
	s.onExit()
}

func (s *session) respond(msg protocol.AgentClientMsg) error {
	if s.asks[msg.RequestID] != nil {
		return s.respondAsk(msg.RequestID, msg)
	}
	req := s.pending[msg.RequestID]
	if req == nil {
		return fmt.Errorf("that request is no longer waiting for an answer")
	}
	kind := requestKind(req.ToolName)
	var res claude.PermissionResult
	switch msg.Decision {
	case "allow", "allowSession":
		res = claude.Allow()
		if kind == "question" {
			res.UpdatedInput = withAnswers(req.Input, msg.Answers)
		}
		if msg.Decision == "allowSession" {
			res.UpdatedPermissions = req.Suggestions
		}
	case "deny":
		res = claude.Deny(msg.Message)
	default:
		return fmt.Errorf("unknown decision %q", msg.Decision)
	}
	if err := s.proc.Respond(req, res); err != nil {
		return err
	}
	s.resolve(req.ID, protocol.AgentEvent{Decision: msg.Decision, Answers: msg.Answers, Text: msg.Message})

	// Approving a plan leaves plan mode, into whatever mode the approval
	// picked.
	if res.Behavior == "allow" {
		if mode := setModeIn(res.UpdatedPermissions); mode != "" {
			s.notePermissionMode(mode)
		} else if kind == "plan" && s.state.PermissionMode == "plan" {
			s.notePermissionMode("default")
		}
	}
	return nil
}

// ValidPermissionMode reports whether claude knows mode.
func ValidPermissionMode(mode string) bool { return slices.Contains(permissionModes, mode) }

func (s *session) setMode(mode string) error {
	if s.agent != nil {
		if !slices.ContainsFunc(s.state.Modes, func(m protocol.AgentMode) bool { return m.Value == mode }) {
			return fmt.Errorf("%s has no mode %q", s.agent.Title, mode)
		}
	} else if !ValidPermissionMode(mode) {
		return fmt.Errorf("unknown permission mode %q", mode)
	}
	if s.proc != nil {
		ctx, cancel := context.WithTimeout(context.Background(), controlTimeout)
		defer cancel()
		if err := s.proc.SetPermissionMode(ctx, mode); err != nil {
			return err
		}
	}
	s.notePermissionMode(mode)
	return nil
}

func (s *session) setModel(model string) error {
	if s.proc != nil {
		ctx, cancel := context.WithTimeout(context.Background(), controlTimeout)
		defer cancel()
		m := model
		if m == "" {
			m = "default"
		}
		if err := s.proc.SetModel(ctx, m); err != nil {
			return err
		}
	}
	if err := s.m.store.SetAgentModel(s.threadID, model); err != nil {
		return err
	}
	s.state.Model = model
	return nil
}

func (s *session) notePermissionMode(mode string) {
	s.state.PermissionMode = mode
	if err := s.m.store.SetAgentPermissionMode(s.threadID, mode); err != nil {
		slog.Warn("saving permission mode", "thread", s.threadID, "err", err)
	}
}

// maybeTitle names a new thread after its first prompt, unless the user
// already renamed it: at once after the prompt's first line, then with
// the title claude generates for it.
func (s *session) maybeTitle(text string, files []storedAttachment) {
	if s.titled {
		return
	}
	s.titled = true
	t, err := s.m.store.GetThread(s.threadID)
	if err != nil || !defaultThreadName.MatchString(t.Name) {
		return
	}
	title, _, _ := strings.Cut(strings.TrimSpace(text), "\n")
	if title == "" && len(files) > 0 {
		title = files[0].Name
	}
	if title == "" {
		return
	}
	if r := []rune(title); len(r) > maxTitleRunes {
		title = strings.TrimSpace(string(r[:maxTitleRunes-1])) + "…"
	}
	s.autoName = t.Name
	s.setAutoName(title)

	desc := text
	if len(files) > 0 {
		names := make([]string, len(files))
		for i, f := range files {
			names[i] = f.Name
		}
		desc = strings.TrimSpace(desc + "\n\nAttached: " + strings.Join(names, ", "))
	}
	if len(strings.Fields(text)) < vagueWords {
		s.refineTitle = desc
	}
	s.generateTitle(desc, true, func() { s.refineTitle = desc })
}

// generateTitle asks claude for a title off the session goroutine and
// applies it if nothing newer was asked for; failed runs if it gave none.
func (s *session) generateTitle(desc string, persist bool, failed func()) {
	proc := s.proc
	if proc == nil || s.autoName == "" {
		return
	}
	s.titleGen++
	gen := s.titleGen
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), titleTimeout)
		defer cancel()
		title, err := proc.GenerateTitle(ctx, clipRunes(desc, maxTitleContext), persist)
		if err != nil {
			slog.Debug("claude title", "thread", s.threadID, "err", err)
		}
		s.do(func() {
			if gen != s.titleGen {
				return
			}
			if title = strings.TrimSpace(title); title == "" {
				failed()
				return
			}
			s.setAutoName(title)
		})
	}()
}

// setAutoName renames the thread if it still has the daemon's name.
func (s *session) setAutoName(name string) {
	if s.autoName == "" || name == s.autoName {
		return
	}
	ok, err := s.m.store.ReplaceThreadName(s.threadID, s.autoName, name)
	if err != nil {
		slog.Warn("naming thread", "thread", s.threadID, "err", err)
		return
	}
	if !ok {
		s.autoName, s.refineTitle = "", "" // the user renamed it
		return
	}
	s.autoName = name
	s.m.onChange()
}

// maybeRefineTitle names the thread again from its first prompt and reply,
// once the first turn has ended, if the prompt alone wasn't enough.
func (s *session) maybeRefineTitle(completed bool) {
	prompt := s.refineTitle
	if prompt == "" || !completed || s.firstReply == "" {
		return
	}
	s.refineTitle = ""
	half := maxTitleContext / 2
	desc := clipRunes(prompt, half) + "\n\n" + clipRunes(s.firstReply, half)
	s.generateTitle(desc, false, func() {})
}

func clipRunes(s string, n int) string {
	if r := []rune(s); len(r) > n {
		return string(r[:n])
	}
	return s
}

// --- claude output ------------------------------------------------------------

func (s *session) handleMessage(msg claude.Message) {
	switch msg.Type {
	case "system":
		s.onSystem(msg)
	case "stream_event":
		// Streamed text goes out as deltas, not state pushes.
		if msg.ParentToolUseID == "" {
			s.onStreamEvent(msg)
		}
		return
	case "assistant":
		s.onAssistant(msg)
	case "user":
		s.onUser(msg)
	case "result":
		s.onResult(msg)
	case "control_request":
		s.onPermission(msg.Permission)
	case "control_cancel_request":
		s.resolve(msg.CanceledRequestID, protocol.AgentEvent{Decision: "canceled"})
	case "rate_limit_event":
		var f struct {
			Info json.RawMessage `json:"rate_limit_info"`
		}
		if msg.Decode(&f) == nil {
			s.state.RateLimit = f.Info
			s.m.setLimits(limitsFromEvent(f.Info))
		}
	case "prompt_suggestion":
		var f struct {
			Suggestion string `json:"suggestion"`
		}
		if msg.Decode(&f) == nil && !s.turnActive {
			s.state.Suggestion = strings.TrimSpace(f.Suggestion)
		}
	default:
		return
	}
	s.changed()
}

func (s *session) onSystem(msg claude.Message) {
	switch msg.Subtype {
	case "init":
		var f struct {
			Model            string   `json:"model"`
			PermissionMode   string   `json:"permissionMode"`
			TerminalCommands []string `json:"terminal_slash_commands"`
		}
		_ = msg.Decode(&f)
		s.m.noteTerminalCommands(f.TerminalCommands)
		s.state.ActiveModel = f.Model
		if f.PermissionMode != "" {
			s.state.PermissionMode = f.PermissionMode
		}
		if msg.SessionID != "" && msg.SessionID != s.state.SessionID {
			if err := s.m.store.SetAgentSessionID(s.threadID, msg.SessionID); err != nil {
				slog.Warn("saving claude session id", "thread", s.threadID, "err", err)
			}
			s.state.SessionID = msg.SessionID
		}
	case "status":
		var f struct {
			Status *string `json:"status"`
		}
		if msg.Decode(&f) == nil {
			s.state.Compacting = f.Status != nil && *f.Status == "compacting"
			s.changed()
		}
	case "compact_boundary":
		var f struct {
			Meta struct {
				Trigger    string `json:"trigger"`
				PreTokens  int    `json:"pre_tokens"`
				PostTokens int    `json:"post_tokens"`
			} `json:"compact_metadata"`
		}
		_ = msg.Decode(&f)
		s.state.Compacting = false
		s.emit(protocol.AgentEvent{Type: "notice", Kind: "compact", Text: compactNotice(f.Meta.Trigger, f.Meta.PreTokens, f.Meta.PostTokens)})
		if f.Meta.PostTokens > 0 && s.state.Context != nil {
			s.setContext(f.Meta.PostTokens, s.state.Context.Max)
		}
		s.refreshContext()
		s.changed()
	case "commands_changed":
		var f struct {
			Commands []claude.SlashCommand `json:"commands"`
		}
		if msg.Decode(&f) == nil {
			if s.agent != nil {
				s.state.Commands = commandList(f.Commands)
			} else {
				s.m.setCommands(f.Commands)
			}
		}
	case "harness_config":
		s.onHarnessConfig(msg)
	case "harness_turn":
		// Another agent began a turn of its own (it woke, as Antigravity does
		// when a command it left running ends), or the engine's began it.
		if !s.turnActive {
			s.beginTurn()
		}
	case "harness_usage":
		var f struct{ Used, Size int }
		if msg.Decode(&f) == nil && f.Size > 0 {
			s.setContext(f.Used, f.Size)
			if raw, err := json.Marshal(s.state.Context); err == nil {
				_ = s.m.store.SetAgentContext(s.threadID, raw)
			}
		}
	case "harness_notice":
		var f struct{ Text string }
		if msg.Decode(&f) == nil && f.Text != "" {
			s.emit(protocol.AgentEvent{Type: "notice", Text: f.Text})
		}
	case "local_command_output":
		var f struct {
			Content string `json:"content"`
		}
		if msg.Decode(&f) == nil && strings.TrimSpace(f.Content) != "" {
			s.emit(protocol.AgentEvent{Type: "commandOutput", Text: clipText(f.Content, maxOutputBytes)})
		}
	}
}

func (s *session) onStreamEvent(msg claude.Message) {
	var f struct {
		Event struct {
			Type    string `json:"type"`
			Index   int    `json:"index"`
			Message struct {
				ID    string `json:"id"`
				Usage struct {
					InputTokens         int `json:"input_tokens"`
					CacheCreationTokens int `json:"cache_creation_input_tokens"`
					CacheReadTokens     int `json:"cache_read_input_tokens"`
				} `json:"usage"`
			} `json:"message"`
			ContentBlock struct {
				Type string `json:"type"`
			} `json:"content_block"`
			Delta struct {
				Type     string `json:"type"`
				Text     string `json:"text"`
				Thinking string `json:"thinking"`
			} `json:"delta"`
		} `json:"event"`
	}
	if msg.Decode(&f) != nil {
		return
	}
	if !s.turnActive {
		s.beginTurn()
		s.changed()
	}
	ev := f.Event
	key := fmt.Sprintf("%s:%d", s.msgID, ev.Index)
	switch ev.Type {
	case "message_start":
		s.msgID = ev.Message.ID
		// Everything sent to the model for this call is now in context; the
		// exact figure comes from claude when the turn ends.
		if c := s.state.Context; c != nil {
			u := ev.Message.Usage
			s.setContext(u.InputTokens+u.CacheCreationTokens+u.CacheReadTokens, c.Max)
			s.changed()
		}
	case "content_block_start":
		if kind := streamKind(ev.ContentBlock.Type); kind != "" {
			s.state.Streaming = append(s.state.Streaming, protocol.AgentStreaming{Key: key, Kind: kind})
			if s.streamBufs == nil {
				s.streamBufs = map[string]*strings.Builder{}
			}
			s.streamBufs[key] = &strings.Builder{}
		}
	case "content_block_delta":
		text := ev.Delta.Text
		if ev.Delta.Type == "thinking_delta" {
			text = ev.Delta.Thinking
		}
		if text == "" {
			return
		}
		for i := range s.state.Streaming {
			if st := &s.state.Streaming[i]; st.Key == key {
				if b := s.streamBufs[key]; b != nil {
					b.WriteString(text)
				} else {
					b := &strings.Builder{}
					b.WriteString(st.Text)
					b.WriteString(text)
					if s.streamBufs == nil {
						s.streamBufs = map[string]*strings.Builder{}
					}
					s.streamBufs[key] = b
				}
				s.broadcast(protocol.AgentDeltaMsg{T: "delta", Key: key, Kind: st.Kind, Text: text})
			}
		}
	}
}

func (s *session) onAssistant(msg claude.Message) {
	var f struct {
		Message struct {
			ID      string `json:"id"`
			Content []struct {
				Type     string          `json:"type"`
				Text     string          `json:"text"`
				Thinking string          `json:"thinking"`
				ID       string          `json:"id"`
				Name     string          `json:"name"`
				Input    json.RawMessage `json:"input"`
			} `json:"content"`
		} `json:"message"`
		Error string `json:"error"`
	}
	if msg.Decode(&f) != nil {
		return
	}
	if !s.turnActive {
		s.beginTurn()
	}
	if f.Error == authFailed {
		var text string
		for _, b := range f.Message.Content {
			text += b.Text
		}
		if refreshContended(text) && s.refreshRetries < maxRefreshRetries {
			s.refreshBusy = true
		} else if s.authFailed = true; s.m.noteAuthFailed(signInProblem(text)) {
			s.notify("signedOut", "")
		}
	}
	for i, b := range f.Message.Content {
		id := msg.UUID
		if i > 0 {
			id = fmt.Sprintf("%s:%d", msg.UUID, i)
		}
		ev := protocol.AgentEvent{ID: id, ParentID: msg.ParentToolUseID}
		switch b.Type {
		case "text":
			ev.Type, ev.Text = "assistant", b.Text
			ev.StreamKey = s.takeStream(f.Message.ID, "text")
			if msg.ParentToolUseID == "" && strings.TrimSpace(b.Text) != "" {
				s.firstReply = b.Text
			}
		case "thinking":
			ev.Type, ev.Text = "thinking", b.Thinking
			ev.StreamKey = s.takeStream(f.Message.ID, "thinking")
			if b.Thinking == "" {
				continue // redacted or not summarized
			}
		case "tool_use", "server_tool_use", "mcp_tool_use":
			ev.Type, ev.ID, ev.Name, ev.Input = "tool", b.ID, b.Name, clipJSON(b.Input)
			s.turnTools++
		default:
			continue
		}
		s.emit(ev)
	}
	if f.Error != "" {
		s.emit(protocol.AgentEvent{Type: "notice", Text: "Claude reported an error: " + f.Error})
	}
}

func (s *session) onUser(msg claude.Message) {
	var f struct {
		Message struct {
			Content json.RawMessage `json:"content"`
		} `json:"message"`
	}
	if msg.Decode(&f) != nil {
		return
	}
	var blocks []struct {
		Type      string          `json:"type"`
		ToolUseID string          `json:"tool_use_id"`
		Content   json.RawMessage `json:"content"`
		IsError   bool            `json:"is_error"`
	}
	if json.Unmarshal(f.Message.Content, &blocks) != nil {
		return // plain text: an echo of a prompt, already logged
	}
	for _, b := range blocks {
		if b.Type != "tool_result" {
			continue
		}
		s.emit(protocol.AgentEvent{
			Type:        "toolResult",
			ID:          b.ToolUseID,
			ParentID:    msg.ParentToolUseID,
			Output:      clipText(contentText(b.Content), maxOutputBytes),
			IsError:     b.IsError,
			Attachments: s.m.saveResultImages(s.threadID, b.Content),
		})
	}
}

func (s *session) onResult(msg claude.Message) {
	var r claude.Result
	var e struct {
		Errors         []string `json:"errors"`
		TerminalReason string   `json:"terminal_reason"`
	}
	if msg.Decode(&r) != nil || msg.Decode(&e) != nil {
		return
	}
	ev := protocol.AgentEvent{Type: "turn", Status: "completed", CostUSD: r.TotalCostUSD, DurationMS: r.DurationMS}
	switch {
	case s.interrupted:
		ev.Status = "interrupted"
	case r.IsError || r.Subtype != "success":
		ev.Status = "error"
		ev.Text = r.Result
		if len(e.Errors) > 0 {
			ev.Text = strings.Join(e.Errors, "\n")
		}
		if s.authFailed {
			ev.Kind, ev.Text = "signedOut", signInProblem(ev.Text)
		}
		if s.refreshBusy && !s.authFailed {
			ev.Kind, ev.Text = "refreshBusy", signInProblem(ev.Text)
		}
		if contextFull(e.TerminalReason, ev.Text) {
			ev.Kind = "contextFull"
			if e.TerminalReason == "rapid_refill_breaker" {
				ev.Text = "The context filled up again right after compacting. Compact again, or start a new thread."
			} else {
				ev.Text = "The conversation no longer fits in the model's context window. Compact it to continue."
			}
		}
	}
	if ev.Status == "completed" && s.agent == nil {
		s.m.noteAuthWorked()
		s.refreshRetries = 0
	}
	s.state.Compacting = false
	recap := s.recapping
	s.endTurn(ev)
	if ev.Kind == "refreshBusy" {
		s.scheduleRefreshRetry(recap)
	}
	if !recap {
		s.maybeRefineTitle(ev.Status == "completed")
	}
	s.refreshContext()
}

func (s *session) onPermission(req *claude.PermissionRequest) {
	if req == nil {
		return
	}
	if !s.turnActive {
		s.beginTurn()
	}
	s.pending[req.ID] = req
	s.state.Pending = append(s.state.Pending, protocol.AgentRequest{
		ID:              req.ID,
		Kind:            requestKind(req.ToolName),
		ToolName:        req.ToolName,
		ToolUseID:       req.ToolUseID,
		Input:           clipJSON(req.Input),
		Title:           req.Title,
		Description:     req.Description,
		DecisionReason:  req.DecisionReason,
		CanAllowSession: len(req.Suggestions) > 0,
	})
	kind := requestKind(req.ToolName)
	if kind == "tool" {
		s.notify("permission", req.ToolName)
	} else {
		s.notify(kind, "")
	}
}

// onExit handles the claude process ending, on purpose or not.
func (s *session) onExit() {
	err := s.proc.Err()
	s.proc, s.procMsgs = nil, nil
	s.release()
	s.withdrawAsks()
	expected := s.stopping || s.interrupted
	if s.turnActive {
		ev := protocol.AgentEvent{Type: "turn", Status: "interrupted"}
		if !expected {
			ev.Status, ev.Text = "error", "claude exited unexpectedly"
		}
		s.endTurn(ev)
	}
	s.state.ActiveModel = ""
	s.state.Status, s.state.Error = statusStopped, ""
	if err != nil && !expected {
		slog.Warn("claude exited", "thread", s.threadID, "err", err)
		s.state.Status, s.state.Error = statusError, err.Error()
	}
	s.stopping, s.interrupted = false, false
	s.changed()
}

// scheduleRefreshRetry retries a turn that lost the race to renew claude's
// sign-in, once the claude that won has had time to finish. A /recap is
// sent again; anything else is continued, since the failed prompt is already
// in the conversation.
func (s *session) scheduleRefreshRetry(recap bool) {
	s.refreshRetries++
	wait := s.m.RefreshRetryWait * time.Duration(s.refreshRetries)
	slog.Info("claude's sign-in is being renewed elsewhere; retrying", "thread", s.threadID, "in", wait)
	s.emit(protocol.AgentEvent{Type: "notice", Text: fmt.Sprintf(
		"Another Claude Code process was renewing the sign-in. Retrying in %s.", wait)})
	s.changed()
	var t *time.Timer
	t = time.AfterFunc(wait, func() {
		s.do(func() {
			if s.refreshRetry != t {
				return // canceled, or a turn started meanwhile
			}
			s.refreshRetry = nil
			if recap {
				if err := s.send(recapPrompt, nil, ""); err != nil {
					slog.Warn("retrying claude recap", "thread", s.threadID, "err", err)
				}
				return
			}
			if err := s.ensureProc(); err != nil {
				s.emit(protocol.AgentEvent{Type: "notice", Text: "Couldn't retry: " + err.Error()})
				s.changed()
				return
			}
			s.beginTurn()
			if err := s.proc.Send(claude.UserMessage{Content: []claude.ContentBlock{claude.Text(continuePrompt)}}); err != nil {
				slog.Warn("retrying claude turn", "thread", s.threadID, "err", err)
			}
			s.changed()
		})
	})
	s.refreshRetry = t
}

func (s *session) cancelRefreshRetry() {
	if s.refreshRetry != nil {
		s.refreshRetry.Stop()
		s.refreshRetry = nil
	}
}

// --- helpers --------------------------------------------------------------------

func (s *session) beginTurn() {
	s.turnActive, s.interrupted, s.authFailed, s.refreshBusy = true, false, false, false
	s.cancelRefreshRetry() // whatever starts a turn retries it
	s.goalTurnBegan()
	s.firstReply = ""
	s.state.Suggestion = ""
	s.emit(protocol.AgentEvent{Type: "turn", Status: "started"})
}

func (s *session) endTurn(ev protocol.AgentEvent) {
	for id := range s.pending {
		s.resolve(id, protocol.AgentEvent{Decision: "canceled"})
	}
	done := s.doneAfterTurn && ev.Status == "completed"
	s.turnActive, s.interrupted, s.doneAfterTurn = false, false, false
	s.state.Streaming = []protocol.AgentStreaming{}
	clear(s.streamBufs)
	s.emit(ev)
	if done {
		if err := s.setDone(); err != nil {
			slog.Warn("mark thread done", "thread", s.threadID, "err", err)
		}
	}
	recap := s.recapping
	s.recapping, s.state.Recapping = false, false
	goalGoesOn := s.goalAfterTurn(ev, recap)
	if recap {
		return // nothing the user asked for finished
	}
	switch ev.Status {
	case "completed":
		switch {
		case goalGoesOn: // the thread isn't finished, only this turn
		case s.goalNotify != "":
			s.notify(s.goalNotify, "")
		default:
			s.notify("done", "")
		}
	case "error":
		// noteAuthFailed's notice said so already, and refreshBusy is retried.
		if ev.Kind != "signedOut" && ev.Kind != "refreshBusy" {
			s.notify("error", "")
		}
	}
}

// setDone marks the thread done, for its agent.
func (s *session) setDone() error {
	if err := s.m.store.SetThreadDone(s.threadID, true); err != nil {
		return err
	}
	s.m.onChange()
	return nil
}

// notify tells the manager's Notify that the thread needs the user (kind
// permission, question or plan) or finished its turn (done or error).
func (s *session) notify(kind, tool string) {
	if s.m.Notify == nil {
		return
	}
	t, err := s.m.store.GetThread(s.threadID)
	if err != nil {
		return
	}
	go s.m.Notify(protocol.HubNotify{
		T: "notify", ThreadID: t.ID, ParentID: t.ParentID, Name: t.Name, Kind: kind, Tool: tool,
	})
}

// resolve records the outcome of a pending request and forgets it. ev
// carries the decision details.
func (s *session) resolve(id string, ev protocol.AgentEvent) {
	req := s.pending[id]
	if req == nil {
		return
	}
	delete(s.pending, id)
	for i, p := range s.state.Pending {
		if p.ID == id {
			s.state.Pending = append(s.state.Pending[:i:i], s.state.Pending[i+1:]...)
			break
		}
	}
	ev.Type, ev.ID, ev.Kind = "request", id, requestKind(req.ToolName)
	ev.ToolName, ev.ToolUseID = req.ToolName, req.ToolUseID
	s.emit(ev)
}

// takeStream removes and returns the key of the oldest streaming block of
// the given kind in API message msgID.
func (s *session) takeStream(msgID, kind string) string {
	for i, st := range s.state.Streaming {
		if st.Kind == kind && strings.HasPrefix(st.Key, msgID+":") {
			s.state.Streaming = append(s.state.Streaming[:i:i], s.state.Streaming[i+1:]...)
			delete(s.streamBufs, st.Key)
			return st.Key
		}
	}
	return ""
}

// release gives back what ThreadArgs handed out for the ended process.
func (s *session) release() {
	if s.releaseArgs != nil {
		s.releaseArgs()
		s.releaseArgs = nil
	}
}

func (s *session) closeProc() {
	s.stopping = true
	s.proc.Close()
}

// emit logs ev and sends it to clients. It returns the event's seq, or 0 if
// it couldn't be saved.
func (s *session) emit(ev protocol.AgentEvent) int64 {
	raw, err := json.Marshal(ev)
	if err != nil {
		return 0
	}
	e, err := s.m.store.AppendAgentEvent(s.threadID, raw)
	if err != nil {
		slog.Warn("saving agent event", "thread", s.threadID, "err", err)
		return 0
	}
	s.broadcast(protocol.AgentEventMsg{T: "event", Seq: e.Seq, At: e.At, Event: e.Event})
	return e.Seq
}

func (s *session) broadcast(frame any) {
	for c := range s.clients {
		c.Send(frame)
	}
}

func (s *session) stateMsg() protocol.AgentStateMsg {
	st := s.state
	if len(st.Streaming) > 0 && len(s.streamBufs) > 0 {
		streaming := make([]protocol.AgentStreaming, len(st.Streaming))
		for i, item := range st.Streaming {
			if b := s.streamBufs[item.Key]; b != nil {
				item.Text = b.String()
			}
			streaming[i] = item
		}
		st.Streaming = streaming
	}
	if s.agent != nil {
		// Another agent's models, commands and modes are its thread's own.
		return protocol.AgentStateMsg{T: "state", State: st}
	}
	st.Models, st.Account = s.m.initInfo()
	if st.Models == nil {
		st.Models = []protocol.AgentModel{}
	}
	st.Commands = s.m.visibleCommands()
	st.Limits = s.m.currentLimits()
	if s.proc != nil {
		st.ClaudeVersion = s.procVersion
	} else {
		_, st.ClaudeVersion = s.m.currentBuild()
	}
	return protocol.AgentStateMsg{T: "state", State: st}
}

// changed recomputes the status of a running session, pushes the state to
// clients and tells the manager if the thread's summary changed.
func (s *session) changed() {
	if s.proc != nil && s.state.Status != statusStarting {
		switch {
		case len(s.pending) > 0 || len(s.asks) > 0:
			s.state.Status = statusWaiting
		case s.turnActive:
			s.state.Status = statusWorking
		default:
			s.state.Status = statusIdle
		}
	}
	if s.state.Status == statusIdle {
		if s.idle == nil {
			s.idle = time.NewTimer(s.m.IdleTimeout)
		}
	} else if s.idle != nil {
		s.idle.Stop()
		s.idle = nil
	}
	s.broadcast(s.stateMsg())
	next := &published{running: s.proc != nil, status: s.state.Status, goal: goalStatus(s.state.Goal)}
	if s.recapping && (next.status == statusWorking || next.status == statusStarting) {
		next.status = statusIdle
	}
	if prev := s.pub.Swap(next); *prev != *next {
		s.m.onChange()
	}
	// Claude was updated or signed in again: an idle process makes way for
	// one with the new build or credentials. The next prompt starts it,
	// resuming the conversation.
	// (Claude's only: other agents' processes aren't claude.)
	if s.proc != nil && s.state.Status == statusIdle && !s.stopping && s.agent == nil {
		if build, _ := s.m.currentBuild(); build != s.procBuild {
			slog.Info("stopping claude for its new version", "thread", s.threadID)
			s.closeProc()
		} else if s.m.authGeneration() != s.procAuth {
			slog.Info("stopping claude for its new sign-in", "thread", s.threadID)
			s.closeProc()
		}
	}
}

func requestKind(toolName string) string {
	switch toolName {
	case "AskUserQuestion":
		return "question"
	case "ExitPlanMode":
		return "plan"
	}
	return "tool"
}

func streamKind(blockType string) string {
	switch blockType {
	case "text":
		return "text"
	case "thinking":
		return "thinking"
	}
	return ""
}

// withAnswers adds AskUserQuestion answers to its input, which is how the
// tool receives them.
func withAnswers(input json.RawMessage, answers map[string]string) json.RawMessage {
	var m map[string]any
	if json.Unmarshal(input, &m) != nil || m == nil {
		m = map[string]any{}
	}
	m["answers"] = answers
	out, _ := json.Marshal(m)
	return out
}

// setModeIn returns the mode a set of permission updates switches to.
func setModeIn(updates []json.RawMessage) string {
	for _, u := range updates {
		var f struct {
			Type string `json:"type"`
			Mode string `json:"mode"`
		}
		if json.Unmarshal(u, &f) == nil && f.Type == "setMode" {
			return f.Mode
		}
	}
	return ""
}

// contentText flattens tool_result content: a string or text blocks.
func contentText(raw json.RawMessage) string {
	var s string
	if json.Unmarshal(raw, &s) == nil {
		return s
	}
	var blocks []struct {
		Type string `json:"type"`
		Text string `json:"text"`
	}
	if json.Unmarshal(raw, &blocks) != nil {
		return string(raw)
	}
	var parts []string
	for _, b := range blocks {
		switch b.Type {
		case "text":
			parts = append(parts, b.Text)
		case "image":
			parts = append(parts, "[image]")
		}
	}
	return strings.Join(parts, "\n")
}

func clipText(s string, max int) string {
	if len(s) <= max {
		return s
	}
	return strings.ToValidUTF8(s[:max], "") + fmt.Sprintf("\n… [%d more bytes]", len(s)-max)
}

// clipJSON bounds a tool input for the log and the wire: long strings (file
// contents, big commands) are cut, and anything still too big becomes a
// preview.
func clipJSON(raw json.RawMessage) json.RawMessage {
	if len(raw) <= maxInputBytes {
		return raw
	}
	var v any
	if json.Unmarshal(raw, &v) == nil {
		if out, err := json.Marshal(clipStrings(v)); err == nil && len(out) <= maxInputBytes {
			return out
		}
	}
	out, _ := json.Marshal(map[string]any{"truncated": true, "preview": clipText(string(raw), maxInputString)})
	return out
}

func clipStrings(v any) any {
	switch t := v.(type) {
	case string:
		return clipText(t, maxInputString)
	case []any:
		for i := range t {
			t[i] = clipStrings(t[i])
		}
	case map[string]any:
		for k := range t {
			t[k] = clipStrings(t[k])
		}
	}
	return v
}

func newUUID() string {
	var b [16]byte
	_, _ = rand.Read(b[:])
	b[6] = b[6]&0x0f | 0x40
	b[8] = b[8]&0x3f | 0x80
	return fmt.Sprintf("%x-%x-%x-%x-%x", b[0:4], b[4:6], b[6:8], b[8:10], b[10:])
}

// recapPrompt asks claude for a short summary of where the thread stands.
const recapPrompt = "/recap"

// compactNotice describes a compaction: how it started and what it freed.
func compactNotice(trigger string, pre, post int) string {
	text := "Conversation compacted"
	if trigger == "auto" {
		text = "Conversation compacted automatically"
	}
	if pre > 0 && post > 0 {
		text += fmt.Sprintf(" · %s → %s tokens", shortTokens(pre), shortTokens(post))
	}
	return text
}

func shortTokens(n int) string {
	switch {
	case n >= 1_000_000:
		return fmt.Sprintf("%.1fM", float64(n)/1_000_000)
	case n >= 1000:
		return fmt.Sprintf("%dk", (n+500)/1000)
	}
	return fmt.Sprint(n)
}

// contextFull reports whether a turn failed because the conversation
// outgrew the context window.
func contextFull(reason, text string) bool {
	if reason == "prompt_too_long" || reason == "rapid_refill_breaker" {
		return true
	}
	t := strings.ToLower(text)
	return strings.Contains(t, "prompt is too long") || strings.Contains(t, "context window") && strings.Contains(t, "exceed")
}

// --- other agents (through a harness) --------------------------------------------

// startAgent starts another agent's session for the thread, in dir.
func (s *session) startAgent(ctx context.Context, a store.AgentThread, dir string, fail func(error) error) error {
	var extra Launch
	if s.m.ThreadMCP != nil {
		var err error
		// Without them the agent still works, just without the daemon's tools.
		if extra, s.releaseArgs, err = s.m.ThreadMCP(s.threadID, a.ProjectID); err != nil {
			slog.Warn("preparing the agent's MCP servers", "thread", s.threadID, "err", err)
			extra, s.releaseArgs = Launch{}, nil
		}
	}
	// What was chosen; the state may show the agent's defaults. One the
	// agent doesn't have is left out when it starts (harness.Start).
	mode := a.PermissionMode
	p, err := s.m.startAgent(ctx, harness.StartOptions{
		Agent: *s.agent, Dir: dir, Resume: a.SessionID, Model: a.Model, Mode: mode, MCP: extra.MCP,
		Env: extra.Env, // over the daemon's environment (threadEnv)
	})
	if err != nil {
		s.release()
		if errors.Is(err, harness.ErrSignedOut) {
			s.m.authChanged() // so the app offers to sign it in
		}
		return fail(fmt.Errorf("starting %s: %w", s.agent.Title, err))
	}
	s.proc, s.procMsgs = p, p.Messages()
	if v, ok := p.(interface{ Version() string }); ok {
		s.state.Harness.Version = v.Version()
	}
	s.state.Status = statusIdle
	s.state.Workspace.Locked = true
	return nil
}

// onHarnessConfig takes another agent's models and modes, and the ones it
// has chosen.
func (s *session) onHarnessConfig(msg claude.Message) {
	c, ok := decodeAgentConfig(msg)
	if !ok {
		return
	}
	if c.Models != nil {
		s.state.Models = c.Models
	}
	if c.Modes != nil {
		s.state.Modes = c.Modes
	}
	if c.Model != "" {
		s.state.Model = c.Model
	}
	if c.Mode != "" {
		s.notePermissionMode(c.Mode)
	}
	go s.m.noteAgentConfig(s.agent.Kind, c)
}

// commandList is slash commands as the app lists them, by name.
func commandList(cmds []claude.SlashCommand) []protocol.AgentCommand {
	out := make([]protocol.AgentCommand, 0, len(cmds))
	for _, c := range cmds {
		out = append(out, protocol.AgentCommand{Name: c.Name, Description: c.Description, ArgumentHint: c.ArgumentHint})
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return out
}
