//go:build linux

package sudo

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
)

// TestMain lets the test binary stand in for `everywhere askpass`.
func TestMain(m *testing.M) {
	if len(os.Args) > 1 && os.Args[1] == "askpass" {
		os.Exit(Helper(os.Args[2:]))
	}
	os.Exit(m.Run())
}

// TestLiveSudo runs the real sudo through the shim, without a terminal, and
// checks that the daemon accepts its askpass and sees the command. The user
// is "asked" and declines, so no password is ever tried.
// EW_LIVE_SUDO=1 runs it.
func TestLiveSudo(t *testing.T) {
	if os.Getenv("EW_LIVE_SUDO") == "" {
		t.Skip("set EW_LIVE_SUDO=1 to run sudo for real")
	}
	dir, err := os.MkdirTemp("", "ewsudo")
	if err != nil {
		t.Fatal(err)
	}
	defer os.RemoveAll(dir)
	asked := make(chan Request, 4)
	b, err := Start(dir, func(_ context.Context, thread string, r Request) (string, error) {
		if thread != "live" {
			t.Errorf("thread %q", thread)
		}
		asked <- r
		return "", errors.New("declined by the test")
	})
	if err != nil {
		t.Fatal(err)
	}
	defer b.Close()
	token, _ := b.Grant("live")

	// As an agent's shell runs it: the shim first on PATH, no terminal.
	env, bin := b.Env(token)
	cmd := exec.Command(filepath.Join(bin, "sudo"), "-k", "echo", "it ran")
	cmd.Env = append(os.Environ(), "PATH="+bin+":"+os.Getenv("PATH"))
	for k, v := range env {
		cmd.Env = append(cmd.Env, k+"="+v)
	}
	cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
	out, err := cmd.CombinedOutput()
	if err == nil || strings.Contains(string(out), "it ran") {
		t.Fatalf("sudo ran without a password: %v %s", err, out)
	}
	if !strings.Contains(string(out), "declined by the test") {
		t.Fatalf("sudo said %q", out)
	}
	select {
	case r := <-asked:
		if r.Command != "sudo -k echo 'it ran'" || !strings.Contains(r.Prompt, "password") {
			t.Fatalf("asked %+v", r)
		}
	default:
		t.Fatal("never asked")
	}

	// Something else using the token directly is refused without asking.
	direct := exec.Command(os.Args[0], "askpass", "x")
	direct.Env = cmd.Env
	if out, err := direct.CombinedOutput(); err == nil || !strings.Contains(string(out), "didn't come from sudo") {
		t.Fatalf("direct askpass: %v %s", err, out)
	}
	if len(asked) != 0 {
		t.Fatal("the user was asked for a request that didn't come from sudo")
	}
}
