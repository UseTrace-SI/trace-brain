//go:build unix

package platform

import (
	"errors"
	"fmt"
	"os"
	"syscall"
)

// OpenNoFollow opens name in root for reading, with O_NOFOLLOW and with
// O_NONBLOCK, so that it does not block when name is a FIFO.
//
// On Unix this alone does not refuse every link. os.Root resolves symbolic
// links itself: it refuses one that leaves root, but opens the target of one
// that stays inside root, whether or not O_NOFOLLOW is given. A caller that
// must not read through a link therefore inspects name with Root.Lstat first
// and compares the opened file with os.SameFile.
func OpenNoFollow(root *os.Root, name string) (*os.File, error) {
	return root.OpenFile(name, os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0)
}

// OpenRegularNoFollow opens path for reading without following a symbolic link
// at the final path element and verifies via fstat that the opened descriptor
// is a regular file.
func OpenRegularNoFollow(path string) (*os.File, error) {
	f, err := os.OpenFile(path, os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0)
	if err != nil {
		if errors.Is(err, syscall.ELOOP) || errors.Is(err, syscall.EISDIR) || errors.Is(err, syscall.EMLINK) {
			return nil, &os.PathError{Op: "open", Path: path, Err: fmt.Errorf("%w: %w", ErrNotRegularFile, err)}
		}
		return nil, err
	}
	info, err := f.Stat()
	if err != nil {
		f.Close()
		return nil, err
	}
	if !info.Mode().IsRegular() {
		f.Close()
		return nil, &os.PathError{Op: "open", Path: path, Err: ErrNotRegularFile}
	}
	return f, nil
}

// OpenAppendNoFollow opens path for appending (creating it with perm if
// absent) without following a symbolic link at the final element or blocking on
// a FIFO, and verifies that the opened descriptor is a regular file.
func OpenAppendNoFollow(path string, perm os.FileMode) (*os.File, error) {
	f, err := os.OpenFile(path, os.O_CREATE|os.O_APPEND|os.O_WRONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, perm)
	if err != nil {
		if errors.Is(err, syscall.ELOOP) || errors.Is(err, syscall.EISDIR) || errors.Is(err, syscall.EMLINK) || errors.Is(err, syscall.ENXIO) {
			return nil, &os.PathError{Op: "open", Path: path, Err: fmt.Errorf("%w: %w", ErrNotRegularFile, err)}
		}
		return nil, err
	}
	info, err := f.Stat()
	if err != nil {
		f.Close()
		return nil, err
	}
	if !info.Mode().IsRegular() {
		f.Close()
		return nil, &os.PathError{Op: "open", Path: path, Err: ErrNotRegularFile}
	}
	return f, nil
}

// OpenRootReadWriteNoFollow opens name in root for reading and writing
// (creating it with perm if absent) without following a symbolic link at the
// final element or blocking on a FIFO, and verifies that the opened descriptor
// is a regular file. Callers that must also reject intra-root symbolic links
// inspect name with Root.Lstat and compare via os.SameFile.
func OpenRootReadWriteNoFollow(root *os.Root, name string, perm os.FileMode) (*os.File, error) {
	f, err := root.OpenFile(name, os.O_RDWR|os.O_CREATE|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, perm)
	if err != nil {
		if errors.Is(err, syscall.ELOOP) || errors.Is(err, syscall.EISDIR) || errors.Is(err, syscall.EMLINK) || errors.Is(err, syscall.ENXIO) {
			return nil, &os.PathError{Op: "openat", Path: name, Err: fmt.Errorf("%w: %w", ErrNotRegularFile, err)}
		}
		return nil, err
	}
	info, err := f.Stat()
	if err != nil {
		f.Close()
		return nil, err
	}
	if !info.Mode().IsRegular() {
		f.Close()
		return nil, &os.PathError{Op: "openat", Path: name, Err: ErrNotRegularFile}
	}
	return f, nil
}

// IsTrustedGitRoot reports whether dir and its .git entry satisfy Unix
// ownership and directory safety checks. It refuses world-writable sticky
// directories (such as /tmp) and directories or .git markers owned by a
// different effective user ID.
func IsTrustedGitRoot(dir, gitPath string) bool {
	dirInfo, err := os.Stat(dir)
	if err != nil || !dirInfo.IsDir() {
		return false
	}
	if dirInfo.Mode()&os.ModeSticky != 0 && dirInfo.Mode().Perm()&0o002 != 0 {
		return false
	}
	gitInfo, err := os.Lstat(gitPath)
	if err != nil {
		return false
	}
	euid := uint32(os.Geteuid())
	if st, ok := dirInfo.Sys().(*syscall.Stat_t); ok && st.Uid != euid {
		return false
	}
	if st, ok := gitInfo.Sys().(*syscall.Stat_t); ok && st.Uid != euid {
		return false
	}
	return true
}
