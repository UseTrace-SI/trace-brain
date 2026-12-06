//go:build unix

package platform

import (
	"os"
	"strings"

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
