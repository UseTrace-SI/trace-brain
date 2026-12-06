//go:build !unix && !windows

package redact

// lockMarkerKey is a no-op where no file lock is implemented; trace-brain
// locks the key on Unix (key_lock_unix.go) and Windows (key_lock_windows.go).
func lockMarkerKey(string) (func(), error) { return func() {}, nil }
