// Package runner executes a job: it waits for a queue slot, runs the command, and reports to Telegram.
package runner

import (
	"context"
	"errors"
	"fmt"
	"html"
	"io"
	"io/fs"
	"os"
	"os/exec"
	"os/signal"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/creack/pty"
	"golang.org/x/sys/unix"
	"golang.org/x/term"

	"github.com/TarikTornes/trackz/internal/jobs"
)

// Notify sends an HTML message to the job's channel.
type Notify func(ctx context.Context, html string) error

type Options struct {
	Job         *jobs.Job
	MaxParallel int
	Notify      Notify
	Detached    bool // no terminal: output only goes to the log file
}

// How long trackz waits at exit for notifications to be delivered. A detached job has no one
// waiting for it, so it can afford to retry for longer.
const (
	notifyWait         = 10 * time.Second
	notifyWaitDetached = 2 * time.Minute
)

// Run waits for the job's turn, runs it and reports the result. It returns trackz's exit code.
func Run(ctx context.Context, o Options) int {
	j := o.Job
	defer j.Close()
	last := ""
	err := j.Acquire(ctx, o.MaxParallel, func(pos int, ahead string) {
		msg := fmt.Sprintf("⏳ queued (position %d)", pos)
		if ahead != "" {
			msg += " behind " + ahead
		}
		if msg != last {
			fmt.Fprintln(os.Stderr, msg+"…")
			last = msg
		}
	})
	if err != nil {
		if ctx.Err() != nil {
			_ = j.Finish(jobs.Cancelled, nil) // cancelled while queued: nothing to report
			return 130
		}
		warn("%v", err)
		_ = j.Finish(jobs.Failed, nil)
		return 1
	}

	n := startNotifier(o)
	defer n.close()
	tail := &tailBuffer{}
	ps, interrupted, err := execute(j, o.Detached, tail, func() { n.post(startMessage(j, j.Started.Sub(j.Enqueued))) })
	if err != nil { // the command could not be started
		code := 127 // shell conventions: not found 127, not executable 126
		if errors.Is(err, fs.ErrPermission) {
			code = 126
		}
		_ = j.Finish(jobs.Failed, &code)
		warn("%v", err)
		n.post(fmt.Sprintf("❌ %s could not start: %s", title(j), html.EscapeString(err.Error())))
		return code
	}

	code, sig := exitStatus(ps)
	state := jobs.Failed
	switch {
	case interrupted || sig == syscall.SIGINT || sig == syscall.SIGTERM:
		state = jobs.Cancelled
	case code == 0:
		state = jobs.Done
	}
	if err := j.Finish(state, &code); err != nil {
		warn("%v", err)
	}
	n.post(endMessage(j, code, tail.lines(tailLines)))
	return code
}

// execute runs the command until it exits and calls started once it runs. Termination signals are
// forwarded to it; a second one kills it, so a job can take its time to shut down cleanly (e.g.
// save a checkpoint). interrupted reports whether trackz itself was asked to stop.
func execute(j *jobs.Job, detached bool, tail io.Writer, started func()) (ps *os.ProcessState, interrupted bool, err error) {
	argv := j.Argv
	if j.Shell {
		argv = []string{"/bin/sh", "-c", argv[0]}
	}
	cmd := exec.Command(argv[0], argv[1:]...)
	cmd.Dir = j.Dir
	log, err := os.OpenFile(jobs.LogPath(j.ID), os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600)
	if err != nil {
		return nil, false, err
	}
	defer log.Close()

	// Signals must be caught before the child starts, or an early Ctrl-C would kill only trackz.
	sigs := make(chan os.Signal, 1)
	signal.Notify(sigs, syscall.SIGINT, syscall.SIGTERM, syscall.SIGHUP)
	defer signal.Stop(sigs)

	// The terminal is only ours if trackz is in its foreground group; as a background job (`&`)
	// touching it would get trackz stopped by the kernel (SIGTTIN/SIGTTOU).
	foreground := !detached && term.IsTerminal(int(os.Stdin.Fd())) && isForeground(os.Stdin)
	usePTY := foreground && term.IsTerminal(int(os.Stdout.Fd()))
	// With the terminal on stdin but no pty, the child stays in trackz's process group, so it can
	// read the terminal and gets Ctrl-C from it directly. Otherwise it gets its own session.
	sharedGroup := foreground && !usePTY
	var output chan struct{}
	if usePTY {
		var restore func()
		output, restore, err = startPTY(cmd, io.MultiWriter(os.Stdout, log, tail))
		if err == nil {
			defer restore()
		}
	} else {
		cmd.Stdout, cmd.Stderr = io.MultiWriter(log, tail), io.MultiWriter(log, tail)
		if !detached {
			cmd.Stdout, cmd.Stderr = io.MultiWriter(os.Stdout, log, tail), io.MultiWriter(os.Stderr, log, tail)
		}
		if sharedGroup || !term.IsTerminal(int(os.Stdin.Fd())) {
			cmd.Stdin = os.Stdin // a terminal on stdin while in the background would stop the child
		}
		// Its own session also detaches it from the terminal, so /dev/tty prompts fail instead of hanging.
		cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: !sharedGroup}
		cmd.WaitDelay = time.Second // don't hang on background processes that keep the pipes open
		err = cmd.Start()
	}
	if err != nil {
		return nil, false, err
	}
	started()

	target := -cmd.Process.Pid // the child's process group: it is a session leader
	if sharedGroup {
		// Only the child itself: its group is trackz's. Ctrl-C from the terminal still reaches
		// the whole group, so this matters only for `trackz cancel`.
		target = cmd.Process.Pid
	}
	waited := make(chan struct{})
	go func() { _ = cmd.Wait(); close(waited) }()
	for {
		select {
		case s := <-sigs:
			switch {
			case interrupted:
				fmt.Fprint(os.Stderr, "\r\ntrackz: killing the job\r\n") // \r: the terminal may be in raw mode
				_ = syscall.Kill(target, syscall.SIGKILL)
			case sharedGroup && s == syscall.SIGINT: // the terminal already delivered it
			default:
				_ = syscall.Kill(target, s.(syscall.Signal))
			}
			interrupted = true
		case <-waited:
			if output != nil {
				select { // a grandchild may keep the pty open; don't wait for it forever
				case <-output:
				case <-time.After(time.Second):
				}
			}
			return cmd.ProcessState, interrupted, nil
		}
	}
}

// startPTY runs cmd in a pseudo-terminal, so it behaves as in a normal terminal (colors, progress
// bars, Ctrl-C), while its output is also captured. The returned channel closes when the output
// ends; restore puts the terminal back into normal mode.
func startPTY(cmd *exec.Cmd, out io.Writer) (done chan struct{}, restore func(), err error) {
	state, err := term.MakeRaw(int(os.Stdin.Fd()))
	if err != nil {
		return nil, nil, err
	}
	ptmx, err := pty.Start(cmd)
	if err != nil {
		_ = term.Restore(int(os.Stdin.Fd()), state)
		return nil, nil, err
	}
	_ = pty.InheritSize(os.Stdin, ptmx)
	winch := make(chan os.Signal, 1)
	signal.Notify(winch, syscall.SIGWINCH)
	go func() {
		for range winch {
			_ = pty.InheritSize(os.Stdin, ptmx)
		}
	}()
	go func() { _, _ = io.Copy(ptmx, os.Stdin) }() // keystrokes, incl. Ctrl-C, go to the child
	done = make(chan struct{})
	go func() {
		_, _ = io.Copy(out, ptmx) // ends with EIO once the child has exited
		close(done)
	}()
	restore = func() {
		signal.Stop(winch)
		close(winch)
		_ = term.Restore(int(os.Stdin.Fd()), state)
		ptmx.Close()
	}
	return done, restore, nil
}

// Watch reports when an already running process (not a child of trackz) exits.
func Watch(ctx context.Context, o Options) int {
	j := o.Job
	defer j.Close()
	if err := j.Begin(); err != nil {
		warn("%v", err)
	}
	n := startNotifier(o)
	defer n.close()
	started := processStart(j.WatchPID)
	n.post(fmt.Sprintf("👀 watching %s (pid %d) on <i>%s</i>", title(j), j.WatchPID, html.EscapeString(hostname())))
	for alive(j.WatchPID) {
		select {
		case <-ctx.Done():
			_ = j.Finish(jobs.Cancelled, nil)
			return 130
		case <-time.After(2 * time.Second):
		}
	}
	_ = j.Finish(jobs.Done, nil)
	n.post(fmt.Sprintf("✅ %s finished after %s (exit code unknown, not started by trackz)",
		title(j), FormatDuration(time.Since(started))))
	return 0
}

func isForeground(f *os.File) bool {
	pgrp, err := unix.IoctlGetInt(int(f.Fd()), unix.TIOCGPGRP)
	return err == nil && pgrp == unix.Getpgrp()
}

func alive(pid int) bool {
	err := unix.Kill(pid, 0)
	return err == nil || errors.Is(err, unix.EPERM)
}

// processStart derives when pid started from ps's elapsed time ([[dd-]hh:]mm:ss), or now if unknown.
func processStart(pid int) time.Time {
	out, err := exec.Command("ps", "-o", "etime=", "-p", strconv.Itoa(pid)).Output()
	if err != nil {
		return time.Now()
	}
	var secs int
	days, rest, ok := strings.Cut(strings.TrimSpace(string(out)), "-")
	if !ok {
		days, rest = "0", days
	}
	d, _ := strconv.Atoi(days)
	for _, p := range strings.Split(rest, ":") {
		v, _ := strconv.Atoi(p)
		secs = secs*60 + v
	}
	return time.Now().Add(-time.Duration(d*86400+secs) * time.Second)
}

// ProcessCommand returns the command line of pid, or "" if it can't be read.
func ProcessCommand(pid int) string {
	out, _ := exec.Command("ps", "-o", "command=", "-p", strconv.Itoa(pid)).Output()
	return strings.TrimSpace(string(out))
}

func exitStatus(ps *os.ProcessState) (int, syscall.Signal) {
	if ws, ok := ps.Sys().(syscall.WaitStatus); ok && ws.Signaled() {
		return 128 + int(ws.Signal()), ws.Signal()
	}
	return ps.ExitCode(), 0
}

func warn(format string, args ...any) {
	fmt.Fprintf(os.Stderr, "trackz: "+format+"\n", args...)
}

// notifier delivers messages in order in the background, so a slow or unreachable Telegram never
// delays the job. close waits a bounded time for pending messages; Ctrl-C skips the wait.
type notifier struct {
	msgs chan string
	done chan struct{}
	wait time.Duration
}

func startNotifier(o Options) *notifier {
	n := &notifier{msgs: make(chan string, 4), done: make(chan struct{}), wait: notifyWait}
	if o.Detached {
		n.wait = notifyWaitDetached
	}
	go func() {
		defer close(n.done)
		for m := range n.msgs {
			ctx, cancel := context.WithTimeout(context.Background(), 45*time.Second)
			if err := o.Notify(ctx, m); err != nil {
				warn("notification failed: %v", err)
			}
			cancel()
		}
	}()
	return n
}

func (n *notifier) post(msg string) { n.msgs <- msg }

func (n *notifier) close() {
	close(n.msgs)
	sig := make(chan os.Signal, 1)
	signal.Notify(sig, syscall.SIGINT, syscall.SIGTERM)
	defer signal.Stop(sig)
	select {
	case <-n.done:
	case <-time.After(n.wait):
		warn("Telegram is not reachable, notification not sent")
	case <-sig:
	}
}
