//go:build windows

package platform

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"sync"
	"syscall"
	"unsafe"

	"golang.org/x/sys/windows"
)

// ShellCommand returns the command that runs line through the system shell,
// which is cmd.exe /d /s /c on Windows. The command is ended when ctx ends.
// It fails when the command interpreter cannot be located.
func ShellCommand(ctx context.Context, line string) (*exec.Cmd, error) {
	shell, err := commandInterpreter()
	if err != nil {
		return nil, err
	}
	c := exec.CommandContext(ctx, shell)
	// cmd.exe does not parse its command line the way Go quotes arguments, so
	// the command line is given whole. With /s, cmd.exe removes the outer
	// pair of quotes and runs what is between them unchanged; /d skips the
	// AutoRun commands configured in the registry.
	c.SysProcAttr = &syscall.SysProcAttr{CmdLine: syscall.EscapeArg(shell) + ` /d /s /c "` + line + `"`}
	return c, nil
}

// commandInterpreter returns the absolute path of cmd.exe.
func commandInterpreter() (string, error) {
	if shell := os.Getenv("ComSpec"); filepath.IsAbs(shell) {
		return shell, nil
	}
	if root := os.Getenv("SystemRoot"); filepath.IsAbs(root) {
		return filepath.Join(root, "System32", "cmd.exe"), nil
	}
	return "", errors.New("the Windows command interpreter was not found: neither %ComSpec% nor %SystemRoot% names an absolute path")
}

// RunTree starts c, which must have been made with exec.CommandContext, and
// waits for it like c.Run. It sets c.SysProcAttr.CreationFlags and c.Cancel
// so that the end of the command's context ends the command together with
// every process it started.
//
// The command runs in a job object of its own. It is created suspended and
// resumed only once it is in the job, so no process it starts can be outside
// the job; ending the job ends them all. It also gets a process group and a
// console of its own without a window, so it neither receives Ctrl+C typed at
// the caller's console nor opens a console window when the caller has none.
func RunTree(c *exec.Cmd) error {
	job, err := windows.CreateJobObject(nil, nil)
	if err != nil {
		return fmt.Errorf("creating a job object: %w", err)
	}
	// Wait has returned whenever this runs, and os/exec calls Cancel only
	// before Wait returns, so Cancel never sees a closed handle.
	defer windows.CloseHandle(job)

	var mu sync.Mutex // guards canceled and the adoption below
	canceled := false
	c.Cancel = func() error {
		mu.Lock()
		defer mu.Unlock()
		canceled = true
		return windows.TerminateJobObject(job, 1)
	}
	if c.SysProcAttr == nil {
		c.SysProcAttr = &syscall.SysProcAttr{}
	}
	c.SysProcAttr.CreationFlags |= windows.CREATE_SUSPENDED | windows.CREATE_NEW_PROCESS_GROUP | windows.CREATE_NO_WINDOW
	if err := c.Start(); err != nil {
		return err
	}
	mu.Lock()
	err = assignToJob(job, c.Process.Pid)
	if err == nil {
		if canceled {
			// The context ended while the process was not yet in the job,
			// so the cancellation above ended nothing.
			err = windows.TerminateJobObject(job, 1)
		} else {
			err = resumeProcess(c.Process.Pid)
		}
	}
	mu.Unlock()
	if err != nil {
		// Never leave the process suspended, or running outside the job.
		_ = c.Process.Kill()
		_ = c.Wait()
		return err
	}
	return c.Wait()
}

// assignToJob puts the process with the given ID, a child this process still
// holds a handle to, into job.
func assignToJob(job windows.Handle, pid int) error {
	process, err := windows.OpenProcess(windows.PROCESS_SET_QUOTA|windows.PROCESS_TERMINATE, false, uint32(pid))
	if err != nil {
		return fmt.Errorf("opening the started process: %w", err)
	}
	defer windows.CloseHandle(process)
	if err := windows.AssignProcessToJobObject(job, process); err != nil {
		return fmt.Errorf("assigning the started process to its job object: %w", err)
	}
	return nil
}

// resumeProcess resumes the threads of a process that was created suspended.
// os/exec does not keep the handle of its first thread, so the thread is
// found in a snapshot of the system's threads.
func resumeProcess(pid int) error {
	snapshot, err := windows.CreateToolhelp32Snapshot(windows.TH32CS_SNAPTHREAD, 0)
	if err != nil {
		return fmt.Errorf("listing threads: %w", err)
	}
	defer windows.CloseHandle(snapshot)
	entry := windows.ThreadEntry32{Size: uint32(unsafe.Sizeof(windows.ThreadEntry32{}))}
	resumed := 0
	next := windows.Thread32First(snapshot, &entry)
	for ; next == nil; next = windows.Thread32Next(snapshot, &entry) {
		if entry.OwnerProcessID != uint32(pid) {
			continue
		}
		thread, err := windows.OpenThread(windows.THREAD_SUSPEND_RESUME, false, entry.ThreadID)
		if err != nil {
			return fmt.Errorf("opening the suspended thread: %w", err)
		}
		_, err = windows.ResumeThread(thread)
		windows.CloseHandle(thread)
		if err != nil {
			return fmt.Errorf("resuming the started process: %w", err)
		}
		resumed++
	}
	if next != windows.ERROR_NO_MORE_FILES {
		return fmt.Errorf("listing threads: %w", next)
	}
	if resumed == 0 {
		return errors.New("resuming the started process: it has no thread")
	}
	return nil
}

// Detach prepares c, before it is started, to keep running in the background
// after the process that starts it has exited: on Windows it gets no console,
// so closing the caller's console does not end it, and a process group of its
// own, so Ctrl+C typed there is not delivered to it.
func Detach(c *exec.Cmd) {
	c.SysProcAttr = &syscall.SysProcAttr{CreationFlags: windows.DETACHED_PROCESS | windows.CREATE_NEW_PROCESS_GROUP}
}

// Alive reports whether p, a child process started by this process, still
// exists. The caller must still hold p, which keeps its ID from being reused.
func Alive(p *os.Process) bool {
	process, err := windows.OpenProcess(windows.SYNCHRONIZE, false, uint32(p.Pid))
	if err != nil {
		return false
	}
	defer windows.CloseHandle(process)
	event, err := windows.WaitForSingleObject(process, 0)
	return err == nil && event == uint32(windows.WAIT_TIMEOUT)
}
