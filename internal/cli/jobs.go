package cli

import (
	"fmt"
	"io"
	"os"
	"syscall"
	"text/tabwriter"
	"time"

	"github.com/spf13/cobra"

	"github.com/TarikTornes/trackz/internal/jobs"
	"github.com/TarikTornes/trackz/internal/runner"
)

const recentJobs = 10

func newQueueCmd() *cobra.Command {
	var channel string
	var clean bool
	cmd := &cobra.Command{
		Use:   "queue",
		Short: "Show running, queued and recent jobs",
		Args:  cobra.NoArgs,
		RunE: func(*cobra.Command, []string) error {
			maxAge := keepJobs
			if clean {
				maxAge = 0
			}
			if err := jobs.Prune(maxAge); err != nil {
				return err
			}
			all, err := jobs.List()
			if err != nil {
				return err
			}
			var active, finished []*jobs.Job
			for _, j := range all {
				if channel != "" && j.Channel != channel {
					continue
				}
				if j.State.Final() {
					finished = append(finished, j)
				} else {
					active = append(active, j)
				}
			}
			shown := append(finished[max(0, len(finished)-recentJobs):], active...)
			if len(shown) == 0 {
				fmt.Println("no jobs")
				return nil
			}
			w := tabwriter.NewWriter(os.Stdout, 0, 0, 2, ' ', 0)
			fmt.Fprintln(w, "ID\tCHANNEL\tNAME\tSTATE\tTIME")
			for _, j := range shown {
				fmt.Fprintf(w, "%s\t%s\t%s\t%s\t%s\n", j.ID, j.Channel, runner.Shorten(j.Name, 40), describe(j), elapsed(j))
			}
			return w.Flush()
		},
	}
	cmd.Flags().StringVarP(&channel, "channel", "c", "", "only show this channel")
	cmd.Flags().BoolVar(&clean, "clean", false, "delete all finished jobs and their logs")
	return cmd
}

func describe(j *jobs.Job) string {
	switch {
	case j.WatchPID != 0 && j.State == jobs.Running:
		return fmt.Sprintf("watching pid %d", j.WatchPID)
	case j.State == jobs.Failed && j.ExitCode != nil:
		return fmt.Sprintf("failed (exit %d)", *j.ExitCode)
	}
	return string(j.State)
}

// elapsed is the waiting time of queued jobs, the run time of running jobs and the duration of
// finished ones.
func elapsed(j *jobs.Job) string {
	switch {
	case j.State == jobs.Queued:
		return runner.FormatDuration(time.Since(j.Enqueued))
	case j.Started.IsZero():
		return "-"
	case j.Finished.IsZero():
		return runner.FormatDuration(time.Since(j.Started))
	}
	return runner.FormatDuration(j.Finished.Sub(j.Started))
}

func newLogsCmd() *cobra.Command {
	var follow bool
	cmd := &cobra.Command{
		Use:   "logs <id>",
		Short: "Print a job's output",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			j, err := jobs.Load(args[0])
			if err != nil {
				return err
			}
			var f *os.File
			for {
				if f == nil { // the log appears when the job starts
					f, err = os.Open(jobs.LogPath(j.ID))
					if err != nil && !os.IsNotExist(err) {
						return err
					}
					if f != nil {
						defer f.Close()
					}
				}
				if f != nil {
					if _, err := io.Copy(os.Stdout, f); err != nil {
						return err
					}
				}
				// j was loaded before this copy, so a finished job's output is complete here.
				if !follow || j.State.Final() {
					return nil
				}
				select {
				case <-cmd.Context().Done():
					return nil
				case <-time.After(300 * time.Millisecond):
				}
				if j, err = jobs.Load(j.ID); err != nil {
					return err
				}
			}
		},
	}
	cmd.Flags().BoolVarP(&follow, "follow", "f", false, "keep printing new output until the job ends")
	return cmd
}

func newCancelCmd() *cobra.Command {
	return &cobra.Command{
		Use:   "cancel <id>",
		Short: "Cancel a running or queued job",
		Args:  cobra.ExactArgs(1),
		RunE: func(_ *cobra.Command, args []string) error {
			j, err := jobs.Load(args[0])
			if err != nil {
				return err
			}
			if j.State.Final() {
				return fmt.Errorf("job %s is already %s", j.ID, j.State)
			}
			// The supervising trackz process stops the command and reports the cancellation.
			if err := syscall.Kill(j.PID, syscall.SIGTERM); err != nil {
				return fmt.Errorf("cancel job %s: %w", j.ID, err)
			}
			fmt.Printf("✓ asked job %s (%s) to stop; run cancel again to kill it right away\n", j.ID, j.Name)
			return nil
		},
	}
}
