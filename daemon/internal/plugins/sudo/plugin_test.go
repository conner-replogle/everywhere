package sudo

import (
	"slices"
	"strings"
	"testing"

	"github.com/conner-replogle/everywhere/daemon/internal/plugin"
	"github.com/conner-replogle/everywhere/daemon/internal/plugin/plugintest"
	"github.com/conner-replogle/everywhere/daemon/internal/plugins/agent"
)

// Where sudo can ask here, every agent launch gets the shim, the helper's
// variables and the prompt, with a token for its thread that dies with it.
func TestPluginContributes(t *testing.T) {
	if !Supported() {
		t.Skip("sudo can't ask the user on this machine")
	}
	sp := New()
	r, _ := plugintest.Start(t, agent.New(), sp)
	if !r.Started("sudo") {
		t.Fatal("the sudo plugin didn't start")
	}
	if s, ok := plugin.Lookup[plugin.SudoService](sp.h, plugin.ServiceSudo); !ok || !s.Usable() {
		t.Fatal("the sudo service isn't usable")
	}
	c := r.AgentContributions(plugin.AgentLaunch{ThreadID: "t1"})
	tok := c.Env[TokenEnv]
	if tok == "" || c.Env["SUDO_ASKPASS"] == "" || len(c.Path) != 1 || !strings.HasSuffix(c.Path[0], "/bin") ||
		!slices.ContainsFunc(c.SystemPrompt, func(s string) bool { return strings.Contains(s, "sudo works") }) {
		t.Fatalf("contribution = %+v", c)
	}
	if th := sp.b.tokens[tok]; th != "t1" {
		t.Fatalf("token is for %q", th)
	}
	c.Release()
	if _, ok := sp.b.tokens[tok]; ok {
		t.Fatal("the token outlived its process")
	}
}
