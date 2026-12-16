//go:build windows

package platform

import (
	"errors"
	"fmt"
	"os"
	"syscall"
)

// OpenNoFollow opens name in root for reading. On Windows it never follows a
// link at the final element of name: that element itself is opened, and
// anything but a regular file that is not a reparse point is refused. That
// excludes symbolic links, junctions and mount points, and also files whose
// data is supplied through a reparse point, such as files optimized by Data
// Deduplication.
func OpenNoFollow(root *os.Root, name string) (*os.File, error) {
	f, err := root.OpenFile(name, os.O_RDONLY|syscall.FILE_FLAG_OPEN_REPARSE_POINT, 0)
	if err != nil {
		return nil, err
	}
	if err := plainFile(f); err != nil {
		f.Close()
		return nil, &os.PathError{Op: "openat", Path: name, Err: err}
	}
	return f, nil
}

// OpenRegularNoFollow opens path for reading without following a link or
// reparse point at the final element, and refuses anything other than a plain
// regular file.
func OpenRegularNoFollow(path string) (*os.File, error) {
	f, err := os.OpenFile(path, os.O_RDONLY|syscall.FILE_FLAG_OPEN_REPARSE_POINT, 0)
	if err != nil {
		if errors.Is(err, syscall.EISDIR) {
			return nil, &os.PathError{Op: "open", Path: path, Err: fmt.Errorf("%w: %w", ErrNotRegularFile, err)}
		}
		return nil, err
	}
	if err := plainFile(f); err != nil {
		f.Close()
		return nil, &os.PathError{Op: "open", Path: path, Err: err}
	}
	return f, nil
}

// OpenAppendNoFollow opens path for appending (creating it with perm if
// absent) without following a link or reparse point at the final element.
func OpenAppendNoFollow(path string, perm os.FileMode) (*os.File, error) {
	f, err := os.OpenFile(path, os.O_CREATE|os.O_APPEND|os.O_WRONLY|syscall.FILE_FLAG_OPEN_REPARSE_POINT, perm)
	if err != nil {
		if errors.Is(err, syscall.EISDIR) {
			return nil, &os.PathError{Op: "open", Path: path, Err: fmt.Errorf("%w: %w", ErrNotRegularFile, err)}
		}
		return nil, err
	}
	if err := plainFile(f); err != nil {
		f.Close()
		return nil, &os.PathError{Op: "open", Path: path, Err: err}
	}
	return f, nil
}

// OpenRootReadWriteNoFollow opens name in root for reading and writing
// (creating it with perm if absent) without following a link or reparse point
// at the final element, and refuses anything other than a plain regular file.
func OpenRootReadWriteNoFollow(root *os.Root, name string, perm os.FileMode) (*os.File, error) {
	f, err := root.OpenFile(name, os.O_RDWR|os.O_CREATE|syscall.FILE_FLAG_OPEN_REPARSE_POINT, perm)
	if err != nil {
		if errors.Is(err, syscall.EISDIR) {
			return nil, &os.PathError{Op: "openat", Path: name, Err: fmt.Errorf("%w: %w", ErrNotRegularFile, err)}
		}
		return nil, err
	}
	if err := plainFile(f); err != nil {
		f.Close()
		return nil, &os.PathError{Op: "openat", Path: name, Err: err}
	}
	return f, nil
}

// IsTrustedGitRoot checks that dir is an existing directory and gitPath exists.
func IsTrustedGitRoot(dir, gitPath string) bool {
	dirInfo, err := os.Stat(dir)
	if err != nil || !dirInfo.IsDir() {
		return false
	}
	_, err = os.Lstat(gitPath)
	return err == nil
}
