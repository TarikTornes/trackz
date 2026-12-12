package cli

import (
	"fmt"
	"strconv"
	"syscall"

	"github.com/spf13/cobra"

	"github.com/TarikTornes/trackz/internal/jobs"
	"github.com/TarikTornes/trackz/internal/runner"
)

func newWatchCmd() *cobra.Command {
	var channel, name string
	var detached bool
	cmd := &cobra.Command{
		Use:   "watch <pid>",
		Short: "Notify when an already running process exits",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			pid, err := strconv.Atoi(args[0])
			if err != nil || pid <= 0 {
				return fmt.Errorf("invalid pid %q", args[0])
			}
			if err := syscall.Kill(pid, 0); err == syscall.ESRCH {
				return fmt.Errorf("no process with pid %d", pid)
			}
			t, err := resolve(channel)
			if err != nil {
				return err
			}
			if name == "" {
				name = runner.Shorten(runner.ProcessCommand(pid), 40)
			}
			if name == "" {
				name = "pid " + args[0]
			}
			j, err := newJob(jobs.Job{Channel: t.channel, Name: name, WatchPID: pid})
			if err != nil {
				return err
			}
			if detached {
				return exitErr(detach(j))
			}
			return exitErr(runner.Watch(cmd.Context(), runner.Options{Job: j, Notify: t.send}))
		},
	}
	cmd.Flags().StringVarP(&channel, "channel", "c", "", "channel to notify (default: the default channel)")
	cmd.Flags().StringVarP(&name, "name", "n", "", "display name (default: the process's command)")
	cmd.Flags().BoolVarP(&detached, "detach", "d", false, "watch in the background")
	return cmd
}
