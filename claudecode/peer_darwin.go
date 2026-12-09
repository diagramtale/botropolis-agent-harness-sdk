package claudecode

import (
	"net"
	"syscall"
)

// peerPID is the process at the other end of conn (LOCAL_PEERPID).
func peerPID(conn *net.UnixConn) (int, error) {
	raw, err := conn.SyscallConn()
	if err != nil {
		return 0, err
	}
	var pid int
	var sockErr error
	err = raw.Control(func(fd uintptr) {
		const solLocal, localPeerPID = 0, 0x002
		pid, sockErr = syscall.GetsockoptInt(int(fd), solLocal, localPeerPID)
	})
	if err != nil {
		return 0, err
	}
	return pid, sockErr
}
