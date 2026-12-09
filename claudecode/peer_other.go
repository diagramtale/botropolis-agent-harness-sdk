//go:build !darwin && !linux

package claudecode

import (
	"errors"
	"net"
)

// peerPID is not known here: the hook refuses to trust the socket.
func peerPID(*net.UnixConn) (int, error) {
	return 0, errors.New("the gate socket's peer can't be checked on this system")
}
