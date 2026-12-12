package cli

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"strings"
	"syscall"
	"time"

	"github.com/spf13/cobra"

	"github.com/TarikTornes/trackz/internal/jobs"
	"github.com/TarikTornes/trackz/internal/runner"
)

const keepJobs = 30 * 24 * time.Hour

// runCommand handles `trackz [flags] <command...>` and returns the exit code.
func runCommand(ctx context.Context, root *cobra.Command, args []string) int {
	o, err := parseRun(args)
	if err != nil {
		return fail(err)
	}
	if o.help {
		_ = root.Help()
		return 0
	}
	t, err := resolve(o.channel)
	if err != nil {
		return fail(err)
	}
	if o.name == "" {
		o.name = runner.Shorten(strings.Join(o.argv, " "), 40)
	}
	dir, err := os.Getwd()
	if err != nil {
		return fail(err)
	}
	j, err := newJob(jobs.Job{Channel: t.channel, Name: o.name, Argv: o.argv, Shell: o.shell, Dir: dir})
	if err != nil {
		return fail(err)
	}
	if o.detach {
		return detach(j)
	}
	return runner.Run(ctx, runner.Options{Job: j, MaxParallel: t.maxParallel, Notify: t.send})
}

// newJob prunes old jobs (a cheap, natural moment to do it) and registers a new one.
func newJob(j jobs.Job) (*jobs.Job, error) {
	if err := jobs.Prune(keepJobs); err != nil {
		fmt.Fprintln(os.Stderr, "trackz: pruning old jobs:", err)
	}
	return jobs.New(j)
}

// detach hands the job to a background `trackz __run` process, which inherits the job's lock (so
// the job never looks dead in between) and survives the terminal being closed.
func detach(j *jobs.Job) int {
	defer j.Close()
	exe, err := os.Executable()
	if err != nil {
		return fail(err)
	}
	log, err := os.OpenFile(jobs.LogPath(j.ID), os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600)
	if err != nil {
		return fail(err)
	}
	defer log.Close()
	cmd := exec.Command(exe, "__run", j.ID)
	cmd.Stdout, cmd.Stderr = log, log
	cmd.ExtraFiles = []*os.File{j.LockFile()} // fd 3 in the child
	cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
	if err := cmd.Start(); err != nil {
		_ = j.Finish(jobs.Failed, nil)
		return fail(err)
	}
	_ = cmd.Process.Release()
	fmt.Printf("job %s started in the background (channel %s) · follow it: trackz logs %s -f\n", j.ID, j.Channel, j.ID)
	return 0
}

// newRunJobCmd is the hidden entry point of detached jobs.
func newRunJobCmd() *cobra.Command {
	return &cobra.Command{
		Use:    "__run <id>",
		Hidden: true,
		Args:   cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			j, err := jobs.Adopt(args[0], os.NewFile(3, "job-lock"))
			if err != nil {
				return err
			}
			t, err := resolve(j.Channel)
			if err != nil {
				_ = j.Finish(jobs.Failed, nil)
				return err
			}
			o := runner.Options{Job: j, MaxParallel: t.maxParallel, Notify: t.send, Detached: true}
			if j.WatchPID != 0 {
				runner.Watch(cmd.Context(), o)
			} else {
				runner.Run(cmd.Context(), o)
			}
			return nil
		},
	}
}

func fail(err error) int {
	fmt.Fprintln(os.Stderr, "trackz:", err)
	return 1
}
