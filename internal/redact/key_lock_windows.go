//go:build windows

package redact

import (
	"errors"
	"time"

	"github.com/UseTrace-SI/trace-brain/internal/platform"
)

// lockMarkerKey takes an exclusive lock on the lock file at path, creating it
// without following a symlink, and returns the function that releases it. It
// never blocks for longer than markerKeyLockWait; on error callers may only
// publish a missing key.
func lockMarkerKey(path string) (func(), error) {
	f, err := platform.OpenLockFile(path)
	if err != nil {
		return nil, err
	}
	deadline := time.Now().Add(markerKeyLockWait)
	for {
		err = platform.TryLock(f)
		if err == nil {
			break
		}
		if !platform.LockHeld(err) {
			f.Close()
			return nil, err
		}
		if time.Now().After(deadline) {
			f.Close()
			return nil, errors.New("timed out waiting for the marker key lock")
		}
		time.Sleep(5 * time.Millisecond)
	}
	return func() {
		_ = platform.Unlock(f)
		f.Close()
	}, nil
}
