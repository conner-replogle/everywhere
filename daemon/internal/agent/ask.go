package agent

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"os"
	"strings"

	"github.com/conner-replogle/everywhere/daemon/internal/harness"
	"github.com/conner-replogle/everywhere/daemon/internal/protocol"
)

// Plugins put questions of their own to a thread's user (Manager.Ask), shown
// with the agent's own prompts as a pending request of the plugin's kind and
// answered with respond. The sudo plugin asks this way for the password of
// a command the agent runs with sudo.

// Ask is a plugin's question for the thread's user.
type Ask struct {
	// Kind is the pending request's kind, which the app draws it by.
	Kind string
	// Input is what the app shows; it's kept in the log with the decision.
	Input json.RawMessage
	// NeedsSecret: allowing takes a secret typed by the user.
	NeedsSecret bool
}

// Answer is the user's answer to an Ask.
type Answer struct {
	Decision string // allow | deny
	Message  string // deny: the user's reason, if they gave one
	// Secret is what the user typed (respond's secret), for the asker
	// alone: it's never logged or kept.
	Secret string
}

// pendingAsk is an Ask waiting for the user.
type pendingAsk struct {
	ask   Ask
	reply chan Answer // buffered: answered once
}

// errWithdrawn answers an Ask whose thread's agent stopped.
var errWithdrawn = errors.New("the agent stopped")

// Ask asks the thread's user, while its agent runs. It returns their answer,
// or an error when ctx ends (the asker gave up), the agent stops or the
// thread closes first.
func (m *Manager) Ask(ctx context.Context, threadID string, a Ask) (Answer, error) {
	if a.Kind == "" || a.Kind == "tool" || a.Kind == "question" || a.Kind == "plan" {
		return Answer{}, errors.New("an ask needs a kind of its own")
	}
	s, err := m.session(threadID)
	if err != nil {
		return Answer{}, err
	}
	reply := make(chan Answer, 1)
	var id string
	ran := false
	s.call(func() {
		ran = true
		id, err = s.addAsk(a, reply)
	})
	if !ran {
		return Answer{}, errClosed
	}
	if err != nil {
		return Answer{}, err
	}
	select {
	case ans := <-reply:
		if ans.Decision == "" {
			return Answer{}, errWithdrawn
		}
		return ans, nil
	case <-ctx.Done():
		s.do(func() { s.endAsk(id, Answer{}, "canceled") })
		return Answer{}, ctx.Err()
	case <-s.exited:
		return Answer{}, errClosed
	}
}

func (s *session) addAsk(a Ask, reply chan Answer) (string, error) {
	if s.proc == nil {
		return "", errors.New("this thread's agent isn't running")
	}
	b := make([]byte, 8)
	_, _ = rand.Read(b)
	id := a.Kind + "-" + hex.EncodeToString(b)
	s.asks[id] = &pendingAsk{ask: a, reply: reply}
	s.state.Pending = append(s.state.Pending, protocol.AgentRequest{
		ID: id, Kind: a.Kind, ToolName: a.Kind, Input: clipJSON(a.Input),
	})
	s.notify("permission", a.Kind)
	s.changed()
	return id, nil
}

// respondAsk takes the user's answer to a plugin's Ask.
func (s *session) respondAsk(id string, msg protocol.AgentClientMsg) error {
	p := s.asks[id]
	switch msg.Decision {
	case "allow":
		if p.ask.NeedsSecret && msg.Secret == "" {
			return errors.New("this needs what you type to go with it")
		}
		s.endAsk(id, Answer{Decision: "allow", Secret: msg.Secret}, "")
	case "deny":
		s.endAsk(id, Answer{Decision: "deny", Message: strings.TrimSpace(msg.Message)}, "")
	default:
		return errors.New("this takes allow or deny")
	}
	return nil
}

// endAsk answers an Ask, logs the decision (never the secret) and forgets
// it. A zero answer withdraws it; logged is then the decision to log.
func (s *session) endAsk(id string, ans Answer, logged string) {
	p := s.asks[id]
	if p == nil {
		return
	}
	delete(s.asks, id)
	for i, r := range s.state.Pending {
		if r.ID == id {
			s.state.Pending = append(s.state.Pending[:i:i], s.state.Pending[i+1:]...)
			break
		}
	}
	p.reply <- ans
	if logged == "" {
		logged = ans.Decision
	}
	s.emit(protocol.AgentEvent{
		Type: "request", ID: id, Kind: p.ask.Kind, ToolName: p.ask.Kind,
		Decision: logged, Text: ans.Message, Input: p.ask.Input,
	})
	s.changed()
}

// withdrawAsks withdraws every Ask, when the agent's process ends.
func (s *session) withdrawAsks() {
	for id := range s.asks {
		s.endAsk(id, Answer{}, "canceled")
	}
}

// Launch is what a thread's process starts with besides the thread's own
// settings: what plugins contribute, like the daemon's MCP server.
type Launch struct {
	// Args are claude's extra CLI flags.
	Args []string
	// MCP are another agent's MCP servers.
	MCP []harness.MCPServer
	// Env are KEY=VALUE variables to set. PATH's value is put first on
	// PATH rather than replacing it.
	Env []string
}

// threadEnv is base with a Launch's Env applied.
func threadEnv(base, extra []string) []string {
	if len(extra) == 0 {
		return base
	}
	set := map[string]string{}
	var order []string
	for _, kv := range extra {
		k, v, _ := strings.Cut(kv, "=")
		if _, ok := set[k]; !ok {
			order = append(order, k)
		}
		set[k] = v
	}
	if p, ok := set["PATH"]; ok {
		old := ""
		for _, kv := range base { // the last one counts, as for exec
			if v, ok := strings.CutPrefix(kv, "PATH="); ok {
				old = v
			}
		}
		if old != "" {
			set["PATH"] = p + string(os.PathListSeparator) + old
		}
	}
	out := make([]string, 0, len(base)+len(order))
	for _, kv := range base {
		if k, _, _ := strings.Cut(kv, "="); !hasKey(set, k) {
			out = append(out, kv)
		}
	}
	for _, k := range order {
		out = append(out, k+"="+set[k])
	}
	return out
}

func hasKey(m map[string]string, k string) bool { _, ok := m[k]; return ok }
