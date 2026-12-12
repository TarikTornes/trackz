package cli

import (
	"fmt"
	"html"
	"os"

	"github.com/spf13/cobra"
)

func newTestCmd() *cobra.Command {
	var channel string
	cmd := &cobra.Command{
		Use:   "test",
		Short: "Send a test notification",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			t, err := resolve(channel)
			if err != nil {
				return err
			}
			host, _ := os.Hostname()
			if err := t.send(cmd.Context(), "🔔 trackz test from "+html.EscapeString(host)); err != nil {
				return err
			}
			fmt.Printf("✓ sent to channel %s\n", t.channel)
			return nil
		},
	}
	cmd.Flags().StringVarP(&channel, "channel", "c", "", "channel to notify (default: the default channel)")
	return cmd
}
