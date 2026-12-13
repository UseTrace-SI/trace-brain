package cli

import (
	"context"
	"crypto/rand"
	"crypto/subtle"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"github.com/UseTrace-SI/trace-brain/internal/platform"
	"github.com/spf13/cobra"
)

type watcherIdentity struct {
	PID   int    `json:"pid"`
	Token string `json:"token"`
}

func watchCmd() *cobra.Command {
	var interval int
	var agentCmd, traceDB string
	var daemon bool
	cmd := &cobra.Command{Use: "watch", Short: "Periodically extract new or changed memories", RunE: func(cmd *cobra.Command, args []string) error {
		if err := os.MkdirAll(filepath.Dir(dbPath), 0700); err != nil {
			return err
		}
		if interval < 1 {
			interval = 60
		}
		if daemon {
			exe, err := os.Executable()
			if err != nil {
				return err
			}
			log, err := os.OpenFile(dbPath+".watch.log", os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0600)
			if err != nil {
				return err
			}
			defer log.Close()
			child := exec.Command(exe, "watch", "--interval", fmt.Sprint(interval), "--agent", agentCmd, "--trace-db", traceDB, "--db", dbPath)
			child.Stdout, child.Stderr = log, log
			platform.Detach(child)
			if err := child.Start(); err != nil {
				return err
			}
			pid := child.Process.Pid
			if err := waitForWatcherReady(dbPath+".watch.pid", child, 5*time.Second); err != nil {
				return fmt.Errorf("%w; inspect %s.watch.log", err, dbPath)
			}
			_, err = fmt.Fprintf(cmd.OutOrStdout(), "watcher started (pid %d)\n", pid)
			return err
		}
		ctx, stop := signal.NotifyContext(cmd.Context(), os.Interrupt, syscall.SIGTERM)
		defer stop()
		return runWatcher(ctx, dbPath, time.Duration(interval)*time.Second, func(ctx context.Context) error {
			return importTrace(ctx, cmd.OutOrStdout(), traceDB, agentCmd, true)
		})
	}}
	cmd.Flags().IntVar(&interval, "interval", 60, "seconds between runs")
	cmd.Flags().StringVar(&agentCmd, "agent", "", "agent command")
	cmd.Flags().StringVar(&traceDB, "trace-db", ".trace/trace.db", "path to Trace database")
	cmd.Flags().BoolVar(&daemon, "daemon", false, "run in background")
	return cmd
}

func runWatcher(parent context.Context, path string, interval time.Duration, extract func(context.Context) error) error {
	if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
		return err
	}
	lock, err := os.OpenFile(path+".watch.lock", os.O_CREATE|os.O_RDWR, 0600)
	if err != nil {
		return err
	}
	defer lock.Close()
	if err := platform.TryLock(lock); err != nil {
		return fmt.Errorf("watcher already running: %w", err)
	}
	defer platform.Unlock(lock)
	for _, suffix := range []string{".watch.stop", ".watch.ack"} {
		if err := os.Remove(path + suffix); err != nil && !os.IsNotExist(err) {
			return err
		}
	}
	var token [32]byte
	if _, err := rand.Read(token[:]); err != nil {
		return err
	}
	identity := watcherIdentity{PID: os.Getpid(), Token: hex.EncodeToString(token[:])}
	b, err := json.Marshal(identity)
	if err != nil {
		return err
	}
	pidPath := path + ".watch.pid"
	f, err := os.CreateTemp(filepath.Dir(path), ".watch-pid-*")
	if err != nil {
		return err
	}
	defer os.Remove(f.Name())
	if _, err := f.Write(b); err != nil {
		f.Close()
		return err
	}
	if err := f.Close(); err != nil {
		return err
	}
	if err := platform.Rename(f.Name(), pidPath); err != nil {
		return err
	}
	defer os.Remove(pidPath)
	ctx, cancel := context.WithCancel(parent)
	defer cancel()
	done := make(chan struct{})
	go func() {
		defer close(done)
		poll := time.NewTicker(20 * time.Millisecond)
		defer poll.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-poll.C:
			}
			data, err := os.ReadFile(path + ".watch.stop")
			if err == nil && subtle.ConstantTimeCompare([]byte(strings.TrimSpace(string(data))), []byte(identity.Token)) == 1 {
				// Acknowledge only a request for this instance, never a stale PID.
				if os.WriteFile(path+".watch.ack", []byte(identity.Token), 0600) == nil {
					cancel()
					return
				}
			}
		}
	}()
	defer func() { cancel(); <-done; _ = os.Remove(path + ".watch.stop") }()
	failures := 0
	for {
		wait := interval
		if err := extract(ctx); err != nil && ctx.Err() == nil {
			failures++
			fmt.Fprintf(os.Stderr, "trace-brain: watch extraction failed (retrying): %v\n", err)
			shift := min(failures-1, 5)
			backoff := min(time.Second<<shift, 30*time.Second)
			if backoff < wait {
				wait = backoff
			}
		} else {
			failures = 0
		}
		if ctx.Err() != nil {
			return nil
		}
		timer := time.NewTimer(wait)
		select {
		case <-ctx.Done():
			timer.Stop()
			return nil
		case <-timer.C:
		}
	}
}

// waitForWatcherReady waits for child to publish its PID identity file while
// reaping the child via Wait() in a goroutine so an early crash is detected
// immediately rather than hanging on a zombie process.
func waitForWatcherReady(pidPath string, child *exec.Cmd, timeout time.Duration) error {
	pid := child.Process.Pid
	exited := make(chan error, 1)
	go func() { exited <- child.Wait() }()
	deadline := time.NewTimer(timeout)
	defer deadline.Stop()
	poll := time.NewTicker(20 * time.Millisecond)
	defer poll.Stop()
	checkPID := func() bool {
		b, err := os.ReadFile(pidPath)
		var identity watcherIdentity
		return err == nil && json.Unmarshal(b, &identity) == nil && identity.PID == pid
	}
	for {
		select {
		case err := <-exited:
			if err != nil {
				return fmt.Errorf("watcher exited early: %w", err)
			}
			return fmt.Errorf("watcher exited early")
		default:
		}
		if checkPID() {
			select {
			case err := <-exited:
				if err != nil {
					return fmt.Errorf("watcher exited early: %w", err)
				}
				return fmt.Errorf("watcher exited early")
			default:
				return nil
			}
		}
		select {
		case err := <-exited:
			if err != nil {
				return fmt.Errorf("watcher exited early: %w", err)
			}
			return fmt.Errorf("watcher exited early")
		case <-deadline.C:
			return fmt.Errorf("watcher did not become ready")
		case <-poll.C:
		}
	}
}

func stopWatcher(path string) error {
	b, err := os.ReadFile(path + ".watch.pid")
	if err != nil {
		return fmt.Errorf("reading watcher identity: %w", err)
	}
	var identity watcherIdentity
	if json.Unmarshal(b, &identity) != nil || identity.PID <= 0 || len(identity.Token) != 64 {
		return fmt.Errorf("invalid or legacy watcher identity; no process was signaled")
	}
	f, err := os.CreateTemp(filepath.Dir(path), ".watch-stop-*")
	if err != nil {
		return err
	}
	defer os.Remove(f.Name())
	if _, err := f.WriteString(identity.Token); err != nil {
		f.Close()
		return err
	}
	if err := f.Close(); err != nil {
		return err
	}
	if err := platform.Rename(f.Name(), path+".watch.stop"); err != nil {
		return err
	}
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		data, err := os.ReadFile(path + ".watch.ack")
		if err == nil && subtle.ConstantTimeCompare(data, []byte(identity.Token)) == 1 {
			return nil
		}
		time.Sleep(10 * time.Millisecond)
	}
	return fmt.Errorf("watcher did not authenticate the stop request; no process was signaled")
}

func stopCmd() *cobra.Command {
	return &cobra.Command{Use: "stop", Short: "Gracefully stop the authenticated local watcher", RunE: func(cmd *cobra.Command, args []string) error {
		if err := stopWatcher(dbPath); err != nil {
			return err
		}
		_, err := fmt.Fprintln(cmd.OutOrStdout(), "watcher stopping")
		return err
	}}
}
