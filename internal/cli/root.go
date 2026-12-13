// Package cli wires the trackz commands together.
package cli

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/signal"
	"runtime/debug"
	"strings"
	"syscall"

	"github.com/spf13/cobra"

	"github.com/TarikTornes/trackz/internal/config"
	"github.com/TarikTornes/trackz/internal/telegram"
)

// version is set at build time via -ldflags "-X github.com/TarikTornes/trackz/internal/cli.version=...".
var version = "dev"

func init() {
	// Builds without ldflags (`go install …@v0.1.0`, `go build` in a checkout) get the version Go records.
	if bi, ok := debug.ReadBuildInfo(); ok && version == "dev" && bi.Main.Version != "" && bi.Main.Version != "(devel)" {
		version = strings.TrimPrefix(bi.Main.Version, "v") // like the release builds: 0.1.0
	}
}

const usage = `Run a command and get a Telegram notification when it starts and finishes.

Usage:
  trackz [-c channel] [-n name] [-d] [--] <command...>
  trackz <subcommand>

Run flags:
  -c, --channel  channel to notify (default: the default channel)
  -n, --name     display name of the job (default: the command)
  -d, --detach   run in the background

Quote the command to use shell syntax: trackz "make && ./run > out.log"`

func Execute() int {
	// Ctrl-C cancels the context, so commands can stop cleanly instead of being killed mid-way.
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	root := newRoot()
	args := os.Args[1:]
	if isRun(root, args) {
		return runCommand(ctx, root, args)
	}
	root.SetArgs(args)
	err := root.ExecuteContext(ctx)
	var code exitCode
	if errors.As(err, &code) {
		return int(code)
	}
	if ctx.Err() != nil {
		fmt.Fprintln(os.Stderr, "\ntrackz: interrupted")
		return 130
	}
	if err != nil {
		fmt.Fprintln(os.Stderr, "trackz:", err)
		return 1
	}
	return 0
}

func newRoot() *cobra.Command {
	root := &cobra.Command{
		Use:           "trackz",
		Long:          usage,
		Version:       version,
		SilenceErrors: true,
		SilenceUsage:  true,
	}
	// The root help is the run usage plus the command list; subcommands keep cobra's default help.
	defaultHelp := root.HelpFunc()
	root.SetHelpFunc(func(c *cobra.Command, args []string) {
		if c != root {
			defaultHelp(c, args)
			return
		}
		fmt.Println(usage + "\n\nCommands:")
		for _, sub := range root.Commands() {
			if sub.IsAvailableCommand() {
				fmt.Printf("  %-11s %s\n", sub.Name(), sub.Short)
			}
		}
	})
	root.AddCommand(newSetupCmd(), newChannelsCmd(), newQueueCmd(), newLogsCmd(), newCancelCmd(),
		newWatchCmd(), newRunJobCmd(), newTestCmd(), newTokenCmd(), &cobra.Command{
			Use:   "version",
			Short: "Print the version",
			Args:  cobra.NoArgs,
			Run:   func(*cobra.Command, []string) { fmt.Println(version) },
		})
	return root
}

// isRun decides whether args are a command to run rather than a subcommand. Dispatch is done
// here instead of by cobra so that run flags and the child's arguments never get mixed up.
func isRun(root *cobra.Command, args []string) bool {
	if len(args) == 0 {
		return false
	}
	switch args[0] {
	case "-h", "--help", "-v", "--version", "help", "completion", "__complete", "__completeNoDesc":
		return false
	}
	for _, c := range root.Commands() {
		if c.Name() == args[0] || c.HasAlias(args[0]) {
			return false
		}
	}
	return true
}

type runOpts struct {
	channel, name string
	detach, help  bool
	argv          []string
	shell         bool // argv[0] is a shell snippet for sh -c
}

// parseRun reads trackz flags up to the first non-flag argument or "--"; the rest is the command.
func parseRun(args []string) (runOpts, error) {
	var o runOpts
	for len(args) > 0 {
		a := args[0]
		if a == "--" {
			args = args[1:]
			break
		}
		if !strings.HasPrefix(a, "-") || a == "-" {
			break
		}
		args = args[1:]
		flag, val, hasVal := strings.Cut(a, "=")
		switch flag {
		case "-h", "--help":
			o.help = true
			return o, nil
		case "-d", "--detach":
			if hasVal {
				return o, fmt.Errorf("%s takes no value", flag)
			}
			o.detach = true
		case "-c", "--channel", "-n", "--name":
			if !hasVal {
				if len(args) == 0 {
					return o, fmt.Errorf("%s needs a value", flag)
				}
				val, args = args[0], args[1:]
			}
			if val == "" {
				return o, fmt.Errorf("%s needs a value", flag)
			}
			if flag == "-c" || flag == "--channel" {
				o.channel = val
			} else {
				o.name = val
			}
		default:
			return o, fmt.Errorf("unknown flag %s (flags for your command go after it)", flag)
		}
	}
	if len(args) == 0 {
		return o, errors.New("no command given, see: trackz --help")
	}
	o.argv = args
	o.shell = len(args) == 1 && strings.ContainsAny(args[0], " \t\n") && !isExecutable(args[0])
	return o, nil
}

func isExecutable(path string) bool {
	fi, err := os.Stat(path)
	// exec only treats names containing a slash as paths.
	return strings.ContainsRune(path, '/') && err == nil && fi.Mode().IsRegular() && fi.Mode()&0o111 != 0
}

// exitCode lets a command exit with a specific status without printing an error.
type exitCode int

func (c exitCode) Error() string { return fmt.Sprintf("exit status %d", int(c)) }

func exitErr(code int) error {
	if code == 0 {
		return nil
	}
	return exitCode(code)
}

// target is a resolved channel that notifications can be sent to.
type target struct {
	channel     string
	maxParallel int
	chatID      int64
	threadID    int64
	client      *telegram.Client
}

func resolve(channel string) (target, error) {
	cfg, err := config.Load()
	if err != nil {
		return target{}, err
	}
	name, ch, err := cfg.Channel(channel)
	if err != nil {
		return target{}, err
	}
	token, err := config.Token()
	if err != nil {
		return target{}, err
	}
	return target{name, max(ch.MaxParallel, 1), cfg.GroupChatID, ch.ThreadID, telegram.New(token)}, nil
}

func (t target) send(ctx context.Context, html string) error {
	err := t.client.SendMessage(ctx, t.chatID, t.threadID, html)
	if telegram.IsThreadNotFound(err) {
		return fmt.Errorf("the topic of channel %q was deleted in Telegram, recreate it with: trackz setup channel %s --recreate", t.channel, t.channel)
	}
	return err
}
