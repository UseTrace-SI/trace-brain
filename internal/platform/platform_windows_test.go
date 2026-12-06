//go:build windows

package platform

import (
	"os"
	"path/filepath"
	"testing"
	"time"

	"golang.org/x/sys/windows"
)

// quote quotes a path for cmd.exe.
func quote(path string) string {
	return `"` + path + `"`
}

// detached reports whether this process has no console.
func detached() bool {
	_, err := windows.GetConsoleCP()
	return err != nil
}

// On Windows the entry itself is opened, so even a link whose target is a
// regular file inside the root is refused.
func TestOpenNoFollowRefusesALinkInsideTheRoot(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "guide.md"), []byte("document text"), 0600); err != nil {
		t.Fatal(err)
	}
	symlink(t, "guide.md", filepath.Join(dir, "inside.md"))
	root, err := os.OpenRoot(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer root.Close()
	if f, err := root.Open("inside.md"); err != nil {
		t.Fatalf("the link does not resolve, so this test would prove nothing: %v", err)
	} else {
		f.Close()
	}
	if f, err := OpenNoFollow(root, "inside.md"); err == nil {
		f.Close()
		t.Fatal("followed a link inside the root")
	}
}

// heldDestination stages a rename whose destination is open the way a reader
// has it open. It skips the test on a system that replaces such a file
// anyway.
func heldDestination(t *testing.T) (from, to string, reader *os.File) {
	t.Helper()
	dir := t.TempDir()
	from, to = filepath.Join(dir, "staged"), filepath.Join(dir, "published")
	if err := os.WriteFile(from, []byte("new"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(to, []byte("old"), 0600); err != nil {
		t.Fatal(err)
	}
	reader, err := os.Open(to)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { reader.Close() })
	if err := os.Rename(from, to); err == nil {
		t.Skip("this system replaces a file that is open elsewhere")
	} else if !openElsewhere(err) {
		t.Fatalf("replacing an open file failed in an unexpected way: %v", err)
	}
	return from, to, reader
}

func TestRenameWaitsForAReaderOfTheDestination(t *testing.T) {
	from, to, reader := heldDestination(t)
	release := time.AfterFunc(100*time.Millisecond, func() { reader.Close() })
	defer release.Stop()
	if err := Rename(from, to); err != nil {
		t.Fatal(err)
	}
	if data, err := os.ReadFile(to); err != nil || string(data) != "new" {
		t.Fatalf("destination holds %q: %v", data, err)
	}
}

func TestRenameGivesUpWhenTheDestinationStaysOpen(t *testing.T) {
	original := renameWait
	renameWait = 50 * time.Millisecond
	defer func() { renameWait = original }()
	from, to, _ := heldDestination(t)
	if err := Rename(from, to); !openElsewhere(err) {
		t.Fatalf("rename over a file that stays open: %v", err)
	}
	if data, err := os.ReadFile(to); err != nil || string(data) != "old" {
		t.Fatalf("destination holds %q: %v", data, err)
	}
}
