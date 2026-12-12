package cli

import (
	"errors"
	"fmt"

	"github.com/spf13/cobra"

	"github.com/TarikTornes/trackz/internal/config"
	"github.com/TarikTornes/trackz/internal/setup"
	"github.com/TarikTornes/trackz/internal/telegram"
)

func newSetupCmd() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "setup",
		Short: "Set up the bot and notification group (interactive)",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			_, err := setup.Run(cmd.Context())
			return err
		},
	}
	cmd.AddCommand(newSetupChannelCmd())
	return cmd
}

func newSetupChannelCmd() *cobra.Command {
	var maxParallel int
	var makeDefault, recreate bool
	cmd := &cobra.Command{
		Use:   "channel <name>",
		Short: "Create a channel, or change its settings",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			name := args[0]
			if err := config.ValidateName(name); err != nil {
				return err
			}
			setParallel := cmd.Flags().Changed("max-parallel")
			if setParallel && maxParallel < 1 {
				return errors.New("--max-parallel must be at least 1")
			}

			cfg, err := config.Load()
			if err != nil {
				return err
			}
			token, err := config.Token()
			if cfg.GroupChatID == 0 || err != nil {
				if cfg, err = setup.Run(cmd.Context()); err != nil {
					return err
				}
				if token, err = config.Token(); err != nil {
					return err
				}
			}

			if _, exists := cfg.Channels[name]; !exists || recreate {
				if err := setup.AddChannel(cmd.Context(), cfg, telegram.New(token), name); err != nil {
					return err
				}
				fmt.Printf("✓ Created topic for channel %q\n", name)
			}
			ch := cfg.Channels[name]
			if setParallel {
				ch.MaxParallel = maxParallel
			}
			if makeDefault {
				cfg.DefaultChannel = name
			}
			if err := cfg.Save(); err != nil {
				return err
			}
			def := ""
			if cfg.DefaultChannel == name {
				def = ", default"
			}
			fmt.Printf("  %s: max parallel %d%s\n", name, ch.MaxParallel, def)
			return nil
		},
	}
	cmd.Flags().IntVar(&maxParallel, "max-parallel", 1, "how many jobs of this channel may run at once")
	cmd.Flags().BoolVar(&makeDefault, "default", false, "make this the default channel")
	cmd.Flags().BoolVar(&recreate, "recreate", false, "create a new topic for the channel (if it was deleted in Telegram)")
	return cmd
}
