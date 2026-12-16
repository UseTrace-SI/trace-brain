//go:build unix

package platform

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"golang.org/x/sys/unix"
)

// quote quotes a path for sh.
func quote(path string) string {
	return "'" + strings.ReplaceAll(path, "'", `'\''`) + "'"
}

// detached reports whether this process leads a session of its own.
func detached() bool {
	session, err := unix.Getsid(0)
	return err == nil && session == os.Getpid()
}

func TestLockHeldTreatsEINTRAsRetryable(t *testing.T) {
	if !LockHeld(syscall.EINTR) {
		t.Fatal("LockHeld(syscall.EINTR) = false; want true")
	}
	if !LockHeld(fmt.Errorf("wrapped: %w", syscall.EINTR)) {
		t.Fatal("LockHeld(wrapped EINTR) = false; want true")
	}
	if !LockHeld(syscall.EWOULDBLOCK) || !LockHeld(syscall.EAGAIN) {
		t.Fatal("LockHeld rejected EWOULDBLOCK/EAGAIN")
	}
}

func TestIsTrustedGitRootRefusesStickyWorldWritableDir(t *testing.T) {
	// /tmp (when sticky+world-writable) must never be treated as a trusted git root.
	if info, err := os.Stat("/tmp"); err == nil && info.Mode()&os.ModeSticky != 0 && info.Mode().Perm()&0o002 != 0 {
		if IsTrustedGitRoot("/tmp", "/tmp/.git") {
			t.Fatal("IsTrustedGitRoot accepted /tmp")
		}
	}
	dir := t.TempDir()
	gitDir := filepath.Join(dir, ".git")
	if err := os.Mkdir(gitDir, 0o700); err != nil {
		t.Fatal(err)
	}
	if !IsTrustedGitRoot(dir, gitDir) {
		t.Fatalf("IsTrustedGitRoot rejected user-owned temp repo %s", dir)
	}
}

func TestOpenAppendNoFollowRefusesFIFOWithoutDeadlock(t *testing.T) {
	dir := t.TempDir()
	fifo := filepath.Join(dir, "watch.log")
	if err := syscall.Mkfifo(fifo, 0o600); err != nil {
		t.Fatalf("mkfifo: %v", err)
	}
	root, err := os.OpenRoot(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer root.Close()

	runNonBlocking := func(name string, fn func() (*os.File, error)) {
		t.Helper()
		done := make(chan error, 1)
		go func() {
			f, err := fn()
			if err == nil {
				f.Close()
			}
			done <- err
		}()
		select {
		case err := <-done:
			if !errors.Is(err, ErrNotRegularFile) {
				t.Fatalf("%s on FIFO = %v; want ErrNotRegularFile", name, err)
			}
		case <-time.After(2 * time.Second):
			t.Fatalf("%s deadlocked opening FIFO", name)
		}
	}

	// Without a reader: O_WRONLY|O_NONBLOCK returns ENXIO -> ErrNotRegularFile.
	runNonBlocking("OpenAppendNoFollow(no reader)", func() (*os.File, error) {
		return OpenAppendNoFollow(fifo, 0o600)
	})
	runNonBlocking("OpenRegularNoFollow(no reader)", func() (*os.File, error) {
		return OpenRegularNoFollow(fifo)
	})
	runNonBlocking("OpenRootReadWriteNoFollow(no reader)", func() (*os.File, error) {
		return OpenRootReadWriteNoFollow(root, "watch.log", 0o600)
	})

	// With an active reader: open succeeds non-blockingly and fstat rejects !IsRegular().
	reader, err := os.OpenFile(fifo, os.O_RDONLY|syscall.O_NONBLOCK, 0)
	if err != nil {
		t.Fatalf("open FIFO reader: %v", err)
	}
	defer reader.Close()
	runNonBlocking("OpenAppendNoFollow(with reader)", func() (*os.File, error) {
		return OpenAppendNoFollow(fifo, 0o600)
	})
	runNonBlocking("OpenRootReadWriteNoFollow(with reader)", func() (*os.File, error) {
		return OpenRootReadWriteNoFollow(root, "watch.log", 0o600)
	})
}
