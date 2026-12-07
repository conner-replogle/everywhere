// Package sudo is the sudo plugin: an agent's sudo asks the user, in the
// app, to approve the command and type their password.
//
// A thread's agent runs with a sudo shim first on its PATH, which runs the
// real sudo with -A, and SUDO_ASKPASS set to `everywhere askpass`. When sudo
// needs a password it runs that helper, which connects to the daemon's
// socket. The daemon checks that the peer is that helper and that its parent
// is a real sudo (setuid root, run by this user), reads the command from that
// sudo rather than taking the helper's word for it, and asks the user. The
// password goes back down the socket to the helper, which hands it to sudo
// on its stdout: the agent never sees it.
//
// That keeps the password from the agent's tools and transcript, and makes
// each sudo a decision of the user's, about the command sudo will run. It is
// not a boundary against a hostile process of the same user, which could
// wait for the user to type their password in a terminal just as well.
package sudo

import (
	"bufio"
	"context"
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"time"
)

const (
	// TokenEnv carries a thread's token to the helper: which thread asks.
	TokenEnv = "EVERYWHERE_SUDO_TOKEN"
	// SocketEnv is where the helper reaches the daemon.
	SocketEnv = "EVERYWHERE_SUDO_SOCKET"

	// askTimeout is the longest a request waits for the user.
	askTimeout = 15 * time.Minute
	maxPrompt  = 200
)

// Request is one password prompt from a sudo, for the user to decide on.
type Request struct {
	// Command is the command line sudo was run with, without the -A the
	// shim adds.
	Command string
	// Prompt is sudo's own prompt, like "[sudo] password for conner: ".
	Prompt string
	// Retry: the same sudo asked before, so the password given was wrong.
	Retry bool
}

// AskFunc asks the user about r for the thread. It returns the password, or
// an error saying why there is none, which the agent sees on sudo's stderr.
type AskFunc func(ctx context.Context, threadID string, r Request) (string, error)

// Broker answers the helpers of the threads it has granted tokens to.
type Broker struct {
	dir  string // holds the socket and bin/
	sock string
	exe  string // the everywhere binary the helper must be
	ask  AskFunc
	// check vets a connection: checkPeer, or a stand-in in tests.
	check func(c *net.UnixConn, exe string) (sudoPID int, argv []string, err error)

	mu     sync.Mutex
	tokens map[string]string // token -> thread
	asked  map[int]time.Time // sudo pid -> when it last asked, to spot retries
	ln     net.Listener
}

// Supported reports whether agents' sudo can ask the user here.
func Supported() bool {
	if !peerSupported {
		return false
	}
	_, err := realSudo()
	return err == nil
}

// Start writes the shim and helper into dir and listens on a socket there.
func Start(dir string, ask AskFunc) (*Broker, error) {
	if !peerSupported {
		return nil, errors.New("sudo approval isn't supported on this system")
	}
	real, err := realSudo()
	if err != nil {
		return nil, err
	}
	exe, err := os.Executable()
	if err != nil {
		return nil, err
	}
	if r, err := filepath.EvalSymlinks(exe); err == nil {
		exe = r
	}
	return start(dir, ask, real, exe, checkPeer)
}

func start(dir string, ask AskFunc, real, exe string, check func(*net.UnixConn, string) (int, []string, error)) (*Broker, error) {
	b := &Broker{
		dir: dir, sock: filepath.Join(dir, "sock"), exe: exe, ask: ask, check: check,
		tokens: map[string]string{}, asked: map[int]time.Time{},
	}
	if err := os.MkdirAll(b.binDir(), 0o700); err != nil {
		return nil, err
	}
	if err := os.Chmod(dir, 0o700); err != nil {
		return nil, err
	}
	scripts := map[string]string{
		"sudo":    fmt.Sprintf("#!/bin/sh\n# Everywhere: sudo asks the user in the app (see SUDO_ASKPASS).\nexec %s -A \"$@\"\n", shellQuote(real)),
		"askpass": fmt.Sprintf("#!/bin/sh\nexec %s askpass \"$@\"\n", shellQuote(exe)),
	}
	for name, body := range scripts {
		if err := writeScript(filepath.Join(b.binDir(), name), body); err != nil {
			return nil, err
		}
	}
	_ = os.Remove(b.sock) // left by a daemon that didn't exit cleanly
	ln, err := net.Listen("unix", b.sock)
	if err != nil {
		return nil, fmt.Errorf("sudo socket: %w", err)
	}
	b.ln = ln
	go b.serve()
	return b, nil
}

func (b *Broker) binDir() string { return filepath.Join(b.dir, "bin") }

// Close stops listening; requests waiting for the user fail.
func (b *Broker) Close() {
	if b == nil {
		return
	}
	_ = b.ln.Close()
	_ = os.Remove(b.sock)
}

// Grant issues a token that identifies the thread to the broker; release
// revokes it.
func (b *Broker) Grant(threadID string) (token string, release func()) {
	buf := make([]byte, 32)
	_, _ = rand.Read(buf)
	token = base64.RawURLEncoding.EncodeToString(buf)
	b.mu.Lock()
	b.tokens[token] = threadID
	b.mu.Unlock()
	var once sync.Once
	return token, func() {
		once.Do(func() {
			b.mu.Lock()
			delete(b.tokens, token)
			b.mu.Unlock()
		})
	}
}

// Env is what a process whose sudo asks for token's thread needs set, and
// binDir is to go first on its PATH, for the shim.
func (b *Broker) Env(token string) (env map[string]string, binDir string) {
	return map[string]string{
		"SUDO_ASKPASS": filepath.Join(b.binDir(), "askpass"),
		SocketEnv:      b.sock,
		TokenEnv:       token,
	}, b.binDir()
}

func (b *Broker) serve() {
	for {
		c, err := b.ln.Accept()
		if err != nil {
			if !errors.Is(err, net.ErrClosed) {
				slog.Warn("sudo socket stopped", "err", err)
			}
			return
		}
		go b.handle(c.(*net.UnixConn))
	}
}

// wire is the helper's request.
type wire struct {
	Token  string `json:"token"`
	Prompt string `json:"prompt"`
}

// reply is the daemon's answer to the helper: first Ready once the helper
// has been checked, then the password or an error.
type reply struct {
	Ready    bool   `json:"ready,omitempty"`
	Password string `json:"password,omitempty"`
	Error    string `json:"error,omitempty"`
}

func (b *Broker) handle(c *net.UnixConn) {
	defer c.Close()
	answer := func(r reply) { _ = json.NewEncoder(c).Encode(r) }

	sudoPID, argv, err := b.check(c, b.exe)
	if err != nil {
		slog.Warn("sudo request refused", "err", err)
		answer(reply{Error: "this request didn't come from sudo through Everywhere's askpass"})
		return
	}
	// Checked: the helper may now shut others out of its /proc entries,
	// which would have hidden what it is.
	answer(reply{Ready: true})
	_ = c.SetReadDeadline(time.Now().Add(10 * time.Second))
	var w wire
	if err := json.NewDecoder(bufio.NewReader(c)).Decode(&w); err != nil {
		answer(reply{Error: "bad request"})
		return
	}
	_ = c.SetReadDeadline(time.Time{})
	b.mu.Lock()
	threadID, ok := b.tokens[w.Token]
	b.mu.Unlock()
	if !ok {
		answer(reply{Error: "this sudo isn't running for an Everywhere thread that's still open"})
		return
	}

	ctx, cancel := context.WithTimeout(context.Background(), askTimeout)
	defer cancel()
	// The helper going away (sudo stopped, the agent's command killed or
	// timed out) withdraws the request. It sends nothing more, so reads
	// fail only once it closes.
	go func() {
		buf := make([]byte, 64)
		for {
			if _, err := c.Read(buf); err != nil {
				cancel()
				return
			}
		}
	}()

	req := Request{Command: commandLine(argv), Prompt: clip(w.Prompt, maxPrompt), Retry: b.noteAsked(sudoPID)}
	password, err := b.ask(ctx, threadID, req)
	if err != nil {
		if errors.Is(err, context.DeadlineExceeded) {
			err = errors.New("no answer from the user in time")
		}
		answer(reply{Error: err.Error()})
		return
	}
	answer(reply{Password: password})
}

// noteAsked records that sudo pid asked, and reports whether it had already:
// sudo asks again after a wrong password.
func (b *Broker) noteAsked(pid int) bool {
	b.mu.Lock()
	defer b.mu.Unlock()
	now := time.Now()
	for p, at := range b.asked {
		if now.Sub(at) > askTimeout+time.Minute {
			delete(b.asked, p)
		}
	}
	_, again := b.asked[pid]
	b.asked[pid] = now
	return again
}

// Helper is `everywhere askpass`: it asks the daemon for the password and
// prints it for sudo. It returns the exit status.
func Helper(args []string) int {
	return helper(args, os.Stdout, os.Stderr, hardenHelper)
}

// helper asks for the password; harden runs once the daemon has checked it,
// before the request goes out.
func helper(args []string, stdout, stderr io.Writer, harden func()) int {
	fail := func(msg string) int {
		fmt.Fprintln(stderr, "everywhere: "+msg)
		return 1
	}
	sock, token := os.Getenv(SocketEnv), os.Getenv(TokenEnv)
	if sock == "" || token == "" {
		return fail("askpass runs only for sudo in an Everywhere agent thread")
	}
	c, err := net.Dial("unix", sock)
	if err != nil {
		return fail("can't reach the Everywhere daemon: " + err.Error())
	}
	defer c.Close()
	dec := json.NewDecoder(c)
	var r reply
	if err := dec.Decode(&r); err != nil {
		return fail("the Everywhere daemon didn't answer")
	}
	if r.Error != "" {
		return fail(r.Error)
	}
	harden()
	if err := json.NewEncoder(c).Encode(wire{Token: token, Prompt: strings.Join(args, " ")}); err != nil {
		return fail(err.Error())
	}
	r = reply{}
	if err := dec.Decode(&r); err != nil {
		return fail("the Everywhere daemon didn't answer")
	}
	if r.Error != "" {
		return fail(r.Error)
	}
	if _, err := fmt.Fprintln(stdout, r.Password); err != nil {
		return 1
	}
	return 0
}

// realSudo is the system's sudo, never a shim of ours.
func realSudo() (string, error) {
	for _, p := range []string{"/usr/bin/sudo", "/bin/sudo", "/usr/local/bin/sudo", "/run/wrappers/bin/sudo"} {
		if fi, err := os.Stat(p); err == nil && fi.Mode()&os.ModeSetuid != 0 {
			return p, nil
		}
	}
	p, err := exec.LookPath("sudo")
	if err != nil {
		return "", errors.New("sudo isn't installed")
	}
	if fi, err := os.Stat(p); err != nil || fi.Mode()&os.ModeSetuid == 0 {
		return "", fmt.Errorf("%s isn't setuid", p)
	}
	return p, nil
}

func writeScript(path, body string) error {
	if cur, err := os.ReadFile(path); err == nil && string(cur) == body {
		return nil
	}
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, []byte(body), 0o700); err != nil {
		return err
	}
	return os.Rename(tmp, path)
}

// commandLine is sudo's argv as a command to show, without the -A the shim
// put first.
func commandLine(argv []string) string {
	if len(argv) == 0 {
		return "sudo"
	}
	args := argv[1:]
	if len(args) > 0 && args[0] == "-A" {
		args = args[1:]
	}
	parts := []string{"sudo"}
	for _, a := range args {
		parts = append(parts, shellQuote(a))
	}
	return clip(strings.Join(parts, " "), 8<<10)
}

// shellQuote quotes s for sh when it needs it.
func shellQuote(s string) string {
	if s != "" && strings.IndexFunc(s, func(r rune) bool {
		return !(r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' || strings.ContainsRune("-_./=:,+@%", r))
	}) < 0 {
		return s
	}
	return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'"
}

func clip(s string, n int) string {
	if len(s) <= n {
		return s
	}
	return s[:n] + "…"
}
