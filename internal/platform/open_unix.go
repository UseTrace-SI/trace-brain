//go:build unix

package platform

import (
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
