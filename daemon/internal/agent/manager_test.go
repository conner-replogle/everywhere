package agent

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/conner-replogle/everywhere/daemon/internal/claude"
	"github.com/conner-replogle/everywhere/daemon/internal/protocol"
	"github.com/conner-replogle/everywhere/daemon/internal/store"
)

// fakeProc is a scripted claude process: tests push CLI output with emit and
// inspect what the session sent it.
type fakeProc struct {
	opts claude.Options
	msgs chan claude.Message

	mu         sync.Mutex
	sent       []claude.UserMessage
	responses  []claude.PermissionResult
	interrupts int
	modes      []string
	flags      []map[string]any
	closed     bool
	exitErr    error
	titles     func(desc string, persist bool) (string, error)
	titleReqs  []titleReq
	// rewind answers RewindFiles; nil means no checkpoint.
	rewind  func(id string, dryRun bool) claude.RewindFilesResult
	rewinds []string // "id" or "id dry"
}

type titleReq struct {
	desc    string
	persist bool
}

func (p *fakeProc) titleRequests() []titleReq {
	p.mu.Lock()
	defer p.mu.Unlock()
	return append([]titleReq(nil), p.titleReqs...)
}

func (p *fakeProc) Messages() <-chan claude.Message { return p.msgs }
func (p *fakeProc) Init() claude.InitResponse {
	return claude.InitResponse{
		Account: claude.Account{Email: "me@example.com"},
		Models: []claude.Model{{
			Value: "default", DisplayName: "Default",
			SupportsEffort: true, SupportedEffortLevels: []string{"low", "high", "max"}, SupportsAdaptiveThinking: true,
		}},
		Commands: []claude.SlashCommand{
			{Name: "review", Description: "Review a PR", ArgumentHint: "<pr>"},
			{Name: "compact", Description: "Compact the conversation"},
			{Name: "exit", Description: "Exit the REPL"},
		},
	}
}
func (p *fakeProc) Err() error { p.mu.Lock(); defer p.mu.Unlock(); return p.exitErr }
func (p *fakeProc) Send(m claude.UserMessage) error {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.sent = append(p.sent, m)
	return nil
}
func (p *fakeProc) Respond(_ *claude.PermissionRequest, r claude.PermissionResult) error {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.responses = append(p.responses, r)
	return nil
}
func (p *fakeProc) Interrupt(context.Context) error {
	p.mu.Lock()
	p.interrupts++
	p.mu.Unlock()
	p.emit(`{"type":"result","subtype":"error_during_execution","is_error":true}`)
	return nil
}
func (p *fakeProc) SetPermissionMode(_ context.Context, mode string) error {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.modes = append(p.modes, mode)
	return nil
}
func (p *fakeProc) SetModel(context.Context, string) error { return nil }
func (p *fakeProc) ApplyFlagSettings(_ context.Context, settings map[string]any) error {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.flags = append(p.flags, settings)
	return nil
}
func (p *fakeProc) Usage(context.Context) (claude.Usage, error) {
	used, resets := 42.0, "2026-09-24T03:00:00Z"
	return claude.Usage{RateLimitsAvailable: true, RateLimits: map[string]*claude.UsageRateLimit{
		"five_hour": {Utilization: &used, ResetsAt: &resets},
	}}, nil
}
func (p *fakeProc) ContextUsage(context.Context) (claude.ContextUsage, error) {
	return claude.ContextUsage{TotalTokens: 30_000, MaxTokens: 200_000}, nil
}
func (p *fakeProc) GenerateTitle(_ context.Context, desc string, persist bool) (string, error) {
	p.mu.Lock()
	p.titleReqs = append(p.titleReqs, titleReq{desc, persist})
	titles := p.titles
	p.mu.Unlock()
	if titles == nil {
		return "", nil
	}
	return titles(desc, persist)
}
func (p *fakeProc) RewindFiles(_ context.Context, id string, dryRun bool) (claude.RewindFilesResult, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	call := id
	if dryRun {
		call += " dry"
	}
	p.rewinds = append(p.rewinds, call)
	if p.rewind == nil {
		return claude.RewindFilesResult{Error: "No file checkpoint found for this message."}, nil
	}
	return p.rewind(id, dryRun), nil
}
func (p *fakeProc) Close() { p.exit(nil) }

func (p *fakeProc) exit(err error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if !p.closed {
		p.closed, p.exitErr = true, err
		close(p.msgs)
	}
}

// emit feeds one frame of CLI output, decoded the way the claude package
// would.
func (p *fakeProc) emit(frame string) {
	var m claude.Message
	if err := json.Unmarshal([]byte(frame), &m); err != nil {
		panic(err)
	}
	m.Raw = json.RawMessage(frame)
	if m.Type == "control_request" {
		var f struct {
			RequestID string                   `json:"request_id"`
			Request   claude.PermissionRequest `json:"request"`
		}
		_ = json.Unmarshal(m.Raw, &f)
		f.Request.ID = f.RequestID
		m.Permission = &f.Request
	}
	if m.Type == "control_cancel_request" {
		var f struct {
			RequestID string `json:"request_id"`
		}
		_ = json.Unmarshal(m.Raw, &f)
		m.CanceledRequestID = f.RequestID
	}
	p.msgs <- m
}

// fakeClient records frames.
type fakeClient struct {
	mu     sync.Mutex
	frames []any
}

func (c *fakeClient) Send(frame any) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.frames = append(c.frames, frame)
}

func (c *fakeClient) events() []protocol.AgentEvent {
	c.mu.Lock()
	defer c.mu.Unlock()
	var out []protocol.AgentEvent
	for _, f := range c.frames {
		if e, ok := f.(protocol.AgentEventMsg); ok {
			var ev protocol.AgentEvent
			_ = json.Unmarshal(e.Event, &ev)
			out = append(out, ev)
		}
	}
	return out
}

func (c *fakeClient) state() protocol.AgentState {
	c.mu.Lock()
	defer c.mu.Unlock()
	for i := len(c.frames) - 1; i >= 0; i-- {
		if s, ok := c.frames[i].(protocol.AgentStateMsg); ok {
			return s.State
		}
	}
	return protocol.AgentState{}
}

func (c *fakeClient) deltas() string {
	c.mu.Lock()
	defer c.mu.Unlock()
	var parts []string
	for _, f := range c.frames {
		if d, ok := f.(protocol.AgentDeltaMsg); ok {
			parts = append(parts, d.Key+"="+d.Text)
		}
	}
	return strings.Join(parts, " ")
}

func (c *fakeClient) errors() []string {
	c.mu.Lock()
	defer c.mu.Unlock()
	var out []string
	for _, f := range c.frames {
		if e, ok := f.(protocol.AgentErrorMsg); ok {
			out = append(out, e.Message)
		}
	}
	return out
}

func eventTypes(evs []protocol.AgentEvent) string {
	var parts []string
	for _, e := range evs {
		t := e.Type
		if e.Status != "" {
			t += ":" + e.Status
		}
		if e.Decision != "" {
			t += ":" + e.Decision
		}
		parts = append(parts, t)
	}
	return strings.Join(parts, " ")
}

func eventually(t *testing.T, what string, cond func() bool) {
	t.Helper()
	for deadline := time.Now().Add(5 * time.Second); time.Now().Before(deadline); time.Sleep(5 * time.Millisecond) {
		if cond() {
			return
		}
	}
	t.Fatalf("timed out waiting for %s", what)
}

type rig struct {
	t      *testing.T
	st     *store.Store
	m      *Manager
	thread string
	mu     sync.Mutex
	procs  []*fakeProc
	titles func(desc string, persist bool) (string, error)
}

func newHarness(t *testing.T) *rig {
	st, err := store.Open(filepath.Join(t.TempDir(), "test.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	projects, _ := st.ListProjects()
	th, err := st.CreateThread(projects[0].ID, "", protocol.ThreadClaude)
	if err != nil {
		t.Fatal(err)
	}
	h := &rig{t: t, st: st, thread: th.ID}
	h.m = NewManager(st, t.TempDir(), func() {})
	h.m.start = func(_ context.Context, o claude.Options) (process, error) {
		p := &fakeProc{opts: o, msgs: make(chan claude.Message, 100), titles: h.titles}
		h.mu.Lock()
		h.procs = append(h.procs, p)
		h.mu.Unlock()
		return p, nil
	}
	t.Cleanup(h.m.Shutdown)
	return h
}

func (h *rig) proc(i int) *fakeProc {
	h.t.Helper()
	eventually(h.t, "claude to start", func() bool { h.mu.Lock(); defer h.mu.Unlock(); return len(h.procs) > i })
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.procs[i]
}

func (h *rig) attach(afterSeq int64) *fakeClient {
	c := &fakeClient{}
	if err := h.m.Attach(h.thread, c, afterSeq, 0); err != nil {
		h.t.Fatal(err)
	}
	return c
}

func (h *rig) do(c *fakeClient, msg protocol.AgentClientMsg) { h.m.Handle(h.thread, c, msg) }

func (h *rig) waitStatus(c *fakeClient, status string) {
	h.t.Helper()
	eventually(h.t, "status "+status, func() bool { return c.state().Status == status })
}

func TestTurnLifecycle(t *testing.T) {
	h := newHarness(t)
	c := h.attach(0)
	h.do(c, protocol.AgentClientMsg{T: "send", Text: "fix the bug\nin main.go"})
	p := h.proc(0)
	h.waitStatus(c, "working")
	if p.opts.Resume != "" || p.opts.PermissionMode != "default" {
		t.Fatalf("started with %+v", p.opts)
	}

	p.emit(`{"type":"system","subtype":"init","session_id":"sess-1","model":"claude-x","permissionMode":"default"}`)
	p.emit(`{"type":"stream_event","event":{"type":"message_start","message":{"id":"msg_1"}}}`)
	p.emit(`{"type":"stream_event","event":{"type":"content_block_start","index":0,"content_block":{"type":"text"}}}`)
	p.emit(`{"type":"stream_event","event":{"type":"content_block_delta","index":0,"delta":{"type":"text_delta","text":"Look"}}}`)
	p.emit(`{"type":"stream_event","event":{"type":"content_block_delta","index":0,"delta":{"type":"text_delta","text":"ing"}}}`)
	eventually(t, "streamed text", func() bool { return c.deltas() == "msg_1:0=Look msg_1:0=ing" })
	// A client attaching mid-stream gets the text so far in its state.
	mid := h.attach(0)
	eventually(t, "mid-stream state", func() bool {
		s := mid.state()
		return len(s.Streaming) == 1 && s.Streaming[0].Text == "Looking" && s.Streaming[0].Key == "msg_1:0"
	})
	p.emit(`{"type":"assistant","uuid":"u1","message":{"id":"msg_1","content":[{"type":"text","text":"Looking"}]}}`)
	p.emit(`{"type":"assistant","uuid":"u2","message":{"id":"msg_1","content":[{"type":"tool_use","id":"toolu_1","name":"Read","input":{"file_path":"main.go"}}]}}`)
	p.emit(`{"type":"user","message":{"role":"user","content":[{"type":"tool_result","tool_use_id":"toolu_1","content":[{"type":"text","text":"package main"}]}]}}`)
	p.emit(`{"type":"result","subtype":"success","result":"done","total_cost_usd":0.01,"duration_ms":1200}`)
	h.waitStatus(c, "idle")

	evs := c.events()
	if got := eventTypes(evs); got != "turn:started user assistant tool toolResult turn:completed" {
		t.Fatalf("events = %s", got)
	}
	if evs[2].StreamKey != "msg_1:0" || evs[3].Name != "Read" || evs[4].Output != "package main" || evs[5].CostUSD != 0.01 {
		t.Fatalf("event details: %+v", evs)
	}
	if s := c.state(); len(s.Streaming) != 0 || s.SessionID != "sess-1" || s.ActiveModel != "claude-x" || s.Account.Email != "me@example.com" {
		t.Fatalf("state = %+v", s)
	}
	if len(p.sent) != 1 || p.sent[0].UUID != evs[1].ID {
		t.Fatalf("sent %+v; the prompt's uuid should match its event id", p.sent)
	}

	// The session id and title stick.
	a, _ := h.st.AgentThread(h.thread)
	th, _ := h.st.GetThread(h.thread)
	if a.SessionID != "sess-1" || th.Name != "fix the bug" {
		t.Fatalf("stored session %q, title %q", a.SessionID, th.Name)
	}
	if running, status := h.m.Status(h.thread); !running || status != "idle" {
		t.Fatalf("Status = %v %q", running, status)
	}
}

func TestReattachReplaysAfterSeq(t *testing.T) {
	h := newHarness(t)
	c := h.attach(0)
	h.do(c, protocol.AgentClientMsg{T: "send", Text: "hi"})
	p := h.proc(0)
	p.emit(`{"type":"result","subtype":"success"}`)
	h.waitStatus(c, "idle")

	// A client that saw the first two events only gets the rest.
	late := h.attach(2)
	eventually(t, "replay", func() bool { return late.state().Status == "idle" })
	if got := eventTypes(late.events()); got != "turn:completed" {
		t.Fatalf("replayed %s", got)
	}
}

func TestAttachLimitAndHistory(t *testing.T) {
	h := newHarness(t)
	c := h.attach(0)
	h.do(c, protocol.AgentClientMsg{T: "send", Text: "hi"})
	p := h.proc(0)
	p.emit(`{"type":"result","subtype":"success"}`)
	h.waitStatus(c, "idle")
	all := len(c.events())
	if all < 3 {
		t.Fatalf("only %d events", all)
	}

	// A new client asks for the newest event only, then pages back.
	late := &fakeClient{}
	if err := h.m.Attach(h.thread, late, 0, 1); err != nil {
		t.Fatal(err)
	}
	eventually(t, "replay", func() bool { return late.state().Status == "idle" })
	late.mu.Lock()
	first, synced := late.frames[0].(protocol.AgentEventMsg), late.frames[1].(protocol.AgentSyncedMsg)
	late.mu.Unlock()
	if first.Seq != int64(all) || !synced.Truncated {
		t.Fatalf("attach with limit 1: seq %d, truncated %v", first.Seq, synced.Truncated)
	}

	h.do(late, protocol.AgentClientMsg{T: "history", BeforeSeq: first.Seq, Limit: 1})
	h.do(late, protocol.AgentClientMsg{T: "history", BeforeSeq: 2})
	var pages []protocol.AgentHistoryMsg
	eventually(t, "history", func() bool {
		late.mu.Lock()
		defer late.mu.Unlock()
		pages = nil
		for _, f := range late.frames {
			if m, ok := f.(protocol.AgentHistoryMsg); ok {
				pages = append(pages, m)
			}
		}
		return len(pages) == 2
	})
	if e := pages[0].Events; len(e) != 1 || e[0].Seq != first.Seq-1 || !pages[0].More {
		t.Fatalf("page before %d: %+v", first.Seq, pages[0])
	}
	if e := pages[1].Events; len(e) != 1 || e[0].Seq != 1 || pages[1].More {
		t.Fatalf("page before 2: %+v", pages[1])
	}
}

func (h *rig) threadName() string {
	th, err := h.st.GetThread(h.thread)
	if err != nil {
		h.t.Fatal(err)
	}
	return th.Name
}

func TestTitleFromClaude(t *testing.T) {
	h := newHarness(t)
	h.titles = func(desc string, persist bool) (string, error) {
		if !persist {
			t.Errorf("a clear prompt was named again: %q", desc)
		}
		return "Hub websocket reconnect", nil
	}
	c := h.attach(0)
	h.do(c, protocol.AgentClientMsg{T: "send", Text: "the websocket in hub.go drops after a wifi change\nand never reconnects"})
	p := h.proc(0)
	eventually(t, "claude's title", func() bool { return h.threadName() == "Hub websocket reconnect" })
	if r := p.titleRequests(); len(r) != 1 || !strings.HasPrefix(r[0].desc, "the websocket in hub.go") {
		t.Fatalf("title requests %+v", r)
	}
	p.emit(`{"type":"assistant","uuid":"u1","message":{"id":"m1","content":[{"type":"text","text":"On it."}]}}`)
	p.emit(`{"type":"result","subtype":"success"}`)
	h.waitStatus(c, "idle")
	// Later prompts don't rename.
	h.do(c, protocol.AgentClientMsg{T: "send", Text: "and add a test"})
	eventually(t, "second prompt sent", func() bool { p.mu.Lock(); defer p.mu.Unlock(); return len(p.sent) == 2 })
	if n := len(p.titleRequests()); n != 1 {
		t.Fatalf("%d title requests", n)
	}
}

func TestVagueTitleRefinedAfterReply(t *testing.T) {
	h := newHarness(t)
	h.titles = func(desc string, persist bool) (string, error) {
		if persist {
			return "", nil // too little to go on
		}
		return "Login redirect loop", nil
	}
	c := h.attach(0)
	h.do(c, protocol.AgentClientMsg{T: "send", Text: "fix this"})
	p := h.proc(0)
	eventually(t, "stand-in name", func() bool { return h.threadName() == "fix this" })
	p.emit(`{"type":"assistant","uuid":"u1","message":{"id":"m1","content":[{"type":"text","text":"The login page redirects to itself because the session cookie is never set."}]}}`)
	p.emit(`{"type":"result","subtype":"success"}`)
	eventually(t, "refined title", func() bool { return h.threadName() == "Login redirect loop" })
	r := p.titleRequests()
	if len(r) != 2 || r[1].persist || !strings.Contains(r[1].desc, "fix this") || !strings.Contains(r[1].desc, "session cookie") {
		t.Fatalf("title requests %+v", r)
	}
}

func TestTitleNeverOverwritesRename(t *testing.T) {
	h := newHarness(t)
	release := make(chan struct{})
	h.titles = func(string, bool) (string, error) {
		<-release
		return "Generated name", nil
	}
	c := h.attach(0)
	h.do(c, protocol.AgentClientMsg{T: "send", Text: "the websocket in hub.go drops after a wifi change"})
	p := h.proc(0)
	eventually(t, "title requested", func() bool {
		return h.threadName() != "" && len(p.titleRequests()) == 1
	})
	if _, err := h.st.RenameThread(h.thread, "My name"); err != nil {
		t.Fatal(err)
	}
	close(release)
	p.emit(`{"type":"result","subtype":"success"}`)
	h.waitStatus(c, "idle")
	time.Sleep(50 * time.Millisecond)
	if n := h.threadName(); n != "My name" {
		t.Fatalf("name %q after the user renamed it", n)
	}
}

func TestPermissionPrompt(t *testing.T) {
	h := newHarness(t)
	c := h.attach(0)
	h.do(c, protocol.AgentClientMsg{T: "send", Text: "write it"})
	p := h.proc(0)
	p.emit(`{"type":"control_request","request_id":"r1","request":{"subtype":"can_use_tool","tool_name":"Write","tool_use_id":"toolu_1","input":{"file_path":"a"},"permission_suggestions":[{"type":"setMode","mode":"acceptEdits","destination":"session"}]}}`)
	h.waitStatus(c, "waiting")
	req := c.state().Pending[0]
	if req.ID != "r1" || req.Kind != "tool" || !req.CanAllowSession {
		t.Fatalf("pending = %+v", req)
	}
	if running, status := h.m.Status(h.thread); !running || status != "waiting" {
		t.Fatalf("thread list would show %v %q", running, status)
	}

	// Allowing for the session applies the suggestions: here, acceptEdits.
	h.do(c, protocol.AgentClientMsg{T: "respond", RequestID: "r1", Decision: "allowSession"})
	h.waitStatus(c, "working")
	if len(p.responses) != 1 || p.responses[0].Behavior != "allow" || len(p.responses[0].UpdatedPermissions) != 1 {
		t.Fatalf("responses = %+v", p.responses)
	}
	if s := c.state(); s.PermissionMode != "acceptEdits" || len(s.Pending) != 0 {
		t.Fatalf("state = %+v", s)
	}

	// A second answer to the same request is refused.
	h.do(c, protocol.AgentClientMsg{T: "respond", RequestID: "r1", Decision: "deny"})
	eventually(t, "error", func() bool { return len(c.errors()) == 1 })
}

func TestQuestionAnswersReachTool(t *testing.T) {
	h := newHarness(t)
	c := h.attach(0)
	h.do(c, protocol.AgentClientMsg{T: "send", Text: "ask me"})
	p := h.proc(0)
	p.emit(`{"type":"control_request","request_id":"q1","request":{"subtype":"can_use_tool","tool_name":"AskUserQuestion","tool_use_id":"toolu_q","input":{"questions":[{"question":"Which db?","header":"DB","options":[{"label":"sqlite"},{"label":"pg"}],"multiSelect":false}]}}}`)
	h.waitStatus(c, "waiting")
	if k := c.state().Pending[0].Kind; k != "question" {
		t.Fatalf("kind = %q", k)
	}
	h.do(c, protocol.AgentClientMsg{T: "respond", RequestID: "q1", Decision: "allow", Answers: map[string]string{"Which db?": "sqlite"}})
	h.waitStatus(c, "working")
	var input struct {
		Questions []any             `json:"questions"`
		Answers   map[string]string `json:"answers"`
	}
	if err := json.Unmarshal(p.responses[0].UpdatedInput, &input); err != nil || input.Answers["Which db?"] != "sqlite" || len(input.Questions) != 1 {
		t.Fatalf("updatedInput = %s", p.responses[0].UpdatedInput)
	}
}

func TestInterrupt(t *testing.T) {
	h := newHarness(t)
	c := h.attach(0)
	h.do(c, protocol.AgentClientMsg{T: "send", Text: "long task"})
	p := h.proc(0)
	p.emit(`{"type":"control_request","request_id":"r1","request":{"subtype":"can_use_tool","tool_name":"Bash","tool_use_id":"t","input":{}}}`)
	h.waitStatus(c, "waiting")
	h.do(c, protocol.AgentClientMsg{T: "interrupt"})
	h.waitStatus(c, "idle")
	if got := eventTypes(c.events()); got != "turn:started user request:canceled turn:interrupted" {
		t.Fatalf("events = %s", got)
	}
}

func TestNotify(t *testing.T) {
	h := newHarness(t)
	var mu sync.Mutex
	var got []string
	h.m.Notify = func(n protocol.HubNotify) {
		mu.Lock()
		defer mu.Unlock()
		if n.ThreadID != h.thread || n.T != "notify" {
			t.Errorf("notify %+v", n)
		}
		got = append(got, n.Kind+":"+n.Tool)
	}
	notified := func(want string) {
		t.Helper()
		eventually(t, "notifications "+want, func() bool {
			mu.Lock()
			defer mu.Unlock()
			return strings.Join(got, " ") == want
		})
	}
	c := h.attach(0)
	h.do(c, protocol.AgentClientMsg{T: "send", Text: "go"})
	p := h.proc(0)
	p.emit(`{"type":"control_request","request_id":"r1","request":{"subtype":"can_use_tool","tool_name":"Bash","tool_use_id":"t1","input":{}}}`)
	notified("permission:Bash")
	h.do(c, protocol.AgentClientMsg{T: "respond", RequestID: "r1", Decision: "allow"})
	p.emit(`{"type":"control_request","request_id":"q1","request":{"subtype":"can_use_tool","tool_name":"AskUserQuestion","tool_use_id":"t2","input":{}}}`)
	notified("permission:Bash question:")
	h.do(c, protocol.AgentClientMsg{T: "respond", RequestID: "q1", Decision: "allow", Answers: map[string]string{}})
	p.emit(`{"type":"result","subtype":"success"}`)
	notified("permission:Bash question: done:")

	// An interrupted turn was the user's doing: nothing to tell them.
	h.do(c, protocol.AgentClientMsg{T: "send", Text: "again"})
	h.waitStatus(c, "working")
	h.do(c, protocol.AgentClientMsg{T: "interrupt"})
	h.waitStatus(c, "idle")
	time.Sleep(50 * time.Millisecond)
	notified("permission:Bash question: done:")
}

func TestCrashThenResume(t *testing.T) {
	h := newHarness(t)
	c := h.attach(0)
	h.do(c, protocol.AgentClientMsg{T: "send", Text: "go"})
	p := h.proc(0)
	p.emit(`{"type":"system","subtype":"init","session_id":"sess-1"}`)
	p.exit(errors.New("claude: exit status 1: boom"))
	h.waitStatus(c, "error")
	if s := c.state(); !strings.Contains(s.Error, "boom") {
		t.Fatalf("error = %q", s.Error)
	}
	if got := eventTypes(c.events()); got != "turn:started user turn:error" {
		t.Fatalf("events = %s", got)
	}

	// The next prompt starts a new process resuming the conversation.
	h.do(c, protocol.AgentClientMsg{T: "send", Text: "again"})
	if p2 := h.proc(1); p2.opts.Resume != "sess-1" {
		t.Fatalf("restarted with %+v", p2.opts)
	}
	h.waitStatus(c, "working")
}

func TestRestart(t *testing.T) {
	h := newHarness(t)
	c := h.attach(0)
	h.do(c, protocol.AgentClientMsg{T: "send", Text: "go"})
	p := h.proc(0)
	p.emit(`{"type":"system","subtype":"init","session_id":"sess-1"}`)
	h.waitStatus(c, "working")

	// Mid-turn: the turn ends and a new process resumes the conversation.
	h.do(c, protocol.AgentClientMsg{T: "restart"})
	if p2 := h.proc(1); p2.opts.Resume != "sess-1" {
		t.Fatalf("restarted with %+v", p2.opts)
	}
	h.waitStatus(c, "idle")
	p.mu.Lock()
	closed := p.closed
	p.mu.Unlock()
	if !closed {
		t.Fatal("the old process is still running")
	}
	if got := eventTypes(c.events()); got != "turn:started user turn:interrupted notice" {
		t.Fatalf("events = %s", got)
	}
}

func TestThreadArgsPerProcess(t *testing.T) {
	h := newHarness(t)
	var mu sync.Mutex
	granted, released := 0, 0
	h.m.ThreadArgs = func(threadID, projectID string) (Launch, func(), error) {
		mu.Lock()
		defer mu.Unlock()
		if threadID != h.thread || projectID == "" {
			t.Errorf("ThreadArgs(%q, %q)", threadID, projectID)
		}
		granted++
		n := granted
		return Launch{Args: []string{"--mcp-config", "cfg" + strconv.Itoa(n)}}, func() {
			mu.Lock()
			released++
			mu.Unlock()
		}, nil
	}
	count := func() (int, int) { mu.Lock(); defer mu.Unlock(); return granted, released }

	c := h.attach(0)
	h.do(c, protocol.AgentClientMsg{T: "send", Text: "go"})
	p := h.proc(0)
	if got := strings.Join(p.opts.Args, " "); got != "--mcp-config cfg1" {
		t.Fatalf("args = %q", got)
	}
	p.exit(errors.New("boom"))
	eventually(t, "release after exit", func() bool { _, r := count(); return r == 1 })

	// A restarted process gets its own grant, released when the thread goes.
	h.do(c, protocol.AgentClientMsg{T: "send", Text: "again"})
	if p2 := h.proc(1); strings.Join(p2.opts.Args, " ") != "--mcp-config cfg2" {
		t.Fatalf("restart args = %q", p2.opts.Args)
	}
	h.m.Kill(h.thread)
	if g, r := count(); g != 2 || r != 2 {
		t.Fatalf("granted %d, released %d", g, r)
	}
}

func TestIdleProcessIsStopped(t *testing.T) {
	h := newHarness(t)
	h.m.IdleTimeout = 50 * time.Millisecond
	c := h.attach(0)
	h.do(c, protocol.AgentClientMsg{T: "send", Text: "hi"})
	p := h.proc(0)
	p.emit(`{"type":"result","subtype":"success"}`)
	h.waitStatus(c, "stopped")
	if s := c.state(); s.Error != "" {
		t.Fatalf("idle stop reported an error: %q", s.Error)
	}
	if running, _ := h.m.Status(h.thread); running {
		t.Fatal("still running")
	}
}

func TestSetModeWhileStopped(t *testing.T) {
	h := newHarness(t)
	c := h.attach(0)
	h.do(c, protocol.AgentClientMsg{T: "setMode", Mode: "plan"})
	eventually(t, "mode", func() bool { return c.state().PermissionMode == "plan" })
	h.do(c, protocol.AgentClientMsg{T: "setMode", Mode: "yolo"})
	eventually(t, "error", func() bool { return len(c.errors()) == 1 })

	h.do(c, protocol.AgentClientMsg{T: "send", Text: "plan it"})
	if p := h.proc(0); p.opts.PermissionMode != "plan" {
		t.Fatalf("started with mode %q", p.opts.PermissionMode)
	}
}

func TestClipJSON(t *testing.T) {
	big := strings.Repeat("x", 100<<10)
	raw, _ := json.Marshal(map[string]string{"file_path": "a.go", "content": big})
	out := clipJSON(raw)
	var v map[string]string
	if err := json.Unmarshal(out, &v); err != nil || v["file_path"] != "a.go" || len(v["content"]) > maxInputString+64 {
		t.Fatalf("clipped to %d bytes: %v", len(out), err)
	}
}

func TestInfoProbesOnceThenCaches(t *testing.T) {
	h := newHarness(t)
	info := h.m.Info(context.Background())
	if !info.Available || len(info.Models) != 1 || info.Account == nil || info.Account.Email != "me@example.com" {
		t.Fatalf("Info = %+v", info)
	}
	p := h.proc(0)
	eventually(t, "probe to close", func() bool { p.mu.Lock(); defer p.mu.Unlock(); return p.closed })
	h.m.Info(context.Background())
	h.mu.Lock()
	n := len(h.procs)
	h.mu.Unlock()
	if n != 1 {
		t.Fatalf("second Info started claude again (%d starts)", n)
	}
}

func TestInfoReportsMissingClaude(t *testing.T) {
	h := newHarness(t)
	h.m.start = func(context.Context, claude.Options) (process, error) { return nil, claude.ErrNotInstalled }
	if info := h.m.Info(context.Background()); info.Available || !strings.Contains(info.Error, "not installed") {
		t.Fatalf("Info = %+v", info)
	}
}

// gitRepo makes a one-commit repository on branch main.
func gitRepo(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	for _, args := range [][]string{
		{"init", "-q", "-b", "main"},
		{"-c", "user.name=t", "-c", "user.email=t@t", "commit", "-q", "--allow-empty", "-m", "init"},
	} {
		if out, err := exec.Command("git", append([]string{"-C", dir}, args...)...).CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
	}
	return dir
}

// claudeThreadIn adds a project for dir and a claude thread in it.
func (h *rig) claudeThreadIn(dir string) string {
	h.t.Helper()
	p, err := h.st.CreateProject(dir, "")
	if err != nil {
		h.t.Fatal(err)
	}
	th, err := h.st.CreateThread(p.ID, "", protocol.ThreadClaude)
	if err != nil {
		h.t.Fatal(err)
	}
	return th.ID
}

func TestWorktreeWorkspace(t *testing.T) {
	h := newHarness(t)
	repo := gitRepo(t)
	h.thread = h.claudeThreadIn(repo)
	c := h.attach(0)

	h.do(c, protocol.AgentClientMsg{T: "setWorkspace", Workspace: "worktree", BaseBranch: "main"})
	eventually(t, "worktree mode", func() bool { return c.state().Workspace.Mode == "worktree" })
	h.do(c, protocol.AgentClientMsg{T: "send", Text: "hi"})
	p := h.proc(0)
	h.waitStatus(c, "working")

	ws := c.state().Workspace
	if !ws.Locked || ws.Branch != "everywhere/"+h.thread || !strings.HasPrefix(p.opts.Dir, h.m.WorktreeDir) || p.opts.Dir != ws.Path {
		t.Fatalf("workspace %+v, claude ran in %q", ws, p.opts.Dir)
	}
	if _, err := os.Stat(filepath.Join(ws.Path, ".git")); err != nil {
		t.Fatalf("no worktree at %s: %v", ws.Path, err)
	}
	if got := eventTypes(c.events()); !strings.Contains(got, "notice") {
		t.Fatalf("no worktree notice in %s", got)
	}

	// Locked once started.
	h.do(c, protocol.AgentClientMsg{T: "setWorkspace", Workspace: "local"})
	eventually(t, "lock error", func() bool { return len(c.errors()) == 1 })

	// Deleting the thread removes the worktree but keeps the branch.
	a, _ := h.st.AgentThread(h.thread)
	h.m.Remove(h.thread, a, false)
	if _, err := os.Stat(ws.Path); !os.IsNotExist(err) {
		t.Fatalf("worktree survived: %v", err)
	}
	out, _ := exec.Command("git", "-C", repo, "branch", "--list", ws.Branch).Output()
	if !strings.Contains(string(out), ws.Branch) {
		t.Fatal("branch was deleted with the worktree")
	}
}

func TestWorktreeNeedsGit(t *testing.T) {
	h := newHarness(t)
	h.thread = h.claudeThreadIn(t.TempDir())
	c := h.attach(0)
	h.do(c, protocol.AgentClientMsg{T: "setWorkspace", Workspace: "worktree"})
	eventually(t, "error", func() bool { return len(c.errors()) == 1 })
	if !strings.Contains(c.errors()[0], "git repository") || c.state().Workspace.Mode != "local" {
		t.Fatalf("errors %v, workspace %+v", c.errors(), c.state().Workspace)
	}
}

func TestAttachments(t *testing.T) {
	h := newHarness(t)
	img, err := h.m.SaveUpload(h.thread, "img00001", "shot.png", "image/png", 4, strings.NewReader("\x89PNG"))
	if err != nil || img.Kind != "image" {
		t.Fatalf("image upload: %+v, %v", img, err)
	}
	doc, err := h.m.SaveUpload(h.thread, "doc00001", "../../notes.txt", "text/plain", 5, strings.NewReader("hello"))
	if err != nil || doc.Kind != "file" || doc.Name != "notes.txt" {
		t.Fatalf("file upload: %+v, %v", doc, err)
	}
	if _, err := h.m.SaveUpload(h.thread, "short001", "a.txt", "text/plain", 10, strings.NewReader("abc")); err == nil {
		t.Fatal("accepted an upload shorter than its declared size")
	}
	if _, err := h.m.SaveUpload(h.thread, "big00001", "a.png", "image/png", MaxImageBytes+1, strings.NewReader("")); err == nil {
		t.Fatal("accepted an oversized image")
	}

	c := h.attach(0)
	h.do(c, protocol.AgentClientMsg{T: "send", Text: "look", Attachments: []string{img.ID, doc.ID}})
	p := h.proc(0)
	h.waitStatus(c, "working")
	p.mu.Lock()
	content := p.sent[0].Content
	p.mu.Unlock()
	if len(content) != 2 || content[0].Type != "image" || content[0].Source.MediaType != "image/png" {
		t.Fatalf("content = %+v", content)
	}
	text := content[1].Text
	if !strings.HasPrefix(text, "look\n\n") || !strings.Contains(text, `[Attached file "notes.txt" is saved at: `) {
		t.Fatalf("prompt text = %q", text)
	}
	if len(p.opts.AddDirs) != 1 || !strings.Contains(text, p.opts.AddDirs[0]) {
		t.Fatalf("claude can't reach the attachments: add dirs %v", p.opts.AddDirs)
	}
	var user protocol.AgentEvent
	for _, e := range c.events() {
		if e.Type == "user" {
			user = e
		}
	}
	if len(user.Attachments) != 2 || user.Attachments[1].Name != "notes.txt" {
		t.Fatalf("user event attachments = %+v", user.Attachments)
	}

	h.do(c, protocol.AgentClientMsg{T: "send", Attachments: []string{"missing01"}})
	eventually(t, "missing attachment error", func() bool { return len(c.errors()) == 1 })
}

func TestContextUsage(t *testing.T) {
	h := newHarness(t)
	c := h.attach(0)
	h.do(c, protocol.AgentClientMsg{T: "send", Text: "hi"})
	p := h.proc(0)
	eventually(t, "context", func() bool { return c.state().Context != nil })
	if u := c.state().Context; u.Used != 30_000 || u.Max != 200_000 || u.Percentage != 15 {
		t.Fatalf("context = %+v", u)
	}
	// Live estimate from the next API call's usage.
	p.emit(`{"type":"stream_event","event":{"type":"message_start","message":{"id":"m","usage":{"input_tokens":10,"cache_read_input_tokens":40000,"cache_creation_input_tokens":0}}}}`)
	eventually(t, "live context", func() bool { return c.state().Context.Used == 40_010 })
	// Stopped threads still show the last known usage.
	if a, _ := h.st.AgentThread(h.thread); !strings.Contains(string(a.Context), `"used":30000`) {
		t.Fatalf("stored context = %s", a.Context)
	}
}

func TestContinueAfterUpdate(t *testing.T) {
	h := newHarness(t)
	c := h.attach(0)
	h.do(c, protocol.AgentClientMsg{T: "send", Text: "long task"})
	p := h.proc(0)
	p.emit(`{"type":"system","subtype":"init","session_id":"sess-1"}`)
	h.waitStatus(c, "working")
	eventually(t, "session id", func() bool { return c.state().SessionID == "sess-1" })

	h.m.MarkForContinuation()
	h.m.Shutdown()
	if a, _ := h.st.AgentThread(h.thread); !a.Continue {
		t.Fatal("thread wasn't marked to continue")
	}

	// The restarted daemon picks the turn back up, once.
	h.m = NewManager(h.st, t.TempDir(), func() {})
	h.m.start = func(_ context.Context, o claude.Options) (process, error) {
		np := &fakeProc{opts: o, msgs: make(chan claude.Message, 100)}
		h.mu.Lock()
		h.procs = append(h.procs, np)
		h.mu.Unlock()
		return np, nil
	}
	t.Cleanup(h.m.Shutdown)
	h.m.ContinueMarked()
	p2 := h.proc(1)
	eventually(t, "continuation prompt", func() bool {
		p2.mu.Lock()
		defer p2.mu.Unlock()
		return len(p2.sent) == 1 && p2.sent[0].Content[0].Text == continuePrompt
	})
	if p2.opts.Resume != "sess-1" {
		t.Fatalf("continued without resuming: %+v", p2.opts)
	}
	if a, _ := h.st.AgentThread(h.thread); a.Continue {
		t.Fatal("continue mark wasn't cleared")
	}
}

func TestCommandsSuggestionsAndLimits(t *testing.T) {
	h := newHarness(t)
	c := h.attach(0)
	h.do(c, protocol.AgentClientMsg{T: "send", Text: "hi"})
	p := h.proc(0)
	if !p.opts.PromptSuggestions {
		t.Fatal("claude started without prompt suggestions")
	}
	eventually(t, "limits from get_usage", func() bool {
		l := c.state().Limits
		return len(l) == 1 && l[0].Window == "five_hour" && l[0].Used == 0.42 && l[0].ResetsAt > 0
	})
	if m := c.state().Models[0]; len(m.EffortLevels) != 3 || !m.Thinking {
		t.Fatalf("model = %+v", m)
	}

	// Terminal-only commands are hidden once claude names them.
	p.emit(`{"type":"system","subtype":"init","session_id":"s","terminal_slash_commands":["exit"]}`)
	p.emit(`{"type":"result","subtype":"success"}`)
	h.waitStatus(c, "idle")
	var names []string
	for _, cmd := range c.state().Commands {
		names = append(names, cmd.Name)
	}
	if strings.Join(names, ",") != "compact,review" {
		t.Fatalf("commands = %v", names)
	}

	// A suggestion arrives after the turn and goes away when the next starts.
	p.emit(`{"type":"prompt_suggestion","suggestion":"run the tests","uuid":"u","session_id":"s"}`)
	eventually(t, "suggestion", func() bool { return c.state().Suggestion == "run the tests" })
	p.emit(`{"type":"rate_limit_event","rate_limit_info":{"unifiedWindows":{"five_hour":{"utilization":0.5,"resetsAt":1790215800},"seven_day":{"utilization":0.1,"resetsAt":1790236800}}}}`)
	h.do(c, protocol.AgentClientMsg{T: "send", Text: "run the tests"})
	eventually(t, "suggestion cleared", func() bool { return c.state().Suggestion == "" })
	eventually(t, "limits from rate_limit_event", func() bool {
		l := c.state().Limits
		return len(l) == 2 && l[0].Window == "five_hour" && l[0].Used == 0.5 && l[1].ResetsAt == 1790236800000
	})

	// Local command output lands in the log.
	p.emit(`{"type":"system","subtype":"local_command_output","content":"Total cost: $0.01"}`)
	eventually(t, "command output", func() bool {
		evs := c.events()
		return len(evs) > 0 && evs[len(evs)-1].Type == "commandOutput" && evs[len(evs)-1].Text == "Total cost: $0.01"
	})
}

func TestEffortAndThinking(t *testing.T) {
	h := newHarness(t)
	c := h.attach(0)
	h.waitStatus(c, "stopped")
	if s := c.state(); !s.Thinking || s.Effort != "" {
		t.Fatalf("defaults: effort %q thinking %v", s.Effort, s.Thinking)
	}
	off := false
	h.do(c, protocol.AgentClientMsg{T: "setEffort", Effort: "max"})
	h.do(c, protocol.AgentClientMsg{T: "setThinking", Thinking: &off})
	h.do(c, protocol.AgentClientMsg{T: "setEffort", Effort: "ludicrous"})
	eventually(t, "bad effort refused", func() bool { return len(c.errors()) == 1 })

	// Stored settings apply when claude starts.
	h.do(c, protocol.AgentClientMsg{T: "send", Text: "hi"})
	p := h.proc(0)
	if p.opts.Settings["effortLevel"] != "max" || p.opts.Settings["alwaysThinkingEnabled"] != false {
		t.Fatalf("started with settings %v", p.opts.Settings)
	}

	// While running, changes go through apply_flag_settings.
	on := true
	h.do(c, protocol.AgentClientMsg{T: "setEffort", Effort: ""})
	h.do(c, protocol.AgentClientMsg{T: "setThinking", Thinking: &on})
	eventually(t, "flag settings", func() bool {
		p.mu.Lock()
		defer p.mu.Unlock()
		return len(p.flags) == 2
	})
	p.mu.Lock()
	flags := p.flags
	p.mu.Unlock()
	if v, ok := flags[0]["effortLevel"]; !ok || v != nil {
		t.Fatalf("clearing effort sent %v", flags[0])
	}
	if flags[1]["alwaysThinkingEnabled"] != true {
		t.Fatalf("thinking on sent %v", flags[1])
	}
	// Stored after claude accepts the change.
	eventually(t, "stored settings", func() bool {
		a, _ := h.st.AgentThread(h.thread)
		return a.Effort == "" && a.Thinking
	})
}

// twoTurns runs two completed turns on proc 0 and returns the client and
// the prompts' event ids.
func (h *rig) twoTurns() (*fakeClient, [2]string) {
	h.t.Helper()
	c := h.attach(0)
	var ids [2]string
	for i, text := range []string{"first", "second"} {
		h.do(c, protocol.AgentClientMsg{T: "send", Text: text})
		p := h.proc(0)
		if i == 0 {
			p.emit(`{"type":"system","subtype":"init","session_id":"sess-1"}`)
		}
		p.emit(`{"type":"assistant","uuid":"a` + text + `","message":{"id":"m","content":[{"type":"text","text":"ok"}]}}`)
		p.emit(`{"type":"result","subtype":"success"}`)
		eventually(h.t, "the turn to end", func() bool {
			return strings.Count(eventTypes(c.events()), "turn:completed") == i+1 && c.state().Status == "idle"
		})
		for _, e := range c.events() {
			if e.Type == "user" && e.Text == text {
				ids[i] = e.ID
			}
		}
	}
	return c, ids
}

func TestRewindForksBeforeThePrompt(t *testing.T) {
	h := newHarness(t)
	var asked []string
	h.m.forkPoint = func(sessionID, promptID string) (string, error) {
		asked = append(asked, sessionID+" "+promptID)
		return "entry-before", nil
	}
	c, ids := h.twoTurns()

	h.do(c, protocol.AgentClientMsg{T: "rewind", ID: ids[1]})
	eventually(t, "the rewind event", func() bool {
		evs := c.events()
		return evs[len(evs)-1].Type == "rewind"
	})
	if errs := c.errors(); len(errs) > 0 {
		t.Fatalf("errors: %v", errs)
	}
	if len(asked) != 1 || asked[0] != "sess-1 "+ids[1] {
		t.Fatalf("fork point asked for %v", asked)
	}
	h.waitStatus(c, "stopped")
	if !h.proc(0).closed || len(h.proc(0).rewinds) != 0 {
		t.Fatalf("the process should close without touching files: %+v", h.proc(0).rewinds)
	}

	// The log keeps the first turn, then the rewind; seqs keep counting up.
	evs, _, _ := h.st.AgentEvents(h.thread, 0, 0, 100)
	var types []string
	var rw protocol.AgentEvent
	for _, e := range evs {
		var ev protocol.AgentEvent
		_ = json.Unmarshal(e.Event, &ev)
		types = append(types, ev.Type)
		rw = ev
	}
	if got := strings.Join(types, " "); got != "turn user assistant turn rewind" {
		t.Fatalf("log = %s", got)
	}
	if rw.ID != ids[1] || rw.Text != "second" || rw.FromSeq != 5 || evs[len(evs)-1].Seq != 9 {
		t.Fatalf("rewind = %+v at seq %d", rw, evs[len(evs)-1].Seq)
	}

	// The next prompt resumes a fork at the entry before the prompt.
	h.do(c, protocol.AgentClientMsg{T: "send", Text: "again"})
	p := h.proc(1)
	if p.opts.Resume != "sess-1" || p.opts.ResumeAt != "entry-before" || !p.opts.ForkSession || !p.opts.FileCheckpointing {
		t.Fatalf("restarted with %+v", p.opts)
	}
	// The fork's session id replaces the old one and ends the rollback.
	p.emit(`{"type":"system","subtype":"init","session_id":"sess-2"}`)
	eventually(t, "the fork's session", func() bool { return c.state().SessionID == "sess-2" })
	if a, _ := h.st.AgentThread(h.thread); a.SessionID != "sess-2" || a.ResumeAt != "" {
		t.Fatalf("stored %q at %q", a.SessionID, a.ResumeAt)
	}
}

func TestRewindFirstPromptStartsOver(t *testing.T) {
	h := newHarness(t)
	h.m.forkPoint = func(string, string) (string, error) { return "", nil }
	c, ids := h.twoTurns()
	h.do(c, protocol.AgentClientMsg{T: "rewind", ID: ids[0]})
	h.waitStatus(c, "stopped")
	h.do(c, protocol.AgentClientMsg{T: "send", Text: "again"})
	if p := h.proc(1); p.opts.Resume != "" || p.opts.ForkSession {
		t.Fatalf("restarted with %+v", p.opts)
	}
}

func TestRewindFiles(t *testing.T) {
	h := newHarness(t)
	h.m.forkPoint = func(string, string) (string, error) { return "entry-before", nil }
	c, ids := h.twoTurns()
	p := h.proc(0)
	p.mu.Lock()
	p.rewind = func(id string, dryRun bool) claude.RewindFilesResult {
		if dryRun {
			return claude.RewindFilesResult{CanRewind: true, FilesChanged: []string{"a.go", "b.go"}}
		}
		return claude.RewindFilesResult{CanRewind: true}
	}
	p.mu.Unlock()

	h.do(c, protocol.AgentClientMsg{T: "rewind", ID: ids[1], Files: true})
	eventually(t, "the rewind event", func() bool {
		evs := c.events()
		return evs[len(evs)-1].Type == "rewind"
	})
	evs := c.events()
	if rw := evs[len(evs)-1]; rw.FilesRestored != 2 {
		t.Fatalf("rewind = %+v", rw)
	}
	if got := strings.Join(p.rewinds, ","); got != ids[1]+" dry,"+ids[1] {
		t.Fatalf("RewindFiles calls = %s", got)
	}
}

func TestRewindFilesWithoutCheckpointChangesNothing(t *testing.T) {
	h := newHarness(t)
	h.m.forkPoint = func(string, string) (string, error) { return "entry-before", nil }
	c, ids := h.twoTurns()
	h.do(c, protocol.AgentClientMsg{T: "rewind", ID: ids[1], Files: true})
	eventually(t, "an error", func() bool { return len(c.errors()) == 1 })
	if !strings.Contains(c.errors()[0], "No file checkpoint") {
		t.Fatalf("error = %q", c.errors()[0])
	}
	if a, _ := h.st.AgentThread(h.thread); a.ResumeAt != "" || h.proc(0).closed {
		t.Fatalf("a failed rewind changed the thread: resumeAt %q", a.ResumeAt)
	}
	if got := eventTypes(c.events()); strings.Contains(got, "rewind") {
		t.Fatalf("events = %s", got)
	}
}

func TestRewindDuringTurnIsRefused(t *testing.T) {
	h := newHarness(t)
	h.m.forkPoint = func(string, string) (string, error) { return "entry-before", nil }
	c, ids := h.twoTurns()
	h.do(c, protocol.AgentClientMsg{T: "send", Text: "third"})
	h.waitStatus(c, "working")
	h.do(c, protocol.AgentClientMsg{T: "rewind", ID: ids[0]})
	eventually(t, "an error", func() bool { return len(c.errors()) == 1 })
}

func TestClaudeUpdateWaitsForIdle(t *testing.T) {
	h := newHarness(t)
	c := h.attach(0)
	h.do(c, protocol.AgentClientMsg{T: "send", Text: "hello"})
	p := h.proc(0)
	h.waitStatus(c, "working")

	// Claude is updated mid-turn: the turn carries on.
	h.m.mu.Lock()
	h.m.build, h.m.version = "new-build", "9.9.9"
	h.m.mu.Unlock()
	h.m.claudeChanged()
	h.m.State(h.thread) // after the session has seen the change
	p.mu.Lock()
	closed := p.closed
	p.mu.Unlock()
	if closed {
		t.Fatal("a working claude was stopped for the update")
	}

	// Once idle, it makes way for the new build.
	p.emit(`{"type":"result","subtype":"success","result":"done"}`)
	h.waitStatus(c, "stopped")
	if v := c.state().ClaudeVersion; v != "9.9.9" {
		t.Errorf("claudeVersion = %q, want the new build's", v)
	}
	h.do(c, protocol.AgentClientMsg{T: "send", Text: "again"})
	h.waitStatus(c, "working")
}

func (p *fakeProc) sentMessages() []claude.UserMessage {
	p.mu.Lock()
	defer p.mu.Unlock()
	return append([]claude.UserMessage(nil), p.sent...)
}

func TestProcessEvents(t *testing.T) {
	h := newHarness(t)
	c := h.attach(0)
	h.do(c, protocol.AgentClientMsg{T: "send", Text: "start the dev server"})
	p := h.proc(0)
	h.waitStatus(c, "working")

	// During a turn, one claude asked for joins the turn.
	h.m.ProcessEvent(h.thread, "dev", "Reached Ready", "<process-event>ready</process-event>", true)
	eventually(t, "joined the turn", func() bool { return len(p.sentMessages()) == 2 })
	if got := p.sentMessages()[1].Content[0].Text; got != "<process-event>ready</process-event>" {
		t.Fatalf("sent %q", got)
	}
	// One it didn't ask for waits, even during a turn.
	h.m.ProcessEvent(h.thread, "dev", "Compiled", "<process-event>compiled</process-event>", false)
	p.emit(`{"type":"result","subtype":"success"}`)
	h.waitStatus(c, "idle")
	if n := len(p.sentMessages()); n != 2 {
		t.Fatalf("a quiet event was sent during the turn: %d messages", n)
	}

	// Idle and not asked for: it waits for the next prompt too.
	h.m.ProcessEvent(h.thread, "dev", "Exited 1", "<process-event>exit</process-event>", false)
	eventually(t, "event shown", func() bool {
		evs := c.events()
		return len(evs) > 0 && evs[len(evs)-1].Type == "process" && evs[len(evs)-1].Status == "held"
	})
	if n := len(p.sentMessages()); n != 2 {
		t.Fatalf("a held event was sent: %d messages", n)
	}
	h.do(c, protocol.AgentClientMsg{T: "send", Text: "what happened?"})
	eventually(t, "prompt sent", func() bool { return len(p.sentMessages()) == 3 })
	content := p.sentMessages()[2].Content
	if len(content) != 3 || content[0].Text != "<process-event>compiled</process-event>" ||
		content[1].Text != "<process-event>exit</process-event>" || content[2].Text != "what happened?" {
		t.Fatalf("prompt content %+v", content)
	}
	p.emit(`{"type":"result","subtype":"success"}`)
	h.waitStatus(c, "idle")

	// Idle and asked for: it starts a turn, even after claude stopped.
	p.Close()
	h.waitStatus(c, "stopped")
	h.m.ProcessEvent(h.thread, "tests", "Exited 0", "<process-event>tests passed</process-event>", true)
	p2 := h.proc(1)
	eventually(t, "woke claude", func() bool { return len(p2.sentMessages()) == 1 })
	if got := p2.sentMessages()[0].Content[0].Text; got != "<process-event>tests passed</process-event>" {
		t.Fatalf("sent %q", got)
	}
	h.waitStatus(c, "working")
}

func TestSignedOut(t *testing.T) {
	h := newHarness(t)
	var mu sync.Mutex
	var notified []string
	authChanges := 0
	h.m.Notify = func(n protocol.HubNotify) {
		mu.Lock()
		defer mu.Unlock()
		notified = append(notified, n.Kind)
	}
	h.m.AuthChanged = func() {
		mu.Lock()
		defer mu.Unlock()
		authChanges++
	}
	problem := func() string {
		h.m.mu.Lock()
		defer h.m.mu.Unlock()
		return h.m.authProblem
	}
	c := h.attach(0)
	h.do(c, protocol.AgentClientMsg{T: "send", Text: "hi"})
	p := h.proc(0)
	p.emit(`{"type":"assistant","uuid":"u1","error":"authentication_failed","message":{"id":"m1","content":[{"type":"text","text":"Not logged in · Please run /login"}]}}`)
	p.emit(`{"type":"result","subtype":"success","is_error":true,"result":"Not logged in · Please run /login"}`)
	h.waitStatus(c, "idle")

	evs := c.events()
	if last := evs[len(evs)-1]; last.Status != "error" || last.Kind != "signedOut" || last.Text != "Not logged in" {
		t.Fatalf("turn end = %+v", last)
	}
	if got := problem(); got != "Not logged in" {
		t.Fatalf("auth problem = %q", got)
	}
	eventually(t, "a signedOut notice, not a generic error", func() bool {
		mu.Lock()
		defer mu.Unlock()
		return strings.Join(notified, " ") == "signedOut" && authChanges == 1
	})

	// Signing in moves the idle thread to a claude with the new credentials.
	h.m.signedIn()
	h.waitStatus(c, "stopped")
	if got := problem(); got != "" {
		t.Fatalf("auth problem after sign-in = %q", got)
	}
	h.do(c, protocol.AgentClientMsg{T: "send", Text: "again"})
	p2 := h.proc(1)
	p2.emit(`{"type":"result","subtype":"success"}`)
	h.waitStatus(c, "idle")
	if running, _ := h.m.Status(h.thread); !running {
		t.Fatal("the new process was stopped too")
	}

	// A turn that gets through clears a problem reported meanwhile.
	h.m.noteAuthFailed("Invalid API key")
	h.do(c, protocol.AgentClientMsg{T: "send", Text: "once more"})
	h.waitStatus(c, "working")
	p2.emit(`{"type":"result","subtype":"success"}`)
	h.waitStatus(c, "idle")
	if got := problem(); got != "" {
		t.Fatalf("auth problem after a working turn = %q", got)
	}
}

// Losing the race to renew claude's sign-in to another claude is retried,
// not reported as signed out, until the retries run out.
func TestRefreshContended(t *testing.T) {
	h := newHarness(t)
	h.m.RefreshRetryWait = 10 * time.Millisecond
	var mu sync.Mutex
	var notified []string
	h.m.Notify = func(n protocol.HubNotify) {
		mu.Lock()
		defer mu.Unlock()
		notified = append(notified, n.Kind)
	}
	problem := func() string {
		h.m.mu.Lock()
		defer h.m.mu.Unlock()
		return h.m.authProblem
	}
	const busy = "Failed to refresh OAuth token: another Claude Code process is refreshing it or exited mid-refresh. This is usually transient; retry in a minute, and if it persists close other Claude Code processes or sign in again"
	fail := func(p *fakeProc) {
		p.emit(`{"type":"assistant","uuid":"u1","error":"authentication_failed","message":{"id":"m1","content":[{"type":"text","text":"` + busy + `"}]}}`)
		p.emit(`{"type":"result","subtype":"success","is_error":true,"result":"` + busy + `"}`)
	}
	c := h.attach(0)
	h.do(c, protocol.AgentClientMsg{T: "send", Text: "hi"})
	p := h.proc(0)
	fail(p)

	eventually(t, "the turn continued", func() bool {
		sent := p.sentMessages()
		return len(sent) == 2 && sent[1].Content[0].Text == continuePrompt
	})
	if got := problem(); got != "" {
		t.Fatalf("auth problem = %q", got)
	}
	p.emit(`{"type":"result","subtype":"success"}`)
	h.waitStatus(c, "idle")
	eventually(t, "only the done notice", func() bool {
		mu.Lock()
		defer mu.Unlock()
		return strings.Join(notified, " ") == "done"
	})

	// It keeps failing: after the retries, it's signed out.
	h.do(c, protocol.AgentClientMsg{T: "send", Text: "again"})
	for i := 0; i <= maxRefreshRetries; i++ {
		eventually(t, "a try", func() bool { return len(p.sentMessages()) == 3+i })
		fail(p)
	}
	eventually(t, "signed out", func() bool { return problem() != "" })
	time.Sleep(50 * time.Millisecond)
	if n := len(p.sentMessages()); n != 3+maxRefreshRetries {
		t.Fatalf("sent %d messages, want %d", n, 3+maxRefreshRetries)
	}
	evs := c.events()
	if last := evs[len(evs)-1]; last.Kind != "signedOut" {
		t.Fatalf("turn end = %+v", last)
	}
}

func TestSignInProblem(t *testing.T) {
	for in, want := range map[string]string{
		"Not logged in · Please run /login":                       "Not logged in",
		"Invalid API key · Please run /login":                     "Invalid API key",
		"OAuth token has expired. Please obtain a new token":      "OAuth token has expired. Please obtain a new token",
		"  Failed to authenticate - API Error: 401 · run /login ": "Failed to authenticate - API Error: 401",
	} {
		if got := signInProblem(in); got != want {
			t.Errorf("signInProblem(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestMarkDone(t *testing.T) {
	done := func(h *rig) bool {
		th, err := h.st.GetThread(h.thread)
		if err != nil {
			h.t.Fatal(err)
		}
		return th.DoneAt != nil
	}
	turn := func(h *rig, c *fakeClient, text string) *fakeProc {
		h.do(c, protocol.AgentClientMsg{T: "send", Text: text})
		p := h.proc(0)
		h.waitStatus(c, "working")
		return p
	}

	t.Run("when the turn completes", func(t *testing.T) {
		h := newHarness(t)
		c := h.attach(0)
		p := turn(h, c, "fix it")
		afterTurn, err := h.m.MarkDone(h.thread)
		if err != nil || !afterTurn || done(h) {
			t.Fatalf("MarkDone mid-turn = %v, %v; done now = %v", afterTurn, err, done(h))
		}
		p.emit(`{"type":"result","subtype":"success","result":"fixed"}`)
		h.waitStatus(c, "idle")
		eventually(t, "thread done", func() bool { return done(h) })

		// Writing in it again reopens it (once the prompt is sent, just
		// after the status says working).
		turn(h, c, "one more thing")
		eventually(t, "thread reopened", func() bool { return !done(h) })
	})

	t.Run("not when the turn is stopped", func(t *testing.T) {
		h := newHarness(t)
		c := h.attach(0)
		turn(h, c, "fix it")
		if _, err := h.m.MarkDone(h.thread); err != nil {
			t.Fatal(err)
		}
		h.do(c, protocol.AgentClientMsg{T: "interrupt"})
		h.waitStatus(c, "idle")
		if done(h) {
			t.Fatal("an interrupted turn marked the thread done")
		}
	})

	t.Run("not when the user writes during the turn", func(t *testing.T) {
		h := newHarness(t)
		c := h.attach(0)
		p := turn(h, c, "fix it")
		if _, err := h.m.MarkDone(h.thread); err != nil {
			t.Fatal(err)
		}
		h.do(c, protocol.AgentClientMsg{T: "send", Text: "also the tests"})
		eventually(t, "second prompt sent", func() bool { p.mu.Lock(); defer p.mu.Unlock(); return len(p.sent) == 2 })
		p.emit(`{"type":"result","subtype":"success","result":"fixed"}`)
		h.waitStatus(c, "idle")
		if done(h) {
			t.Fatal("a prompt sent during the turn still marked the thread done")
		}
	})

	t.Run("now when idle", func(t *testing.T) {
		h := newHarness(t)
		c := h.attach(0)
		p := turn(h, c, "fix it")
		p.emit(`{"type":"result","subtype":"success","result":"fixed"}`)
		h.waitStatus(c, "idle")
		afterTurn, err := h.m.MarkDone(h.thread)
		if err != nil || afterTurn || !done(h) {
			t.Fatalf("MarkDone idle = %v, %v; done = %v", afterTurn, err, done(h))
		}
	})
}

func TestShareFiles(t *testing.T) {
	h := newHarness(t)
	c := h.attach(0)
	src := t.TempDir()
	write := func(name, body string) string {
		p := filepath.Join(src, name)
		if err := os.WriteFile(p, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
		return p
	}
	paths := []string{write("shot.png", "png"), write("demo.mp4", "mp4"), write("report.pdf", "pdf"), write("notes", "x")}
	atts, err := h.m.ShareFiles(h.thread, " the results ", paths)
	if err != nil {
		t.Fatal(err)
	}
	kinds := []string{}
	for _, a := range atts {
		kinds = append(kinds, a.Kind+":"+a.MediaType)
		if got, err := os.ReadFile(a.Path); err != nil || len(got) == 0 || filepath.Base(a.Path) != a.Name {
			t.Fatalf("copy of %s at %s: %q, %v", a.Name, a.Path, got, err)
		}
	}
	if got := strings.Join(kinds, " "); got != "image:image/png video:video/mp4 file:application/pdf file:application/octet-stream" {
		t.Fatalf("kinds = %s", got)
	}
	// The copy stays what was shared.
	write("shot.png", "changed")
	if got, _ := os.ReadFile(atts[0].Path); string(got) != "png" {
		t.Fatalf("the copy changed with the original: %q", got)
	}
	eventually(t, "files event", func() bool {
		for _, e := range c.events() {
			if e.Type == "files" && e.Text == "the results" && len(e.Attachments) == 4 {
				return true
			}
		}
		return false
	})

	if _, err := h.m.ShareFiles(h.thread, "", []string{src}); err == nil {
		t.Fatal("shared a folder")
	}
	if _, err := h.m.ShareFiles(h.thread, "", []string{filepath.Join(src, "missing")}); err == nil {
		t.Fatal("shared a missing file")
	}
}

func TestToolResultImagesKept(t *testing.T) {
	h := newHarness(t)
	c := h.attach(0)
	h.do(c, protocol.AgentClientMsg{T: "send", Text: "look at the radar"})
	p := h.proc(0)
	png := base64.StdEncoding.EncodeToString([]byte("\x89PNG fake"))
	p.emit(`{"type":"assistant","uuid":"u1","message":{"id":"m1","content":[{"type":"tool_use","id":"toolu_1","name":"Read","input":{"file_path":"C:\\radar.png"}}]}}`)
	p.emit(`{"type":"user","message":{"role":"user","content":[{"type":"tool_result","tool_use_id":"toolu_1","content":[{"type":"image","source":{"type":"base64","media_type":"image/png","data":"` + png + `"}}]}]}}`)
	var res protocol.AgentEvent
	eventually(t, "tool result", func() bool {
		for _, e := range c.events() {
			if e.Type == "toolResult" {
				res = e
				return true
			}
		}
		return false
	})
	if res.Output != "[image]" || len(res.Attachments) != 1 {
		t.Fatalf("result = %+v", res)
	}
	a := res.Attachments[0]
	if got, err := os.ReadFile(a.Path); err != nil || string(got) != "\x89PNG fake" || a.Kind != "image" || a.Name != "image-1.png" {
		t.Fatalf("kept %+v: %q, %v", a, got, err)
	}
}

func TestSetToken(t *testing.T) {
	m := NewManager(nil, t.TempDir(), func() {})
	if env := m.withToken([]string{"A=1"}); len(env) != 1 {
		t.Fatalf("no token: env = %q", env)
	}
	if err := m.SetToken("not-a-token"); err == nil {
		t.Fatal("took something that isn't a Claude token")
	}
	gen := m.authGeneration()
	if err := m.SetToken(" sk-ant-oat01-test\n"); err != nil {
		t.Fatal(err)
	}
	if m.authGeneration() != gen+1 {
		t.Fatal("setting a token didn't move threads onto it")
	}
	if info, err := os.Stat(m.tokenPath); err != nil || (runtime.GOOS != "windows" && info.Mode().Perm() != 0o600) {
		t.Fatalf("token file: %v, %v", info, err)
	}
	env := m.withToken([]string{"A=1", "CLAUDE_CODE_OAUTH_TOKEN=stale"})
	if strings.Join(env, " ") != "A=1 CLAUDE_CODE_OAUTH_TOKEN=sk-ant-oat01-test" {
		t.Fatalf("env = %q", env)
	}
	// The same token again changes nothing.
	if err := m.SetToken("sk-ant-oat01-test"); err != nil || m.authGeneration() != gen+1 {
		t.Fatalf("same token again: %v, generation %d", err, m.authGeneration())
	}
	if err := m.SetToken(""); err != nil {
		t.Fatal(err)
	}
	if env := m.withToken([]string{"A=1"}); len(env) != 1 {
		t.Fatalf("removed token still used: %q", env)
	}
}
