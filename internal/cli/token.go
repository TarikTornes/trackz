package cli

import (
	"fmt"
	"os"

	"github.com/spf13/cobra"

	"github.com/TarikTornes/trackz/internal/config"
	"github.com/TarikTornes/trackz/internal/setup"
)

func newTokenCmd() *cobra.Command {
	cmd := &cobra.Command{Use: "token", Short: "Manage the bot token"}
	cmd.AddCommand(&cobra.Command{
		Use:   "set",
		Short: "Store the bot token (prompted, or read from stdin)",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			token, err := setup.ReadSecret("Bot token from @BotFather: ")
			if err != nil {
				return err
			}
			bot, err := setup.SetToken(cmd.Context(), token)
			if err != nil {
				return err
			}
			fmt.Printf("✓ token for @%s saved to %s\n", bot.Username, config.TokenPath())
			if os.Getenv("TRACKZ_BOT_TOKEN") != "" {
				fmt.Println("note: TRACKZ_BOT_TOKEN is set and takes precedence over the saved token")
			}
			return nil
		},
	}, &cobra.Command{
		Use:   "rm",
		Short: "Delete the stored bot token",
		Args:  cobra.NoArgs,
		RunE: func(*cobra.Command, []string) error {
			if err := config.RemoveToken(); err != nil {
				return err
			}
			fmt.Println("✓ token removed")
			return nil
		},
	})
	return cmd
}
