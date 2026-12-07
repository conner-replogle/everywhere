package agent

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/conner-replogle/everywhere/daemon/internal/protocol"
)

type askResult struct {
	ans Answer
	err error
}

// ask starts an Ask for the rig's thread and waits for it to show as pending.
func (h *rig) ask(ctx context.Context, c *fakeClient, command string) (protocol.AgentRequest, chan askResult) {
	h.t.Helper()
	done := make(chan askResult, 1)
	input, _ := json.Marshal(map[string]string{"command": command})
	go func() {
		ans, err := h.m.Ask(ctx, h.thread, Ask{Kind: "sudo", Input: input, NeedsSecret: true})
		done <- askResult{ans, err}
	}()
	h.waitStatus(c, "waiting")
	return c.state().Pending[0], done
}

func TestAskAllowWithSecret(t *testing.T) {
	h := newHarness(t)
	var notes atomic.Int32
	h.m.Notify = func(n protocol.HubNotify) {
		if n.Kind == "permission" && n.Tool == "sudo" {
			notes.Add(1)
		}
	}
	c := h.attach(0)
	h.do(c, protocol.AgentClientMsg{T: "send", Text: "restart nginx"})
	h.proc(0)

	req, done := h.ask(context.Background(), c, "sudo systemctl restart nginx")
	if req.Kind != "sudo" || !strings.Contains(string(req.Input), "systemctl") {
		t.Fatalf("pending = %+v", req)
	}

	// Allowing needs the secret.
	h.do(c, protocol.AgentClientMsg{T: "respond", RequestID: req.ID, Decision: "allow"})
	eventually(t, "error", func() bool { return len(c.errors()) == 1 })

	h.do(c, protocol.AgentClientMsg{T: "respond", RequestID: req.ID, Decision: "allow", Secret: "hunter2"})
	r := <-done
	if r.err != nil || r.ans.Decision != "allow" || r.ans.Secret != "hunter2" {
		t.Fatalf("Ask = %+v", r)
	}
	h.waitStatus(c, "working")

	// The log has the decision and the input, never the secret.
	evs := c.events()
	last := evs[len(evs)-1]
	if last.Type != "request" || last.Kind != "sudo" || last.Decision != "allow" || !strings.Contains(string(last.Input), "systemctl") {
		t.Fatalf("logged %+v", last)
	}
	stored, _, _ := h.st.AgentEvents(h.thread, 0, 0, 0)
	for _, e := range stored {
		if strings.Contains(string(e.Event), "hunter2") {
			t.Fatal("the secret was logged")
		}
	}
	eventually(t, "notification", func() bool { return notes.Load() == 1 })
}

func TestAskDenyCancelAndExit(t *testing.T) {
	h := newHarness(t)
	c := h.attach(0)
	h.do(c, protocol.AgentClientMsg{T: "send", Text: "go"})
	h.proc(0)

	req, done := h.ask(context.Background(), c, "sudo rm -rf /")
	h.do(c, protocol.AgentClientMsg{T: "respond", RequestID: req.ID, Decision: "deny", Message: " not that "})
	if r := <-done; r.err != nil || r.ans.Decision != "deny" || r.ans.Message != "not that" || r.ans.Secret != "" {
		t.Fatalf("denied Ask = %+v", r)
	}

	// The asker giving up withdraws it.
	ctx, cancel := context.WithCancel(context.Background())
	_, done = h.ask(ctx, c, "sudo true")
	cancel()
	if r := <-done; !errors.Is(r.err, context.Canceled) {
		t.Fatalf("canceled Ask = %+v", r)
	}
	h.waitStatus(c, "working")

	// So does the agent's process ending.
	_, done = h.ask(context.Background(), c, "sudo true")
	h.proc(0).exit(nil)
	select {
	case r := <-done:
		if r.err == nil {
			t.Fatal("Ask answered after the agent stopped")
		}
	case <-time.After(5 * time.Second):
		t.Fatal("Ask still waiting after the agent stopped")
	}
	eventually(t, "no pending requests", func() bool { return len(c.state().Pending) == 0 })
}

func TestAskNeedsRunningAgentAndOwnKind(t *testing.T) {
	h := newHarness(t)
	if _, err := h.m.Ask(context.Background(), h.thread, Ask{Kind: "sudo"}); err == nil {
		t.Fatal("Ask worked with no agent running")
	}
	if _, err := h.m.Ask(context.Background(), h.thread, Ask{Kind: "tool"}); err == nil {
		t.Fatal("Ask took one of the agent's own kinds")
	}
}

func TestThreadEnv(t *testing.T) {
	base := []string{"PATH=/a", "HOME=/h", "PATH=/usr/bin", "X=old"}
	got := strings.Join(threadEnv(base, []string{"X=new", "PATH=/shim", "Y=1"}), " ")
	if got != "HOME=/h X=new PATH=/shim:/usr/bin Y=1" {
		t.Fatalf("env = %q", got)
	}
	if got := threadEnv(base, nil); len(got) != len(base) {
		t.Fatalf("env = %q", got)
	}
}
