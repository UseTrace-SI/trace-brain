package platform

import (
	"net/url"
	"path/filepath"
	"strings"
)

// FileURI returns the file: URI under which SQLite opens the database at the
// absolute path, with rawQuery as its query string.
//
// On Unix the path is the URI path. A Windows drive path is written with
// forward slashes and a leading slash so the drive letter stays in the URI
// path (`C:\Users\me\memory.db` -> `file:///C:/Users/me/memory.db`), and a
// Windows UNC path puts the server in the URI authority
// (`\\server\share\memory.db` -> `file://server/share/memory.db`).
func FileURI(path, rawQuery string) string {
	return fileURIForSeparator(path, rawQuery, filepath.Separator)
}

func fileURIForSeparator(path, rawQuery string, separator rune) string {
	host, uriPath := uriHostAndPath(path, separator)
	u := url.URL{Scheme: "file", Host: host, Path: uriPath, RawQuery: rawQuery}
	return u.String()
}

// uriHostAndPath converts an absolute path that uses separator into a file:
// URI authority host and path.
func uriHostAndPath(path string, separator rune) (string, string) {
	if separator == '/' {
		return "", path
	}
	path = strings.ReplaceAll(path, string(separator), "/")
	if rest, ok := strings.CutPrefix(path, "//?/UNC/"); ok {
		path = "//" + rest
	} else if rest, ok := strings.CutPrefix(path, "//?/"); ok {
		path = rest
	}
	if rest, ok := strings.CutPrefix(path, "//"); ok {
		if host, sharePath, hasSlash := strings.Cut(rest, "/"); host != "" && hasSlash {
			return host, "/" + sharePath
		}
	}
	if !strings.HasPrefix(path, "/") {
		path = "/" + path
	}
	return "", path
}
