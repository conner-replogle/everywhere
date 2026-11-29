package main

import (
	"flag"
	"fmt"
	"net/url"
	"os/exec"
	"runtime"
	"strings"

	"github.com/conner-replogle/everywhere/daemon/internal/config"
)

// scratchCmd opens a new Scratch thread on this device in the browser: the
// web app's /d/<device>/scratch/new starts it and opens it. --print gives
// the link instead, for a launcher of one's own (a webapp window, a keybinding).
func scratchCmd(args []string) error {
	fs := flag.NewFlagSet("scratch", flag.ExitOnError)
	terminal := fs.Bool("terminal", false, "open a terminal instead of a Claude thread")
	kind := fs.String("kind", "", "thread kind (claude, terminal, or another agent)")
	printOnly := fs.Bool("print", false, "print the link instead of opening it")
	_ = fs.Parse(args)
	cfg, _, err := config.Load()
	if err != nil {
		return err
	}
	k := *kind
	if *terminal {
		k = "terminal"
	}
	link := scratchURL(cfg.Server, cfg.DeviceID, k, strings.Join(fs.Args(), " "))
	if *printOnly {
		fmt.Println(link)
		return nil
	}
	return openURL(link)
}

// scratchURL is the link that starts a Scratch thread on the device; kind
// and prompt are left out when empty (a claude thread, no first message).
func scratchURL(server, deviceID, kind, prompt string) string {
	u := strings.TrimRight(server, "/") + "/d/" + url.PathEscape(deviceID) + "/scratch/new"
	q := url.Values{}
	if kind != "" {
		q.Set("kind", kind)
	}
	if p := strings.TrimSpace(prompt); p != "" {
		q.Set("prompt", p)
	}
	if len(q) > 0 {
		u += "?" + q.Encode()
	}
	return u
}

func openURL(link string) error {
	var cmd *exec.Cmd
	switch runtime.GOOS {
	case "darwin":
		cmd = exec.Command("open", link)
	case "windows":
		cmd = exec.Command("rundll32", "url.dll,FileProtocolHandler", link)
	default:
		cmd = exec.Command("xdg-open", link)
	}
	if err := cmd.Start(); err != nil {
		return fmt.Errorf("open %s: %w", link, err)
	}
	return cmd.Process.Release()
}
