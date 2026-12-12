package cli

import (
	"fmt"
	"maps"
	"os"
	"slices"
	"text/tabwriter"

	"github.com/spf13/cobra"

	"github.com/TarikTornes/trackz/internal/config"
	"github.com/TarikTornes/trackz/internal/jobs"
	"github.com/TarikTornes/trackz/internal/setup"
	"github.com/TarikTornes/trackz/internal/telegram"
)

func newChannelsCmd() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "channels",
		Short: "List channels",
		Args:  cobra.NoArgs,
		RunE: func(*cobra.Command, []string) error {
			cfg, err := loadSetUp()
			if err != nil {
				return err
			}
			all, err := jobs.List()
			if err != nil {
				return err
			}
			running, queued := map[string]int{}, map[string]int{}
			for _, j := range all {
				switch j.State {
				case jobs.Running:
					running[j.Channel]++
				case jobs.Queued:
					queued[j.Channel]++
				case jobs.Done, jobs.Failed, jobs.Cancelled, jobs.Lost:
				}
			}
			w := tabwriter.NewWriter(os.Stdout, 0, 0, 2, ' ', 0)
			fmt.Fprintln(w, "CHANNEL\tDEFAULT\tMAX PARALLEL\tRUNNING\tQUEUED")
			for _, n := range slices.Sorted(maps.Keys(cfg.Channels)) {
				def := ""
				if n == cfg.DefaultChannel {
					def = "✓"
				}
				fmt.Fprintf(w, "%s\t%s\t%d\t%d\t%d\n", n, def, cfg.Channels[n].MaxParallel, running[n], queued[n])
			}
			if err := w.Flush(); err != nil {
				return err
			}
			fmt.Printf("\nGroup %q · bot @%s\n", cfg.GroupTitle, cfg.BotUsername)
			return nil
		},
	}
	cmd.AddCommand(&cobra.Command{
		Use:   "rm <name>",
		Short: "Remove a channel",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			cfg, err := loadSetUp()
			if err != nil {
				return err
			}
			name, ch, err := cfg.Channel(args[0])
			if err != nil {
				return err
			}
			if name == cfg.DefaultChannel {
				return fmt.Errorf("%q is the default channel, make another one default first: trackz setup channel <name> --default", name)
			}
			if setup.Confirm("Also delete its Telegram topic with all messages?") {
				token, err := config.Token()
				if err != nil {
					return err
				}
				err = telegram.New(token).DeleteForumTopic(cmd.Context(), cfg.GroupChatID, ch.ThreadID)
				if err != nil && !telegram.IsThreadNotFound(err) {
					return err
				}
			}
			delete(cfg.Channels, name)
			if err := cfg.Save(); err != nil {
				return err
			}
			fmt.Printf("✓ Removed channel %q\n", name)
			return nil
		},
	})
	return cmd
}

func loadSetUp() (*config.Config, error) {
	cfg, err := config.Load()
	if err == nil && cfg.GroupChatID == 0 {
		err = config.ErrNotSetUp
	}
	return cfg, err
}
