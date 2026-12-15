//go:build windows

package platform

import (
	"errors"

	"golang.org/x/sys/windows"
)

// IsSharingViolation reports whether err is Windows refusing to open a file
// that another process holds open without sharing it, as it does while that
// process renames the file. The refusal ends when the other handle closes.
func IsSharingViolation(err error) bool {
	return errors.Is(err, windows.ERROR_SHARING_VIOLATION)
}
