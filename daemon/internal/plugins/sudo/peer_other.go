//go:build !linux

package sudo

import (
	"errors"
	"net"
)

// Elsewhere the peer can't be checked the same way yet, so agents' sudo
// isn't offered.
const peerSupported = false

func checkPeer(*net.UnixConn, string) (int, []string, error) {
	return 0, nil, errors.New("unsupported")
}

func hardenHelper() {}
