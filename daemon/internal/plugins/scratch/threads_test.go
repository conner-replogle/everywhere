package scratch

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	"github.com/conner-replogle/everywhere/daemon/internal/mcp"
	"github.com/conner-replogle/everywhere/daemon/internal/plugin/plugintest"
	agentplugin "github.com/conner-replogle/everywhere/daemon/internal/plugins/agent"
	"github.com/conner-replogle/everywhere/daemon/internal/protocol"
)

func TestTranscript(t *testing.T) {
	ev := func(e protocol.AgentEvent) json.RawMessage {
		b, _ := json.Marshal(e)
		return b
	}
	events := []json.RawMessage{
		ev(protocol.AgentEvent{Type: "user", Text: "fix the login bug"}),
		ev(protocol.AgentEvent{Type: "thinking", Text: "hmm"}),
		ev(protocol.AgentEvent{Type: "tool", Name: "Read", Input: json.RawMessage(`{"file_path": "/x/auth.go"}`)}),
		ev(protocol.AgentEvent{Type: "toolResult", Output: "file contents"}),
		ev(protocol.AgentEvent{Type: "toolResult", Output: "no such file", IsError: true}),
		ev(protocol.AgentEvent{Type: "assistant", Text: "a subagent's", ParentID: "sub"}),
		ev(protocol.AgentEvent{Type: "assistant", Text: "Fixed the token check."}),
		ev(protocol.AgentEvent{Type: "turn", Status: "completed"}),
	}
	got := transcript(events, 40, true)
	for _, want := range []string{"User: fix the login bug", `→ Read {"file_path":"/x/auth.go"}`, "✗ no such file", "Agent: Fixed the token check."} {
		if !strings.Contains(got, want) {
			t.Errorf("transcript lacks %q:\n%s", want, got)
		}
	}
	for _, unwanted := range []string{"hmm", "file contents", "subagent", "completed"} {
		if strings.Contains(got, unwanted) {
			t.Errorf("transcript has %q:\n%s", unwanted, got)
		}
	}
	if got := transcript(events, 40, false); strings.Contains(got, "Read") {
		t.Errorf("tools left in:\n%s", got)
	}
	// The newest entries are kept.
	if got := transcript(events, 1, true); !strings.HasPrefix(got, "(3 earlier entries left out") || !strings.Contains(got, "Fixed") {
		t.Errorf("limit 1:\n%s", got)
	}
}

func TestThreadTools(t *testing.T) {
	sp := New()
	_, c := plugintest.Start(t, sp, agentplugin.New())
	proj, err := c.St.CreateProject(t.TempDir(), "Shop")
	if err != nil {
		t.Fatal(err)
	}
	other, err := c.St.CreateProject(t.TempDir(), "Other")
	if err != nil {
		t.Fatal(err)
	}
	me, _ := c.St.CreateThread(proj.ID, "Mine", protocol.ThreadClaude)
	them, _ := c.St.CreateThread(proj.ID, "Checkout flow", protocol.ThreadClaude)
	far, _ := c.St.CreateThread(other.ID, "Elsewhere", protocol.ThreadClaude)
	for _, e := range []protocol.AgentEvent{{Type: "user", Text: "build the checkout"}, {Type: "assistant", Text: "Cart page done; payment next."}} {
		b, _ := json.Marshal(e)
		if _, err := c.St.AppendAgentEvent(them.ID, b); err != nil {
			t.Fatal(err)
		}
	}
	call := func(name string, args any) (string, error) {
		t.Helper()
		b, _ := json.Marshal(args)
		for _, tool := range sp.threadTools() {
			if tool.Name == name {
				res, err := tool.Call(context.Background(), mcp.Caller{ThreadID: me.ID}, b)
				if err != nil {
					return "", err
				}
				return res.Content[0].Text, nil
			}
		}
		t.Fatalf("no tool %s", name)
		return "", nil
	}

	out, err := call("threads_list", map[string]bool{"sameProject": true})
	if err != nil {
		t.Fatal(err)
	}
	var listed []listedThread
	if err := json.Unmarshal([]byte(out), &listed); err != nil {
		t.Fatal(err)
	}
	if len(listed) != 2 || strings.Contains(out, far.ID) {
		t.Fatalf("sameProject = %s", out)
	}
	for _, l := range listed {
		if l.You != (l.ID == me.ID) || l.Project != "Shop" {
			t.Errorf("listed %+v", l)
		}
	}
	if out, err := call("threads_list", nil); err != nil || !strings.Contains(out, far.ID) {
		t.Errorf("all = %s, %v", out, err)
	}
	if _, err := call("threads_list", map[string]string{"projectId": "nope"}); err == nil {
		t.Error("listed a missing project")
	}

	out, err = call("thread_read", map[string]string{"threadId": them.ID})
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{`"Checkout flow"`, "project Shop", "Works in: ", "User: build the checkout", "Agent: Cart page done; payment next."} {
		if !strings.Contains(out, want) {
			t.Errorf("thread_read lacks %q:\n%s", want, out)
		}
	}

	if err := sp.sendThread(me.ID, me.ID, "hi"); err == nil {
		t.Error("messaged its own thread")
	}
	if err := sp.sendThread(me.ID, them.ID, " "); err == nil {
		t.Error("sent an empty message")
	}
}

func TestStripANSI(t *testing.T) {
	if got := stripANSI("\x1b[1;32mok\x1b[0m\r\n\x1b]0;title\x07$ "); got != "ok\n$ " {
		t.Errorf("stripANSI = %q", got)
	}
}
