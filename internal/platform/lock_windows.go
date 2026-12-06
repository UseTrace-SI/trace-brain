//go:build windows

package platform

import (
	"errors"
	"os"
	"syscall"

	"golang.org/x/sys/windows"
)

// allBytes locks the whole file, as flock does on Unix.
const allBytes = ^uint32(0)

// TryLock takes an exclusive lock on f without waiting. When another open
// file, in this or another process, holds the lock, it fails at once with an
// error for which LockHeld reports true.
//
// The lock is a LockFileEx byte-range lock over the whole file. Windows
// enforces it: while it is held, other handles cannot read or write the file,
// so f must be a file that is used for locking only.
func TryLock(f *os.File) error {
	return windows.LockFileEx(windows.Handle(f.Fd()), windows.LOCKFILE_EXCLUSIVE_LOCK|windows.LOCKFILE_FAIL_IMMEDIATELY, 0, allBytes, allBytes, new(windows.Overlapped))
}

// Unlock releases the lock taken by TryLock. Closing f releases it as well.
func Unlock(f *os.File) error {
	return windows.UnlockFileEx(windows.Handle(f.Fd()), 0, allBytes, allBytes, new(windows.Overlapped))
}

// LockHeld reports whether err, returned by TryLock, means that the lock is
// held elsewhere, so that trying again later can succeed.
func LockHeld(err error) bool {
	// ERROR_IO_PENDING is how a handle opened for overlapped I/O reports the
	// same refusal.
	return err == windows.ERROR_LOCK_VIOLATION || err == windows.ERROR_IO_PENDING
}

// OpenLockFile opens the file at path for TryLock, creating it when it is
// missing. It never follows a symbolic link at path: the link itself is
// opened and then refused, so its target is neither opened nor created.
func OpenLockFile(path string) (*os.File, error) {
	f, err := os.OpenFile(path, os.O_RDWR|os.O_CREATE|syscall.FILE_FLAG_OPEN_REPARSE_POINT, 0600)
	if err != nil {
		return nil, err
	}
	if err := plainFile(f); err != nil {
		f.Close()
		return nil, &os.PathError{Op: "open", Path: path, Err: err}
	}
	return f, nil
}

var errNotPlainFile = errors.New("is a link, another reparse point or not a regular file")

// plainFile reports an error unless the open file is a regular file that is
// not a reparse point. Symbolic links, junctions, mount points and every
// other kind of reparse point are refused, because the file was opened with
// FILE_FLAG_OPEN_REPARSE_POINT: its handle is the reparse point itself, not
// the data the reparse point stands for.
func plainFile(f *os.File) error {
	info, err := f.Stat()
	if err != nil {
		return err
	}
	data, ok := info.Sys().(*syscall.Win32FileAttributeData)
	if !ok || !info.Mode().IsRegular() || data.FileAttributes&syscall.FILE_ATTRIBUTE_REPARSE_POINT != 0 {
		return errNotPlainFile
	}
	return nil
}
