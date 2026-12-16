package platform

import (
	"bytes"
	"context"
	"database/sql"
	"errors"
	"fmt"
	"io"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	_ "modernc.org/sqlite"
)

// The test binary doubles as the helper process of the tests below: started
// with helperEnv set, it plays the named part instead of running tests. A
// helper needs no arguments, so its command line needs no shell quoting
// beyond the path of the binary.
const (
	helperEnv = "TRACE_BRAIN_PLATFORM_HELPER"
	fileEnv   = "TRACE_BRAIN_PLATFORM_FILE"
)

// helperLifetime bounds how long a helper that was not ended lingers.
const helperLifetime = time.Minute

// patience bounds how long a test waits for another process.
const patience = 20 * time.Second

func TestMain(m *testing.M) {
	if part := os.Getenv(helperEnv); part != "" {
		os.Exit(helper(part, os.Getenv(fileEnv)))
	}
	os.Exit(m.Run())
}

func helper(part, file string) int {
	fail := func(err error) int {
		fmt.Fprintln(os.Stderr, "helper", part+":", err)
		return 1
	}
	switch part {
	case "cat":
		if _, err := io.Copy(os.Stdout, os.Stdin); err != nil {
			return fail(err)
		}
	case "sleep":
		time.Sleep(helperLifetime)
	case "tree":
		// Start a process that inherits standard output and would outlive
		// this one if only this one were ended.
		self, err := os.Executable()
		if err != nil {
			return fail(err)
		}
		child := exec.Command(self)
		child.Env = append(os.Environ(), helperEnv+"=sleep")
		child.Stdout, child.Stderr = os.Stdout, os.Stderr
		if err := child.Start(); err != nil {
			return fail(err)
		}
		if err := os.WriteFile(file, []byte(fmt.Sprint(child.Process.Pid)), 0600); err != nil {
			return fail(err)
		}
		_ = child.Wait()
	case "lock":
		f, err := OpenLockFile(file)
		if err != nil {
			return fail(err)
		}
		if err := TryLock(f); err != nil {
			return fail(err)
		}
		if err := os.WriteFile(file+".held", []byte("held"), 0600); err != nil {
			return fail(err)
		}
		time.Sleep(helperLifetime)
	case "detached":
		if err := os.WriteFile(file, []byte(fmt.Sprint(detached())), 0600); err != nil {
			return fail(err)
		}
		time.Sleep(helperLifetime)
	default:
		return fail(errors.New("unknown part"))
	}
	return 0
}

// helperCommand returns the test binary set up to play part.
func helperCommand(t *testing.T, part, file string) *exec.Cmd {
	t.Helper()
	c := exec.Command(self(t))
	c.Env = helperEnviron(part, file)
	c.Stderr = os.Stderr
	return c
}

func helperEnviron(part, file string) []string {
	return append(os.Environ(), helperEnv+"="+part, fileEnv+"="+file)
}

func self(t *testing.T) string {
	t.Helper()
	path, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	return path
}

// waitForFile returns the content of the file a helper writes when it is
// ready.
func waitForFile(t *testing.T, path string) string {
	t.Helper()
	deadline := time.Now().Add(patience)
	for {
		if data, err := os.ReadFile(path); err == nil && len(data) > 0 {
			return string(data)
		}
		if time.Now().After(deadline) {
			t.Fatalf("helper did not write %s", path)
		}
		time.Sleep(5 * time.Millisecond)
	}
}

// symlink creates a symbolic link, or skips the test where the system or the
// account does not allow one.
func symlink(t *testing.T, target, link string) {
	t.Helper()
	if err := os.Symlink(target, link); err != nil {
		t.Skipf("symbolic links are unavailable: %v", err)
	}
}

func TestFileURIPath(t *testing.T) {
	for _, tc := range []struct {
		separator            rune
		path, rawQuery, want string
	}{
		{'/', "/home/me/notes/memory.db", "", "file:///home/me/notes/memory.db"},
		{'/', `/home/me/back\slash.db`, "", "file:///home/me/back%5Cslash.db"},
		{'\\', `C:\Users\me\memory.db`, "", "file:///C:/Users/me/memory.db"},
		{'\\', `C:/Users/me/memory.db`, "", "file:///C:/Users/me/memory.db"},
		{'\\', `C:\Users\me\a b.db`, "mode=ro", "file:///C:/Users/me/a%20b.db?mode=ro"},
		{'\\', `\\server\share\memory.db`, "", "file://server/share/memory.db"},
		{'\\', `\\server\share\a b.db`, "mode=ro", "file://server/share/a%20b.db?mode=ro"},
		{'\\', `\\?\C:\Users\me\memory.db`, "mode=ro", "file:///C:/Users/me/memory.db?mode=ro"},
		{'\\', `\\?\UNC\server\share\memory.db`, "mode=ro", "file://server/share/memory.db?mode=ro"},
	} {
		if got := fileURIForSeparator(tc.path, tc.rawQuery, tc.separator); got != tc.want {
			t.Errorf("fileURIForSeparator(%q, %q, %q) = %q, want %q", tc.path, tc.rawQuery, tc.separator, got, tc.want)
		}
	}
}

func TestFileURIKeepsTheUnixForm(t *testing.T) {
	if filepath.Separator != '/' {
		t.Skip("the path is rewritten on this system")
	}
	path, query := "/home/me/a b#c/memory.db", "mode=ro&_pragma=busy_timeout(2000)"
	previous := url.URL{Scheme: "file", Path: path, RawQuery: query}
	if got := FileURI(path, query); got != previous.String() {
		t.Fatalf("FileURI = %q, want %q", got, previous.String())
	}
}

// SQLite must open exactly the named file through the URI, on every system
// and for names that need escaping, and must honor the query.
func TestFileURIOpensTheNamedDatabase(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "a b#c%d")
	if err := os.Mkdir(dir, 0700); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, "memory.db")
	db, err := sql.Open("sqlite", FileURI(path, "_pragma=busy_timeout(2000)"))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec("CREATE TABLE t(v TEXT); INSERT INTO t VALUES('kept')"); err != nil {
		db.Close()
		t.Fatal(err)
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	if info, err := os.Stat(path); err != nil || info.Size() == 0 {
		t.Fatalf("database was not written to %s: %v", path, err)
	}
	readOnly, err := sql.Open("sqlite", FileURI(path, "mode=ro&_pragma=busy_timeout(2000)"))
	if err != nil {
		t.Fatal(err)
	}
	defer readOnly.Close()
	var value string
	if err := readOnly.QueryRow("SELECT v FROM t").Scan(&value); err != nil || value != "kept" {
		t.Fatalf("read %q: %v", value, err)
	}
	if _, err := readOnly.Exec("INSERT INTO t VALUES('refused')"); err == nil {
		t.Fatal("mode=ro was not honored")
	}
}

func TestTryLockExcludesAnotherOpenFile(t *testing.T) {
	path := filepath.Join(t.TempDir(), "state.lock")
	first, err := OpenLockFile(path)
	if err != nil {
		t.Fatal(err)
	}
	defer first.Close()
	second, err := OpenLockFile(path)
	if err != nil {
		t.Fatal(err)
	}
	defer second.Close()
	if err := TryLock(first); err != nil {
		t.Fatal(err)
	}
	if err := TryLock(second); err == nil || !LockHeld(err) {
		t.Fatalf("second lock: %v, want an error that reports a held lock", err)
	}
	if err := Unlock(first); err != nil {
		t.Fatal(err)
	}
	if err := TryLock(second); err != nil {
		t.Fatalf("lock after unlock: %v", err)
	}
	// Closing the file releases its lock.
	if err := second.Close(); err != nil {
		t.Fatal(err)
	}
	if err := TryLock(first); err != nil {
		t.Fatalf("lock after the holder was closed: %v", err)
	}
	if LockHeld(nil) || LockHeld(os.ErrNotExist) {
		t.Fatal("LockHeld accepts an unrelated error")
	}
}

// The watcher relies on both halves: a second process is refused while the
// first runs, and a process that dies without unlocking does not keep the
// lock.
func TestLockIsHeldAcrossProcessesAndReleasedWhenTheHolderDies(t *testing.T) {
	path := filepath.Join(t.TempDir(), "state.lock")
	holder := helperCommand(t, "lock", path)
	if err := holder.Start(); err != nil {
		t.Fatal(err)
	}
	defer func() {
		_ = holder.Process.Kill()
		_ = holder.Wait()
	}()
	waitForFile(t, path+".held")
	f, err := OpenLockFile(path)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	if err := TryLock(f); err == nil || !LockHeld(err) {
		t.Fatalf("lock while another process holds it: %v", err)
	}
	if err := holder.Process.Kill(); err != nil {
		t.Fatal(err)
	}
	_ = holder.Wait()
	deadline := time.Now().Add(patience)
	for {
		err := TryLock(f)
		if err == nil {
			break
		}
		if !LockHeld(err) {
			t.Fatal(err)
		}
		if time.Now().After(deadline) {
			t.Fatal("the lock of a dead process was not released")
		}
		time.Sleep(10 * time.Millisecond)
	}
}

func TestOpenLockFileCreatesAndReopens(t *testing.T) {
	path := filepath.Join(t.TempDir(), "state.lock")
	for range 2 {
		f, err := OpenLockFile(path)
		if err != nil {
			t.Fatal(err)
		}
		if err := f.Close(); err != nil {
			t.Fatal(err)
		}
	}
	if info, err := os.Lstat(path); err != nil || !info.Mode().IsRegular() {
		t.Fatalf("lock file: %v %v", info, err)
	}
}

func TestOpenLockFileNeverFollowsALink(t *testing.T) {
	dir := t.TempDir()
	missing := filepath.Join(dir, "missing")
	symlink(t, missing, filepath.Join(dir, "dangling.lock"))
	if f, err := OpenLockFile(filepath.Join(dir, "dangling.lock")); err == nil {
		f.Close()
		t.Fatal("opened a dangling link")
	}
	if _, err := os.Lstat(missing); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("created the target of the link: %v", err)
	}
	existing := filepath.Join(dir, "existing")
	if err := os.WriteFile(existing, []byte("unrelated"), 0600); err != nil {
		t.Fatal(err)
	}
	symlink(t, existing, filepath.Join(dir, "resolving.lock"))
	if f, err := OpenLockFile(filepath.Join(dir, "resolving.lock")); err == nil {
		f.Close()
		t.Fatal("opened the target of a link")
	}
}

func TestOpenNoFollowOpensARegularFile(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "guide.md"), []byte("document text"), 0600); err != nil {
		t.Fatal(err)
	}
	root, err := os.OpenRoot(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer root.Close()
	f, err := OpenNoFollow(root, "guide.md")
	if err != nil {
		t.Fatal(err)
	}
	data, err := io.ReadAll(f)
	f.Close()
	if err != nil || string(data) != "document text" {
		t.Fatalf("read %q: %v", data, err)
	}
	if f, err := OpenNoFollow(root, "absent.md"); !errors.Is(err, os.ErrNotExist) {
		if err == nil {
			f.Close()
		}
		t.Fatalf("missing file: %v, want a not-exist error", err)
	}
}

// A link that leaves the root is refused on every system. One that stays
// inside the root is refused by OpenNoFollow itself only on Windows (see
// platform_windows_test.go); on Unix os.Root resolves it, and the document
// reader refuses it by comparing the opened file with the entry it inspected.
func TestOpenNoFollowRefusesALinkOutOfTheRoot(t *testing.T) {
	dir := t.TempDir()
	outside := filepath.Join(t.TempDir(), "secret.md")
	if err := os.WriteFile(outside, []byte("document text"), 0600); err != nil {
		t.Fatal(err)
	}
	symlink(t, outside, filepath.Join(dir, "outside.md"))
	root, err := os.OpenRoot(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer root.Close()
	if f, err := OpenNoFollow(root, "outside.md"); err == nil {
		f.Close()
		t.Fatal("followed a link out of the root")
	}
}

func TestOpenRegularNoFollowAndOpenAppendNoFollow(t *testing.T) {
	dir := t.TempDir()
	reg := filepath.Join(dir, "regular.txt")
	if err := os.WriteFile(reg, []byte("hello"), 0o600); err != nil {
		t.Fatal(err)
	}
	f, err := OpenRegularNoFollow(reg)
	if err != nil {
		t.Fatalf("OpenRegularNoFollow regular file: %v", err)
	}
	data, err := io.ReadAll(f)
	f.Close()
	if err != nil || string(data) != "hello" {
		t.Fatalf("read %q: %v", data, err)
	}
	if f, err := OpenRegularNoFollow(filepath.Join(dir, "missing.txt")); !errors.Is(err, os.ErrNotExist) {
		if err == nil {
			f.Close()
		}
		t.Fatalf("missing file: %v, want os.ErrNotExist", err)
	}
	if f, err := OpenRegularNoFollow(dir); !errors.Is(err, ErrNotRegularFile) {
		if err == nil {
			f.Close()
		}
		t.Fatalf("directory: %v, want ErrNotRegularFile", err)
	}
	if f, err := OpenAppendNoFollow(dir, 0o600); !errors.Is(err, ErrNotRegularFile) {
		if err == nil {
			f.Close()
		}
		t.Fatalf("OpenAppendNoFollow directory: %v, want ErrNotRegularFile", err)
	}

	link := filepath.Join(dir, "link.txt")
	symlink(t, reg, link)
	if f, err := OpenRegularNoFollow(link); !errors.Is(err, ErrNotRegularFile) {
		if err == nil {
			f.Close()
		}
		t.Fatalf("OpenRegularNoFollow symlink: %v, want ErrNotRegularFile", err)
	}
	if f, err := OpenAppendNoFollow(link, 0o600); !errors.Is(err, ErrNotRegularFile) {
		if err == nil {
			f.Close()
		}
		t.Fatalf("OpenAppendNoFollow symlink: %v, want ErrNotRegularFile", err)
	}
	danglingTarget := filepath.Join(dir, "dangling-target.txt")
	dangling := filepath.Join(dir, "dangling.txt")
	symlink(t, danglingTarget, dangling)
	if f, err := OpenAppendNoFollow(dangling, 0o600); err == nil {
		f.Close()
		t.Fatal("OpenAppendNoFollow followed dangling symlink")
	}
	if _, err := os.Lstat(danglingTarget); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("OpenAppendNoFollow created dangling symlink target: %v", err)
	}
	appFile := filepath.Join(dir, "append.log")
	af, err := OpenAppendNoFollow(appFile, 0o600)
	if err != nil {
		t.Fatalf("OpenAppendNoFollow new file: %v", err)
	}
	if _, err := af.WriteString("line1\n"); err != nil {
		af.Close()
		t.Fatal(err)
	}
	af.Close()
	if got, err := os.ReadFile(appFile); err != nil || string(got) != "line1\n" {
		t.Fatalf("append log: %q %v", got, err)
	}
}

func TestRenameReplacesTheDestination(t *testing.T) {
	dir := t.TempDir()
	from, to := filepath.Join(dir, "staged"), filepath.Join(dir, "published")
	if err := os.WriteFile(from, []byte("new"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(to, []byte("old"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := Rename(from, to); err != nil {
		t.Fatal(err)
	}
	if data, err := os.ReadFile(to); err != nil || string(data) != "new" {
		t.Fatalf("destination holds %q: %v", data, err)
	}
	if _, err := os.Lstat(from); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("source still exists: %v", err)
	}
	start := time.Now()
	if err := Rename(from, to); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("missing source: %v, want a not-exist error", err)
	}
	if elapsed := time.Since(start); elapsed > time.Second {
		t.Fatalf("a missing source was retried for %s", elapsed)
	}
}

func TestShellCommandRunsALineThroughTheShell(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), patience)
	defer cancel()
	c, err := ShellCommand(ctx, "echo spoken")
	if err != nil {
		t.Fatal(err)
	}
	var output bytes.Buffer
	c.Stdout = &output
	if err := RunTree(c); err != nil {
		t.Fatal(err)
	}
	if got := strings.TrimSpace(output.String()); got != "spoken" {
		t.Fatalf("output %q", got)
	}
	c, err = ShellCommand(ctx, "exit 3")
	if err != nil {
		t.Fatal(err)
	}
	var exit *exec.ExitError
	if err := RunTree(c); !errors.As(err, &exit) || exit.ExitCode() != 3 {
		t.Fatalf("exit status: %v, want 3", err)
	}
}

// The extraction agent gets its prompt on standard input and answers on
// standard output, through the shell.
func TestRunTreeConnectsStandardInputAndOutput(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), patience)
	defer cancel()
	c, err := ShellCommand(ctx, quote(self(t)))
	if err != nil {
		t.Fatal(err)
	}
	c.Env = helperEnviron("cat", "")
	c.Stdin = strings.NewReader("first line\nsecond line\n")
	var output bytes.Buffer
	c.Stdout = &output
	c.Stderr = os.Stderr
	if err := RunTree(c); err != nil {
		t.Fatal(err)
	}
	if got := output.String(); got != "first line\nsecond line\n" {
		t.Fatalf("output %q", got)
	}
}

func TestRunTreeReportsACommandThatCannotStart(t *testing.T) {
	c := exec.CommandContext(context.Background(), filepath.Join(t.TempDir(), "absent"))
	if err := RunTree(c); err == nil {
		t.Fatal("a missing program reported success")
	}
}

// A process started by the command inherits its standard output. If ending
// the command left that process running, Wait would block on the inherited
// pipe until WaitDelay; ending the whole tree returns at once.
func TestRunTreeEndsEveryProcessOfTheCommandOnCancel(t *testing.T) {
	ready := filepath.Join(t.TempDir(), "ready")
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	c, err := ShellCommand(ctx, quote(self(t)))
	if err != nil {
		t.Fatal(err)
	}
	c.Env = helperEnviron("tree", ready)
	var output bytes.Buffer
	c.Stdout = &output
	c.Stderr = os.Stderr
	c.WaitDelay = 2 * patience
	done := make(chan error, 1)
	go func() { done <- RunTree(c) }()
	for deadline := time.Now().Add(patience); ; {
		if data, err := os.ReadFile(ready); err == nil && len(data) > 0 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("the command did not start its child process")
		}
		select {
		case err := <-done:
			t.Fatalf("the command ended before it was cancelled: %v", err)
		case <-time.After(5 * time.Millisecond):
		}
	}
	cancel()
	select {
	case err := <-done:
		if err == nil {
			t.Fatal("a cancelled command reported success")
		}
		if errors.Is(err, exec.ErrWaitDelay) {
			t.Fatalf("a process of the command outlived it: %v", err)
		}
	case <-time.After(patience):
		t.Fatal("a process of the command outlived it and kept its output open")
	}
}

func TestDetachedProcessIsAliveUntilItExits(t *testing.T) {
	report := filepath.Join(t.TempDir(), "report")
	c := helperCommand(t, "detached", report)
	Detach(c)
	if err := c.Start(); err != nil {
		t.Fatal(err)
	}
	ended := false
	defer func() {
		if !ended {
			_ = c.Process.Kill()
			_ = c.Wait()
		}
	}()
	if got := waitForFile(t, report); got != "true" {
		t.Fatalf("the process reports detached=%s", got)
	}
	if !Alive(c.Process) {
		t.Fatal("a running process is reported as gone")
	}
	if err := c.Process.Kill(); err != nil {
		t.Fatal(err)
	}
	_ = c.Wait()
	ended = true
	if Alive(c.Process) {
		t.Fatal("an ended process is reported as alive")
	}
}
