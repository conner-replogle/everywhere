package agent

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/conner-replogle/everywhere/daemon/internal/plugin"
	"github.com/conner-replogle/everywhere/daemon/internal/plugin/plugintest"
	browserplugin "github.com/conner-replogle/everywhere/daemon/internal/plugins/browser"
	"github.com/conner-replogle/everywhere/daemon/internal/protocol"
)

// testAgent starts the agent and browser plugins with a claude thread to
// grant tools to.
func testAgent(t *testing.T) (*Plugin, *plugintest.Core, string) {
	t.Helper()
	p := New()
	_, c := plugintest.Start(t, p, browserplugin.New())
	proj, err := c.St.CreateProject(t.TempDir(), "")
	if err != nil {
		t.Fatal(err)
	}
	th, err := c.St.CreateThread(proj.ID, "", protocol.ThreadClaude)
	if err != nil {
		t.Fatal(err)
	}
	return p, c, th.ID
}

func TestClaudeArgs(t *testing.T) {
	p, _, th := testAgent(t)
	args, release, err := p.ClaudeArgs(th, "")
	if err != nil {
		t.Fatal(err)
	}
	if len(args) != 4 || args[0] != "--mcp-config" || args[2] != "--allowedTools" ||
		!strings.Contains(args[3], "mcp__everywhere__browser_snapshot,") {
		t.Fatalf("args = %q", args)
	}
	path := args[1]
	fi, err := os.Stat(path)
	if err != nil || fi.Mode().Perm() != 0o600 {
		t.Fatalf("config file: %v %v", fi, err)
	}
	var cfg struct {
		MCPServers map[string]struct {
			Type    string            `json:"type"`
			URL     string            `json:"url"`
			Headers map[string]string `json:"headers"`
		} `json:"mcpServers"`
	}
	b, _ := os.ReadFile(path)
	if err := json.Unmarshal(b, &cfg); err != nil {
		t.Fatal(err)
	}
	ew := cfg.MCPServers["everywhere"]
	if ew.Type != "http" || !strings.HasPrefix(ew.URL, "http://127.0.0.1:") {
		t.Fatalf("config = %s", b)
	}

	ping := func() int {
		req, _ := http.NewRequest(http.MethodPost, ew.URL, strings.NewReader(`{"jsonrpc":"2.0","id":1,"method":"ping"}`))
		req.Header.Set("Authorization", ew.Headers["Authorization"])
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
		return resp.StatusCode
	}
	if code := ping(); code != http.StatusOK {
		t.Fatalf("ping with the granted token: %d", code)
	}
	release()
	if code := ping(); code != http.StatusUnauthorized {
		t.Fatalf("ping after release: %d", code)
	}
	if _, err := os.Stat(path); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("config not removed: %v", err)
	}
}

// TestLiveMCP has a real claude use the browser tools through the flags a
// thread gets. It spends a little of the logged-in account's usage.
//
//	EW_CLAUDE_LIVE=1 go test ./internal/plugins/agent -run LiveMCP -v
func TestLiveMCP(t *testing.T) {
	if os.Getenv("EW_CLAUDE_LIVE") == "" {
		t.Skip("EW_CLAUDE_LIVE not set")
	}
	site := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html")
		_, _ = w.Write([]byte(`<!doctype html><title>Purple Walrus</title><h1>Hello</h1><button onclick="document.title='Clicked Walrus'">Press me</button>` +
			`<div style="width:400px;height:300px;background:#1a4fd6"></div>`))
	}))
	defer site.Close()

	p, _, th := testAgent(t)
	args, release, err := p.ClaudeArgs(th, "")
	if err != nil {
		t.Fatal(err)
	}
	defer release()
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Minute)
	defer cancel()
	prompt := "Use the browser_navigate tool to open " + site.URL + ", then browser_snapshot. Then click the button with browser_click and call browser_status. " +
		"Reply with only the page title before the click and after it, separated by ' -> ', then on a new line the colour of the large " +
		"rectangle in the snapshot's screenshot as one word."
	cmd := exec.CommandContext(ctx, "claude", append([]string{"-p", prompt, "--model", "haiku", "--output-format", "json"}, args...)...)
	cmd.Dir = t.TempDir()
	var out, stderr bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &stderr
	if err := cmd.Run(); err != nil {
		t.Fatalf("claude: %v\n%s\n%s", err, out.String(), stderr.String())
	}
	var res struct {
		Result            string `json:"result"`
		PermissionDenials []any  `json:"permission_denials"`
	}
	if err := json.Unmarshal(out.Bytes(), &res); err != nil {
		t.Fatalf("%v: %s", err, out.String())
	}
	t.Logf("claude said: %s", res.Result)
	if len(res.PermissionDenials) > 0 {
		t.Fatalf("permission denials: %v", res.PermissionDenials)
	}
	if !strings.Contains(res.Result, "Purple Walrus") || !strings.Contains(res.Result, "Clicked Walrus") ||
		!strings.Contains(strings.ToLower(res.Result), "blue") {
		t.Fatalf("result %q", res.Result)
	}
}

func TestClaudeArgsInstructions(t *testing.T) {
	p, _, th := testAgent(t)
	prompt := func() string {
		args, release, err := p.ClaudeArgs(th, "")
		if err != nil {
			t.Fatal(err)
		}
		release()
		for i, a := range args {
			if a == "--append-system-prompt" {
				return args[i+1]
			}
		}
		return ""
	}
	if s := prompt(); s != "" {
		t.Fatalf("prompt before any instructions = %q", s)
	}
	if err := p.setInstructions("  Use bun, not npm.\n"); err != nil {
		t.Fatal(err)
	}
	if s := prompt(); s != instructionsHeader+"Use bun, not npm." {
		t.Fatalf("prompt = %q", s)
	}
	if fi, err := os.Stat(p.instructionsPath()); err != nil || fi.Mode().Perm() != 0o600 {
		t.Fatalf("instructions file: %v %v", fi, err)
	}
	if err := p.setInstructions(strings.Repeat("x", maxInstructions+1)); err == nil {
		t.Fatal("too-long instructions were taken")
	}
	if err := p.setInstructions(""); err != nil {
		t.Fatal(err)
	}
	if s := prompt(); s != "" {
		t.Fatalf("prompt after clearing = %q", s)
	}
}

// contributor is a plugin that contributes env, PATH and a release to
// every agent launch.
type contributor struct{ released atomic.Int32 }

func (c *contributor) Manifest() plugin.Manifest {
	return plugin.Manifest{ID: "contrib", API: plugin.API, Requires: []string{"agent"}}
}
func (c *contributor) Stop() {}
func (c *contributor) Start(h plugin.Host) error {
	h.ContributeAgent(func(l plugin.AgentLaunch) plugin.AgentContribution {
		return plugin.AgentContribution{
			Env: map[string]string{"FOO": l.ThreadID}, Path: []string{"/shim"},
			Release: func() { c.released.Add(1) },
		}
	})
	return nil
}

func TestContributedEnvAndRelease(t *testing.T) {
	p := New()
	c := &contributor{}
	_, core := plugintest.Start(t, p, browserplugin.New(), c)
	proj, _ := core.St.CreateProject(t.TempDir(), "")
	th, _ := core.St.CreateThread(proj.ID, "", protocol.ThreadClaude)

	l, release, err := p.claudeArgs(th.ID, "")
	if err != nil {
		t.Fatal(err)
	}
	if got := strings.Join(l.Env, " "); got != "FOO="+th.ID+" PATH=/shim" {
		t.Fatalf("claude env = %q", got)
	}
	release()
	if c.released.Load() != 1 {
		t.Fatal("the contribution wasn't released with the process")
	}

	// Other agents get the environment too.
	l, release, err = p.harnessMCP(th.ID, "")
	if err != nil {
		t.Fatal(err)
	}
	if got := strings.Join(l.Env, " "); got != "FOO="+th.ID+" PATH=/shim" || len(l.MCP) != 1 {
		t.Fatalf("harness launch = %+v", l)
	}
	release()
	if c.released.Load() != 2 {
		t.Fatal("the harness contribution wasn't released")
	}
}
