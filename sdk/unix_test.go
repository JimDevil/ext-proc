package extproc

import (
	"errors"
	"net"
	"os"
	"path/filepath"
	"testing"
)

func shortTempDir(t *testing.T) string {
	t.Helper()
	// Unix socket paths have a tight length limit (104 bytes on macOS), so
	// avoid t.TempDir's long test-name path.
	dir, err := os.MkdirTemp("/tmp", "extproc-uds-")
	if err != nil {
		t.Fatalf("create temp dir: %v", err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	return dir
}

func TestListenUnixSocket(t *testing.T) {
	t.Parallel()

	path := filepath.Join(shortTempDir(t), "ext-proc.sock")
	lis, cleanup, err := listenUnixSocket(path)
	if err != nil {
		t.Fatalf("listenUnixSocket failed: %v", err)
	}
	if lis.Addr().Network() != "unix" {
		t.Fatalf("unexpected listener network: %s", lis.Addr().Network())
	}
	info, err := os.Lstat(path)
	if err != nil {
		t.Fatalf("stat socket: %v", err)
	}
	if info.Mode()&os.ModeSocket == 0 {
		t.Fatalf("path is not a socket: %v", info.Mode())
	}
	if perm := info.Mode().Perm(); perm != unixSocketMode {
		t.Fatalf("socket permissions = %04o, want %04o", perm, unixSocketMode)
	}
	conn, err := net.Dial("unix", path)
	if err != nil {
		t.Fatalf("dial unix socket: %v", err)
	}
	_ = conn.Close()

	_ = lis.Close()
	cleanup()
	cleanup() // idempotent
	if _, err := os.Lstat(path); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("cleanup must remove the socket, stat err=%v", err)
	}
}

func TestListenUnixSocketRemovesStaleSocket(t *testing.T) {
	t.Parallel()

	path := filepath.Join(shortTempDir(t), "ext-proc.sock")
	old, err := net.Listen("unix", path)
	if err != nil {
		t.Fatalf("create stale socket: %v", err)
	}
	old.(*net.UnixListener).SetUnlinkOnClose(false)
	_ = old.Close()

	lis, cleanup, err := listenUnixSocket(path)
	if err != nil {
		t.Fatalf("stale socket must be replaced: %v", err)
	}
	defer cleanup()
	_ = lis.Close()
}

func TestListenUnixSocketRejectsActiveSocket(t *testing.T) {
	t.Parallel()

	path := filepath.Join(shortTempDir(t), "ext-proc.sock")
	active, err := net.Listen("unix", path)
	if err != nil {
		t.Fatalf("create active socket: %v", err)
	}
	defer active.Close()

	if _, _, err := listenUnixSocket(path); err == nil {
		t.Fatal("an active socket must not be replaced")
	}
	conn, err := net.Dial("unix", path)
	if err != nil {
		t.Fatalf("active listener must remain reachable: %v", err)
	}
	_ = conn.Close()
}

func TestListenUnixSocketRejectsNonSocket(t *testing.T) {
	t.Parallel()

	path := filepath.Join(shortTempDir(t), "ext-proc.sock")
	if err := os.WriteFile(path, []byte("keep"), 0o600); err != nil {
		t.Fatalf("write file: %v", err)
	}
	if _, _, err := listenUnixSocket(path); err == nil {
		t.Fatal("a regular file must not be replaced by a socket")
	}
	got, err := os.ReadFile(path)
	if err != nil || string(got) != "keep" {
		t.Fatalf("regular file must be preserved: %q err=%v", got, err)
	}
}
