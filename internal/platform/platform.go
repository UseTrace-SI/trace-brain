// Package platform holds the operating-system primitives trace-brain needs,
// one small file per system: advisory file locks, opening a file without
// following a link, replacing a file, running a command together with every
// process it starts, starting a detached background process, and the file:
// URI under which SQLite opens a path.
//
// Unix and Windows are implemented. The Unix files hold the calls their
// callers made before this package existed, unchanged.
package platform

import "errors"

// ErrNotRegularFile reports that a path opened without following links is a
// symbolic link, reparse point, directory, FIFO, device or other non-regular
// file.
var ErrNotRegularFile = errors.New("is a link, another reparse point or not a regular file")
