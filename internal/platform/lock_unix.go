//go:build unix

package platform

import (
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
// held elsewhere, so that trying again later can succeed.
func LockHeld(err error) bool {
	return err == syscall.EWOULDBLOCK
}

// OpenLockFile opens the file at path for TryLock, creating it with mode
// 0600. It never follows a symbolic link at path.
func OpenLockFile(path string) (*os.File, error) {
	return os.OpenFile(path, os.O_RDWR|os.O_CREATE|syscall.O_NOFOLLOW, 0600)
}
