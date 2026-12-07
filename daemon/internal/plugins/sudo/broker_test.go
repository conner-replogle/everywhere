package sudo

import (
	"bytes"
	"context"
	"errors"
	"net"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

// testBroker is a broker whose peer check accepts any connection as the
// helper of a sudo with pid 4242 running argv.
func testBroker(t *testing.T, argv []string, ask AskFunc) *Broker {
	return testBrokerCheck(t, ask, func(*net.UnixConn, string) (int, []string, error) { return 4242, argv, nil })
}

func testBrokerCheck(t *testing.T, ask AskFunc, check func(*net.UnixConn, string) (int, []string, error)) *Broker {
	t.Helper()
	// Unix socket paths are short; t.TempDir can be too long.
	dir, err := os.MkdirTemp("", "ewsudo")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(dir) })
	b, err := start(dir, ask, "/usr/bin/sudo", "/opt/everywhere", check)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(b.Close)
	return b
}

// runHelper runs the askpass helper as sudo would, in env.
func runHelper(t *testing.T, env map[string]string, prompt string) (code int, stdout, stderr string) {
	t.Helper()
	for _, k := range []string{SocketEnv, TokenEnv} {
		t.Setenv(k, env[k])
	}
	var out, errb bytes.Buffer
	code = helper([]string{prompt}, &out, &errb, func() {})
	return code, out.String(), errb.String()
}

func TestHelperGetsPasswordForThread(t *testing.T) {
	var got Request
	var thread string
	b := testBroker(t, []string{"/usr/bin/sudo", "-A", "pacman", "-S", "some thing"}, func(_ context.Context, th string, r Request) (string, error) {
		thread, got = th, r
		return "hunter2", nil
	})
	token, release := b.Grant("thread-1")
	env, _ := b.Env(token)

	code, out, errOut := runHelper(t, env, "[sudo] password for me: ")
	if code != 0 || out != "hunter2\n" || errOut != "" {
		t.Fatalf("helper = %d %q %q", code, out, errOut)
	}
	if thread != "thread-1" || got.Command != "sudo pacman -S 'some thing'" || got.Prompt != "[sudo] password for me: " || got.Retry {
		t.Fatalf("asked %q %+v", thread, got)
	}

	// The same sudo asking again means the password was wrong.
	runHelper(t, env, "[sudo] password for me: ")
	if !got.Retry {
		t.Fatal("second ask from the same sudo isn't a retry")
	}

	// A revoked token is refused before the user is asked.
	release()
	got = Request{}
	code, out, errOut = runHelper(t, env, "p")
	if code != 1 || out != "" || !strings.Contains(errOut, "still open") || got.Command != "" {
		t.Fatalf("revoked: %d %q %q %+v", code, out, errOut, got)
	}
}

func TestHelperDenied(t *testing.T) {
	b := testBroker(t, []string{"sudo", "-A", "rm", "-rf", "/"}, func(context.Context, string, Request) (string, error) {
		return "", errors.New("the user declined to run this with sudo")
	})
	token, _ := b.Grant("t")
	code, out, errOut := runHelper(t, envOf(b, token), "p")
	if code != 1 || out != "" || errOut != "everywhere: the user declined to run this with sudo\n" {
		t.Fatalf("helper = %d %q %q", code, out, errOut)
	}
}

func TestPeerRefused(t *testing.T) {
	var asked atomic.Bool
	b := testBrokerCheck(t, func(context.Context, string, Request) (string, error) {
		asked.Store(true)
		return "pw", nil
	}, func(*net.UnixConn, string) (int, []string, error) { return 0, nil, errors.New("not sudo") })
	token, _ := b.Grant("t")
	code, out, _ := runHelper(t, envOf(b, token), "p")
	if code != 1 || out != "" || asked.Load() {
		t.Fatalf("refused peer got %d %q, asked=%v", code, out, asked.Load())
	}
}

// The helper going away (sudo killed) withdraws the question.
func TestHelperGoneCancels(t *testing.T) {
	canceled := make(chan struct{})
	b := testBroker(t, []string{"sudo", "-A", "true"}, func(ctx context.Context, _ string, _ Request) (string, error) {
		<-ctx.Done()
		close(canceled)
		return "", ctx.Err()
	})
	token, _ := b.Grant("t")
	c, err := net.Dial("unix", b.sock)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := c.Write([]byte(`{"token":"` + token + `","prompt":"p"}` + "\n")); err != nil {
		t.Fatal(err)
	}
	time.Sleep(50 * time.Millisecond)
	c.Close()
	select {
	case <-canceled:
	case <-time.After(5 * time.Second):
		t.Fatal("the request wasn't withdrawn")
	}
}

func envOf(b *Broker, token string) map[string]string { env, _ := b.Env(token); return env }

func TestEnvAndScripts(t *testing.T) {
	b := testBroker(t, nil, nil)
	env, bin := b.Env("tok")
	want := map[string]string{
		"SUDO_ASKPASS": filepath.Join(b.dir, "bin", "askpass"),
		SocketEnv:      b.sock,
		TokenEnv:       "tok",
	}
	if len(env) != len(want) || bin != filepath.Join(b.dir, "bin") {
		t.Fatalf("env = %v, bin %q", env, bin)
	}
	for k, v := range want {
		if env[k] != v {
			t.Errorf("%s = %q, want %q", k, env[k], v)
		}
	}
	shim, err := os.ReadFile(filepath.Join(b.dir, "bin", "sudo"))
	if err != nil || !strings.HasSuffix(string(shim), "exec /usr/bin/sudo -A \"$@\"\n") {
		t.Fatalf("sudo shim = %q, %v", shim, err)
	}
	ask, _ := os.ReadFile(filepath.Join(b.dir, "bin", "askpass"))
	if !strings.Contains(string(ask), "exec /opt/everywhere askpass \"$@\"") {
		t.Fatalf("askpass = %q", ask)
	}
	if fi, _ := os.Stat(b.dir); fi.Mode().Perm() != 0o700 {
		t.Fatalf("dir mode %v", fi.Mode().Perm())
	}
}

func TestCommandLine(t *testing.T) {
	for argv, want := range map[string]string{
		"sudo\x00-A\x00systemctl\x00restart\x00nginx": "sudo systemctl restart nginx",
		"/usr/bin/sudo\x00tee\x00/etc/x y":            "sudo tee '/etc/x y'",
		"sudo\x00sh\x00-c\x00echo 'hi' > /f":          `sudo sh -c 'echo '\''hi'\'' > /f'`,
	} {
		if got := commandLine(strings.Split(argv, "\x00")); got != want {
			t.Errorf("commandLine(%q) = %q, want %q", argv, got, want)
		}
	}
}
