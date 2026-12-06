//go:build windows

package platform

import (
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
