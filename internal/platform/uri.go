package platform

import (
	"net/url"
	"path/filepath"
	"strings"
)

// FileURI returns the file: URI under which SQLite opens the database at the
// absolute path, with rawQuery as its query string.
//
// On Unix the path is the URI path. A Windows path is first written the way
// SQLite expects it: with forward slashes and a slash before the drive
// letter, so `C:\Users\me\memory.db` becomes file:///C:/Users/me/memory.db.
// Left as it is, the drive letter would be read as the URI's authority, which
// SQLite rejects.
func FileURI(path, rawQuery string) string {
	u := url.URL{Scheme: "file", Path: uriPath(path, filepath.Separator), RawQuery: rawQuery}
	return u.String()
}

// uriPath converts an absolute path that uses separator into a URI path.
func uriPath(path string, separator rune) string {
	if separator == '/' {
		return path
	}
	path = strings.ReplaceAll(path, string(separator), "/")
	if !strings.HasPrefix(path, "/") {
		path = "/" + path
	}
	return path
}
