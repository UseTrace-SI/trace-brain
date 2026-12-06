//go:build windows

package platform

import (
	"errors"
	"os"
	"time"

	"golang.org/x/sys/windows"
)

// renameWait bounds how long Rename keeps trying.
var renameWait = 2 * time.Second

// Rename renames oldpath to newpath, replacing newpath if it exists.
//
// Windows refuses to move or replace a file while another process has it open
// without delete sharing, as a reader polling the file, a virus scanner or an
// indexer does for a moment. Such a refusal is tried again for up to
// renameWait before it is reported.
func Rename(oldpath, newpath string) error {
	deadline := time.Now().Add(renameWait)
	delay := time.Millisecond
	for {
		err := os.Rename(oldpath, newpath)
		if err == nil || !openElsewhere(err) || time.Now().After(deadline) {
			return err
		}
		time.Sleep(delay)
		if delay < 32*time.Millisecond {
			delay *= 2
		}
	}
}

// openElsewhere reports whether err is how Windows refuses an operation on a
// file that is open in another process.
func openElsewhere(err error) bool {
	return errors.Is(err, windows.ERROR_ACCESS_DENIED) || errors.Is(err, windows.ERROR_SHARING_VIOLATION)
}
