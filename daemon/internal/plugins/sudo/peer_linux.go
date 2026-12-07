package sudo

import (
	"bytes"
	"errors"
	"fmt"
	"net"
	"os"
	"strconv"
	"strings"

	"golang.org/x/sys/unix"
)

const peerSupported = true

// checkPeer checks that c's other end is the askpass helper (the everywhere
// binary exe, run by this user) and that it was started by a real sudo:
// setuid root, run by this user. It returns that sudo's pid and argv.
func checkPeer(c *net.UnixConn, exe string) (int, []string, error) {
	raw, err := c.SyscallConn()
	if err != nil {
		return 0, nil, err
	}
	var cred *unix.Ucred
	var cerr error
	if err := raw.Control(func(fd uintptr) {
		cred, cerr = unix.GetsockoptUcred(int(fd), unix.SOL_SOCKET, unix.SO_PEERCRED)
	}); err != nil {
		return 0, nil, err
	}
	if cerr != nil {
		return 0, nil, cerr
	}
	uid := os.Getuid()
	if int(cred.Uid) != uid {
		return 0, nil, fmt.Errorf("peer runs as uid %d", cred.Uid)
	}
	pid := int(cred.Pid)
	self, err := os.Readlink(fmt.Sprintf("/proc/%d/exe", pid))
	if err != nil {
		return 0, nil, err
	}
	if strings.TrimSuffix(self, " (deleted)") != exe {
		return 0, nil, fmt.Errorf("peer is %s, not the askpass helper", self)
	}
	ppid, err := parentPID(pid)
	if err != nil {
		return 0, nil, err
	}
	status, err := os.ReadFile(fmt.Sprintf("/proc/%d/status", ppid))
	if err != nil {
		return 0, nil, err
	}
	name, real, effective := "", -1, -1
	for _, line := range strings.Split(string(status), "\n") {
		k, v, _ := strings.Cut(line, ":")
		f := strings.Fields(v)
		switch {
		case k == "Name" && len(f) > 0:
			name = f[0]
		case k == "Uid" && len(f) >= 2:
			real, _ = strconv.Atoi(f[0])
			effective, _ = strconv.Atoi(f[1])
		}
	}
	if name != "sudo" || real != uid || effective != 0 {
		return 0, nil, fmt.Errorf("the helper's parent (%q, uid %d/%d) isn't sudo", name, real, effective)
	}
	cmdline, err := os.ReadFile(fmt.Sprintf("/proc/%d/cmdline", ppid))
	if err != nil {
		return 0, nil, err
	}
	argv := strings.Split(string(bytes.TrimRight(cmdline, "\x00")), "\x00")
	return ppid, argv, nil
}

// parentPID reads pid's parent from /proc/pid/stat.
func parentPID(pid int) (int, error) {
	b, err := os.ReadFile(fmt.Sprintf("/proc/%d/stat", pid))
	if err != nil {
		return 0, err
	}
	// "pid (comm) state ppid ...": comm may hold spaces and parentheses.
	i := bytes.LastIndexByte(b, ')')
	if i < 0 {
		return 0, errors.New("unreadable stat")
	}
	f := strings.Fields(string(b[i+1:]))
	if len(f) < 2 {
		return 0, errors.New("unreadable stat")
	}
	return strconv.Atoi(f[1])
}

// hardenHelper keeps other processes of the user from attaching to the
// helper or reading its memory while it holds the password.
func hardenHelper() { _ = unix.Prctl(unix.PR_SET_DUMPABLE, 0, 0, 0, 0) }
