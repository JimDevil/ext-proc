package extproc

import (
	"errors"
	"fmt"
	"net"
	"os"
	"time"
)

// unixSocketMode allows the peer container in the same Pod (shared fsGroup) to
// connect while keeping the socket unreadable to unrelated users.
const unixSocketMode os.FileMode = 0o660

// listenUnixSocket opens a Unix domain socket listener at path. A stale socket
// left by a crashed process is removed, but an active socket (accepting
// connections) or a non-socket file is never replaced. The returned cleanup
// removes the socket file if it is still the one this call created.
func listenUnixSocket(path string) (net.Listener, func(), error) {
	if fi, err := os.Lstat(path); err == nil {
		if fi.Mode()&os.ModeSocket == 0 {
			return nil, nil, fmt.Errorf("unix socket path %q exists and is not a socket", path)
		}
		conn, dialErr := net.DialTimeout("unix", path, time.Second)
		if dialErr == nil {
			_ = conn.Close()
			return nil, nil, fmt.Errorf("unix socket %q is already in use", path)
		}
		if os.IsPermission(dialErr) {
			return nil, nil, fmt.Errorf("unix socket %q exists but is not accessible: %w", path, dialErr)
		}
		// A refused/timed-out dial on an existing socket file means the owner
		// is gone (for example, a container crash with a shared emptyDir).
		if err := os.Remove(path); err != nil && !errors.Is(err, os.ErrNotExist) {
			return nil, nil, fmt.Errorf("remove stale unix socket %q: %w", path, err)
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		return nil, nil, fmt.Errorf("inspect unix socket path %q: %w", path, err)
	}

	lis, err := net.Listen("unix", path)
	if err != nil {
		return nil, nil, err
	}
	if err := os.Chmod(path, unixSocketMode); err != nil {
		_ = lis.Close()
		_ = os.Remove(path)
		return nil, nil, fmt.Errorf("set unix socket mode on %q: %w", path, err)
	}
	created, err := os.Lstat(path)
	if err != nil {
		_ = lis.Close()
		_ = os.Remove(path)
		return nil, nil, fmt.Errorf("inspect created unix socket %q: %w", path, err)
	}
	cleanup := func() {
		current, err := os.Lstat(path)
		if err != nil {
			return
		}
		if os.SameFile(created, current) {
			_ = os.Remove(path)
		}
	}
	return lis, cleanup, nil
}
