//go:build unix

package platform

import (
	"errors"
	"os"
	"syscall"
)

// TryLock takes an exclusive advisory lock on f without waiting. When another
// open file, in this or another process, holds the lock, it fails at once
// with an error for which LockHeld reports true.
func TryLock(f *os.File) error {
	return syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB)
}

// Unlock releases the lock taken by TryLock. Closing f releases it as well.
func Unlock(f *os.File) error {
	return syscall.Flock(int(f.Fd()), syscall.LOCK_UN)
}

// LockHeld reports whether err, returned by TryLock, means that the lock is
// held elsewhere or the syscall was interrupted, so trying again later can
// succeed.
func LockHeld(err error) bool {
	return errors.Is(err, syscall.EWOULDBLOCK) || errors.Is(err, syscall.EAGAIN) || errors.Is(err, syscall.EINTR)
}

// OpenLockFile opens the file at path for TryLock, creating it with mode
// 0600. It never follows a symbolic link at path and requires a regular file.
func OpenLockFile(path string) (*os.File, error) {
	f, err := os.OpenFile(path, os.O_RDWR|os.O_CREATE|syscall.O_NOFOLLOW, 0600)
	if err != nil {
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
