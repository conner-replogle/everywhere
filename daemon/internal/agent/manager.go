// Package agent is the agent engine: it runs coding agents' conversations
// for their threads. Each active thread gets one agent process, started (or
// resumed) when a prompt arrives and stopped after it has been idle for a
// while. Its output becomes a persisted event log plus live state that
// browsers attach to, much like term does for shells.
//
// The process is reached through a harness (the process interface), which
// speaks claude's stream: Claude Code's natively (package claude), other
// agents' translated from the Agent Client Protocol (package harness).
package agent

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"os/exec"
	"path/filepath"
	"sync"
	"sync/atomic"
	"time"

	"github.com/conner-replogle/everywhere/daemon/internal/claude"
	"github.com/conner-replogle/everywhere/daemon/internal/gitx"
	"github.com/conner-replogle/everywhere/daemon/internal/harness"
	"github.com/conner-replogle/everywhere/daemon/internal/protocol"
	"github.com/conner-replogle/everywhere/daemon/internal/store"
)

// Client is one attached viewer (a browser's agent channel). Send must not
// block.
type Client interface {
	Send(frame any)
}

// Store is the persistence the manager needs; implemented by *store.Store.
type Store interface {
	GetThread(id string) (protocol.Thread, error)
	RenameThread(id, name string) (protocol.Thread, error)
	ReplaceThreadName(id, from, to string) (bool, error)
	AgentThread(threadID string) (store.AgentThread, error)
	SetAgentSessionID(threadID, sessionID string) error
	TouchThread(threadID string) error
	SetThreadDone(id string, done bool) error
	SetAgentResumeAt(threadID, entry string) error
	SetAgentModel(threadID, model string) error
	SetAgentPermissionMode(threadID, mode string) error
	SetAgentWorkspace(threadID, workspace, baseBranch string) error
	SetAgentWorktree(threadID, path, branch string) error
	SetAgentContinue(threadID string, cont bool) error
	AgentThreadsToContinue() ([]string, error)
	SetAgentGoal(threadID string, goal json.RawMessage) error
	SetAgentWake(threadID string, wake json.RawMessage) error
	AgentThreadsWithGoal() ([]string, error)
	SetAgentContext(threadID string, usage json.RawMessage) error
	SetAgentEffort(threadID, effort string) error
	SetAgentThinking(threadID string, on bool) error
	AppendAgentEvent(threadID string, event json.RawMessage) (store.AgentEvent, error)
	AgentEvents(threadID string, afterSeq, beforeSeq int64, limit int) ([]store.AgentEvent, bool, error)
	AgentPromptSeq(threadID, id string) (int64, error)
	DeleteAgentEvents(threadID string, fromSeq, toSeq int64) error
}

// process is a running agent behind its harness: *claude.Session for
// claude, *harness.Conn for an ACP agent.
type process interface {
	Messages() <-chan claude.Message
	Init() claude.InitResponse
	Err() error
	Send(claude.UserMessage) error
	Respond(*claude.PermissionRequest, claude.PermissionResult) error
	Interrupt(context.Context) error
	SetPermissionMode(context.Context, string) error
	SetModel(context.Context, string) error
	ContextUsage(context.Context) (claude.ContextUsage, error)
	GenerateTitle(ctx context.Context, description string, persist bool) (string, error)
	ApplyFlagSettings(context.Context, map[string]any) error
	Usage(context.Context) (claude.Usage, error)
	RewindFiles(ctx context.Context, userMessageID string, dryRun bool) (claude.RewindFilesResult, error)
	Close()
}

type Manager struct {
	// IdleTimeout stops a claude process after this long without a turn.
	// The next prompt resumes the conversation.
	IdleTimeout time.Duration
	// RefreshRetryWait is the first wait before retrying a turn that lost
	// the race to renew claude's sign-in (see maxRefreshRetries).
	RefreshRetryWait time.Duration
	// GoalDelay is how long a goal waits after a turn ends before starting
	// the next, giving the user a moment to step in.
	GoalDelay time.Duration
	// GoalWaitTimeout is the longest a goal waits on a process before its
	// next turn starts anyway; 0 means 30 minutes.
	GoalWaitTimeout time.Duration
	// GoalMaxTurns is a goal's turn budget when it's set without one; 0
	// means DefaultGoalMaxTurns.
	GoalMaxTurns int
	// wakeMin overrides MinWake, for tests.
	wakeMin time.Duration
	// WorktreeDir holds the worktrees of threads that run in one.
	WorktreeDir string
	// ThreadArgs, if set, gives a thread's claude process extra CLI flags
	// and environment, like an MCP server of the daemon's own with a token
	// for that thread. release is called once that process has ended.
	ThreadArgs func(threadID, projectID string) (l Launch, release func(), err error)
	// ThreadMCP, if set, gives another agent's thread (one run through a
	// harness) the daemon's MCP servers, with a token for that thread, and
	// extra environment; release is called once its process has ended.
	ThreadMCP func(threadID, projectID string) (l Launch, release func(), err error)
	// Notify, if set, is told when a thread needs the user or finishes a
	// turn (for push notifications). It's called on its own goroutine.
	Notify func(protocol.HubNotify)
	// AuthChanged, if set, is told when claude is signed out or in, or a
	// sign-in starts or ends. It's called on its own goroutine.
	AuthChanged func()

	attachments attachmentStore
	// tokenPath keeps claude's long-lived token, when it's signed in with one.
	tokenPath string

	store    Store
	onChange func() // called when a thread's running state or status changes
	start    func(context.Context, claude.Options) (process, error)
	// startAgent starts another agent (harness.Agents) for a thread.
	startAgent func(context.Context, harness.StartOptions) (process, error)
	// forkPoint finds the transcript entry before a prompt; see
	// claude.ForkPoint.
	forkPoint func(sessionID, promptID string) (string, error)

	launchMu sync.Mutex
	bin      string
	env      []string

	checking atomic.Bool // looking for a new claude build
	updating atomic.Bool // agent.updateClaude is running

	mu           sync.Mutex
	sessions     map[string]*session
	models       []protocol.AgentModel
	account      *protocol.AgentAccount
	commands     []protocol.AgentCommand
	terminalOnly []string                // commands claude's own terminal UI keeps to itself
	visibleCmds  []protocol.AgentCommand // cached commands minus terminalOnly
	limits       []protocol.AgentLimit
	infoAt       time.Time // when models/account were last refreshed
	build        string    // the claude build last seen (claude.Build); "" before the first start
	version      string    // that build's version
	latest       string    // the newest Claude Code release, as of latestAt
	latestAt     time.Time
	// authProblem is what claude said when the API last refused its
	// credentials, until a sign-in or a turn that works.
	authProblem string
	authGen     int // sign-ins so far; see authGeneration
	// harnessLogins are other agents' sign-ins waiting for their code, by kind.
	harnessLogins map[string]*harnessLogin
	login         *pendingLogin

	probeMu sync.Mutex // one Info probe at a time

	// Other agents' configs, by kind; see agentConfig.
	agentDir     string
	agentConfigs map[string]agentConfig
	probing      map[string]bool
}

// How long Info reuses what the last claude start reported.
const infoTTL = 10 * time.Minute

// NewManager keeps worktrees and attachments under dataDir.
func NewManager(st Store, dataDir string, onChange func()) *Manager {
	m := &Manager{
		IdleTimeout:      30 * time.Minute,
		RefreshRetryWait: 20 * time.Second,
		GoalDelay:        3 * time.Second,
		WorktreeDir:      filepath.Join(dataDir, "worktrees"),
		attachments:      attachmentStore{root: filepath.Join(dataDir, "attachments")},
		tokenPath:        filepath.Join(dataDir, "claude-token.json"),
		store:            st,
		onChange:         onChange,
		sessions:         map[string]*session{},
		agentDir:         filepath.Join(dataDir, "agents"),
		agentConfigs:     map[string]agentConfig{},
		probing:          map[string]bool{},
	}
	m.start = m.startClaude
	m.startAgent = func(ctx context.Context, o harness.StartOptions) (process, error) {
		o.Env = threadEnv(os.Environ(), o.Env)
		c, err := harness.Start(ctx, o)
		if err != nil {
			return nil, err
		}
		return c, nil
	}
	m.forkPoint = m.transcriptForkPoint
	// Version 0.34.0 kept the account's API keys for other agents here;
	// they're no longer used, and a key is no thing to leave lying about.
	_ = os.Remove(filepath.Join(dataDir, "agent-keys.json"))
	return m
}

// Attach connects c to a thread: it replays up to limit of the newest events
// after afterSeq (0 means the most it will send), then sends the live state
// and every change after it.
func (m *Manager) Attach(threadID string, c Client, afterSeq int64, limit int) error {
	s, err := m.session(threadID)
	if err != nil {
		return err
	}
	s.do(func() { s.attach(c, afterSeq, limit) })
	if s.agent == nil {
		go m.checkClaude()
	} else {
		go m.probeAgent(*s.agent)
	}
	return nil
}

func (m *Manager) Detach(threadID string, c Client) {
	m.mu.Lock()
	s := m.sessions[threadID]
	m.mu.Unlock()
	if s != nil {
		s.do(func() { delete(s.clients, c) })
	}
}

// Handle runs a client request other than attach.
func (m *Manager) Handle(threadID string, c Client, msg protocol.AgentClientMsg) {
	s, err := m.session(threadID)
	if err != nil {
		c.Send(errorMsg(err.Error()))
		return
	}
	s.do(func() { s.handle(c, msg) })
}

// ProcessEvent tells a claude thread about something one of its processes
// did: text for the timeline, prompt for claude. wake lets it start a turn.
func (m *Manager) ProcessEvent(threadID, name, text, prompt string, wake bool) {
	s, err := m.session(threadID)
	if err != nil {
		slog.Warn("process event for unknown thread", "thread", threadID, "err", err)
		return
	}
	s.do(func() { s.processEvent(name, text, prompt, wake) })
}

// MarkDone marks a thread done for its agent (thread_done): when its turn
// completes if one is running, else now. A turn that fails or is stopped,
// or a prompt sent during it, leaves the thread open. It reports whether it
// waits for the turn.
func (m *Manager) MarkDone(threadID string) (afterTurn bool, err error) {
	s, err := m.session(threadID)
	if err != nil {
		return false, err
	}
	ran := false
	s.call(func() {
		ran = true
		if goalRunning(s.state.Goal) {
			err = errors.New("this thread has a goal: report it with goal_update (status complete) instead")
			return
		}
		if s.turnActive {
			s.doneAfterTurn, afterTurn = true, true
			return
		}
		err = s.setDone()
	})
	if !ran {
		return false, errClosed
	}
	return afterTurn, err
}

// Request runs a request other than attach for a caller with no channel
// of its own (a new thread's first prompt) and returns its error.
func (m *Manager) Request(threadID string, msg protocol.AgentClientMsg) error {
	if msg.T == "attach" || msg.T == "history" {
		return fmt.Errorf("%s needs a channel", msg.T)
	}
	s, err := m.session(threadID)
	if err != nil {
		return err
	}
	c := &errClient{}
	ran := false
	s.call(func() {
		ran = true
		s.handle(c, msg)
	})
	if !ran {
		return errClosed
	}
	return c.err
}

// State is a thread's live state, as an attached client sees it.
func (m *Manager) State(threadID string) (protocol.AgentState, error) {
	s, err := m.session(threadID)
	if err != nil {
		return protocol.AgentState{}, err
	}
	var st protocol.AgentState
	ran := false
	s.call(func() {
		ran = true
		st = s.stateMsg().State
	})
	if !ran {
		return st, errClosed
	}
	return st, nil
}

var errClosed = errors.New("this thread was closed")

// errClient keeps the first error a request reports.
type errClient struct{ err error }

func (c *errClient) Send(frame any) {
	if e, ok := frame.(protocol.AgentErrorMsg); ok && c.err == nil {
		c.err = errors.New(e.Message)
	}
}

// Status reports whether a thread has a claude process and its status.
func (m *Manager) Status(threadID string) (running bool, status string) {
	m.mu.Lock()
	s := m.sessions[threadID]
	m.mu.Unlock()
	if s == nil {
		return false, statusStopped
	}
	p := s.pub.Load()
	return p.running, p.status
}

// Kill stops a thread's claude process and forgets it (the thread was
// deleted or archived). A later attach or prompt starts a new session from
// the stored thread, resuming claude's conversation.
func (m *Manager) Kill(threadID string) {
	m.mu.Lock()
	s := m.sessions[threadID]
	delete(m.sessions, threadID)
	m.mu.Unlock()
	if s != nil {
		s.stop()
	}
}

// KillKind stops the threads of another agent (a harness.Agent's kind),
// as Kill does, for when the agent goes away.
func (m *Manager) KillKind(kind string) {
	m.mu.Lock()
	var stop []*session
	for id, s := range m.sessions {
		if s.agent != nil && s.agent.Kind == kind {
			stop = append(stop, s)
			delete(m.sessions, id)
		}
	}
	m.mu.Unlock()
	for _, s := range stop {
		s.stop()
	}
}

// Remove cleans up after a deleted claude thread: its process, its
// attachments and, unless keepWorktree, its worktree (the branch stays). a
// is the thread as it was before deletion.
func (m *Manager) Remove(threadID string, a store.AgentThread, keepWorktree bool) {
	m.Kill(threadID)
	if err := m.attachments.remove(threadID); err != nil {
		slog.Warn("removing attachments", "thread", threadID, "err", err)
	}
	if a.Worktree == "" || keepWorktree || a.SharedWorktree {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	if err := gitx.RemoveWorktree(ctx, a.Dir, a.Worktree); err != nil {
		slog.Warn("removing worktree", "thread", threadID, "path", a.Worktree, "err", err)
	}
}

// MarkForContinuation records which threads are mid-turn, so that
// ContinueMarked resumes them after the daemon restarts (for an update).
func (m *Manager) MarkForContinuation() {
	m.mu.Lock()
	sessions := make([]*session, 0, len(m.sessions))
	for _, s := range m.sessions {
		sessions = append(sessions, s)
	}
	m.mu.Unlock()
	for _, s := range sessions {
		s.call(func() {
			if s.proc == nil || !s.turnActive {
				return
			}
			if err := m.store.SetAgentContinue(s.threadID, true); err != nil {
				slog.Warn("marking thread to continue", "thread", s.threadID, "err", err)
				return
			}
			s.emit(protocol.AgentEvent{Type: "notice", Text: "The daemon is updating; this turn continues when it's back"})
		})
	}
}

// ContinueMarked continues the turns MarkForContinuation recorded. Each
// thread is tried once: the mark is cleared first, so a turn that keeps
// failing can't loop.
func (m *Manager) ContinueMarked() {
	ids, err := m.store.AgentThreadsToContinue()
	if err != nil {
		slog.Warn("listing threads to continue", "err", err)
		return
	}
	for _, id := range ids {
		if err := m.store.SetAgentContinue(id, false); err != nil {
			slog.Warn("clearing continue mark", "thread", id, "err", err)
			continue
		}
		s, err := m.session(id)
		if err != nil {
			continue
		}
		slog.Info("continuing claude thread after restart", "thread", id)
		s.do(s.continueTurn)
	}
	// Goals go on too (a continued turn's end continues its goal), and
	// wakes are set again.
	goals, err := m.store.AgentThreadsWithGoal()
	if err != nil {
		slog.Warn("listing threads with goals", "err", err)
		return
	}
	for _, id := range goals {
		s, err := m.session(id)
		if err != nil {
			continue
		}
		slog.Info("continuing goal after restart", "thread", id)
		s.do(s.resumeGoal)
	}
}

// Goal is a thread's goal, or nil.
func (m *Manager) Goal(threadID string) (*protocol.AgentGoal, error) {
	s, err := m.session(threadID)
	if err != nil {
		return nil, err
	}
	var g *protocol.AgentGoal
	ran := false
	s.call(func() { ran, g = true, s.state.Goal })
	if !ran {
		return nil, errClosed
	}
	return g, nil
}

// GoalStatus is the status of a loaded thread's goal, or "".
func (m *Manager) GoalStatus(threadID string) string {
	m.mu.Lock()
	s := m.sessions[threadID]
	m.mu.Unlock()
	if s == nil {
		return ""
	}
	return s.pub.Load().goal
}

// UpdateGoal is goal_update, from the thread's agent: status complete,
// blocked or waiting, with its reason. processes says whether any of the
// thread's processes runs, which a wait needs (or a wake). It returns what
// to tell the agent.
func (m *Manager) UpdateGoal(threadID, status, reason string, processes bool) (string, error) {
	s, err := m.session(threadID)
	if err != nil {
		return "", err
	}
	var reply string
	ran := false
	s.call(func() {
		ran = true
		reply, err = s.agentUpdateGoal(status, reason, processes)
		s.changed()
	})
	if !ran {
		return "", errClosed
	}
	return reply, err
}

// Shutdown stops every claude process.
func (m *Manager) Shutdown() {
	m.mu.Lock()
	sessions := m.sessions
	m.sessions = map[string]*session{}
	var kinds []string
	for kind := range m.harnessLogins {
		kinds = append(kinds, kind)
	}
	m.mu.Unlock()
	for _, kind := range kinds {
		m.CancelHarnessLogin(kind)
	}
	var wg sync.WaitGroup
	for _, s := range sessions {
		wg.Go(s.stop)
	}
	wg.Wait()
}

func (m *Manager) session(threadID string) (*session, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if s := m.sessions[threadID]; s != nil {
		return s, nil
	}
	a, err := m.store.AgentThread(threadID)
	if err != nil {
		return nil, err
	}
	if !IsAgentKind(a.Kind) {
		return nil, fmt.Errorf("thread %s is a %s thread", threadID, a.Kind)
	}
	s := newSession(m, threadID, a)
	m.sessions[threadID] = s
	go s.run()
	return s, nil
}

// Info reports whether claude is usable here and its models and account.
// Without a recent session to learn them from, it starts a throwaway claude
// just for the initialize handshake (no prompt, so no API use).
func (m *Manager) Info(ctx context.Context) protocol.AgentInfo {
	m.probeMu.Lock()
	defer m.probeMu.Unlock()
	if info, ok := m.cachedInfo(); ok {
		return info
	}
	home, _ := os.UserHomeDir()
	p, err := m.start(ctx, claude.Options{Dir: home})
	if err != nil {
		return protocol.AgentInfo{Error: err.Error(), Models: []protocol.AgentModel{}}
	}
	go func() {
		for range p.Messages() {
		}
	}()
	m.noteInit(p.Init())
	uctx, cancel := context.WithTimeout(ctx, controlTimeout)
	if u, err := p.Usage(uctx); err == nil {
		m.setLimits(limitsFromUsage(u))
	}
	cancel()
	p.Close()
	info, _ := m.cachedInfo()
	return info
}

func (m *Manager) cachedInfo() (protocol.AgentInfo, bool) {
	m.mu.Lock()
	fresh := !m.infoAt.IsZero() && time.Since(m.infoAt) <= infoTTL
	info := protocol.AgentInfo{Available: true, Models: m.models, Account: m.account, Limits: m.limits}
	m.mu.Unlock()
	if !fresh {
		return protocol.AgentInfo{}, false
	}
	info.Commands = m.visibleCommands()
	return info, true
}

func (m *Manager) initInfo() ([]protocol.AgentModel, *protocol.AgentAccount) {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.models, m.account
}

// startClaude launches the real CLI.
func (m *Manager) startClaude(ctx context.Context, o claude.Options) (process, error) {
	bin, env, err := m.claudeBinary(ctx)
	if err != nil {
		return nil, err
	}
	if m.noteBuild(ctx, bin, env) {
		go m.claudeChanged()
	}
	o.Binary, o.Env = bin, threadEnv(m.withToken(env), o.Env)
	return claude.Start(ctx, o)
}

// claudeBinary is the claude executable and the login-shell environment it
// runs with, looked up on first use. A failed lookup is retried next time,
// so installing claude doesn't need a daemon restart.
func (m *Manager) claudeBinary(ctx context.Context) (string, []string, error) {
	m.launchMu.Lock()
	defer m.launchMu.Unlock()
	if m.bin == "" {
		bin, err := claude.FindBinary(ctx)
		if err != nil {
			return "", nil, err
		}
		m.bin, m.env = bin, LoginEnv(ctx)
	}
	return m.bin, m.env, nil
}

// transcriptForkPoint reads the fork point from the claude config directory
// the thread's process was (or would be) started with.
func (m *Manager) transcriptForkPoint(sessionID, promptID string) (string, error) {
	m.launchMu.Lock()
	env := m.env
	m.launchMu.Unlock()
	return claude.ForkPoint(claude.ConfigDir(env), sessionID, promptID)
}

// LoginEnv returns the environment of the user's login shell, which is what
// they'd have in a terminal: systemd starts the daemon with a minimal PATH,
// and claude's tools inherit whatever we give it.
func LoginEnv(ctx context.Context) []string {
	shell := os.Getenv("SHELL")
	if shell == "" {
		return nil
	}
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	// The marker skips anything the profile prints before env runs.
	const marker = "\x00__everywhere_env__\x00"
	out, err := exec.CommandContext(ctx, shell, "-lc", `printf '\0__everywhere_env__\0'; env -0`).Output()
	if err != nil {
		return nil
	}
	_, after, ok := bytes.Cut(out, []byte(marker))
	if !ok {
		return nil
	}
	var env []string
	for _, kv := range bytes.Split(after, []byte{0}) {
		if bytes.IndexByte(kv, '=') > 0 {
			env = append(env, string(kv))
		}
	}
	return env
}

func errorMsg(message string) protocol.AgentErrorMsg {
	return protocol.AgentErrorMsg{T: "error", Message: message}
}

// IsAgentKind reports whether threads of kind run an agent: claude, or
// another agent through a harness.
func IsAgentKind(kind string) bool {
	if kind == protocol.ThreadClaude {
		return true
	}
	_, ok := harness.ByKind(kind)
	return ok
}
