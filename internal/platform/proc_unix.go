//go:build unix

package platform

import (
	"context"
	"os"
	"os/exec"
	"syscall"
)

// ShellCommand returns the command that runs line through the system shell,
// which is sh -c on Unix. The command is ended when ctx ends.
func ShellCommand(ctx context.Context, line string) (*exec.Cmd, error) {
	return exec.CommandContext(ctx, "sh", "-c", line), nil
}

// RunTree starts c, which must have been made with exec.CommandContext, and
// waits for it like c.Run. It sets c.SysProcAttr and c.Cancel so that the end
// of the command's context ends the command together with every process it
// started.
func RunTree(c *exec.Cmd) error {
	// Cancel the entire command group, including an agent launched by
	// the shell. Killing only the shell can leave its children holding
	// stdout open and prevent watcher shutdown indefinitely.
	c.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	c.Cancel = func() error {
		err := syscall.Kill(-c.Process.Pid, syscall.SIGKILL)
		if err == syscall.ESRCH {
			return os.ErrProcessDone
		}
		return err
	}
	return c.Run()
}

// Detach prepares c, before it is started, to keep running in the background
// after the process that starts it has exited: on Unix it gets a session of
// its own, without a controlling terminal.
func Detach(c *exec.Cmd) {
	c.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
}

// Alive reports whether p, a child process started by this process, still
// exists.
func Alive(p *os.Process) bool {
	return p.Signal(syscall.Signal(0)) == nil
}
