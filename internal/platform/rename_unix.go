//go:build unix

package platform

import "os"

// Rename renames oldpath to newpath, replacing newpath if it exists.
func Rename(oldpath, newpath string) error {
	return os.Rename(oldpath, newpath)
}
