# trackz

Run any command and get a Telegram message when it starts and when it finishes. Jobs are queued per channel, so you can line up long runs and check on them from your phone.

```
▶️ small_cnn started on macbook
   uv run python train.py --epochs 50
✅ small_cnn finished in 2h13m (exit 0)
❌ big_cnn failed after 3m12s (exit 1)    ← plus the last 20 lines of output
```

Each channel is a topic in one private Telegram group, so `ml_train`, `backups`, … stay separate.

## Install

```sh
brew install TarikTornes/tap/trackz
# or
go install github.com/TarikTornes/trackz@latest
```

macOS and Linux.

## Setup

```sh
trackz setup
```

The wizard shows every link as a QR code for your phone:

1. Create a bot with @BotFather and paste its token.
2. Add the bot to a new group as admin and turn on **Topics**.
3. trackz detects the group and creates the `default` channel.

Add more channels whenever you like: `trackz setup channel ml_train`.

## Usage

```sh
trackz uv run python train.py              # default channel
trackz -c ml_train -n small_cnn python train.py --lr 3e-4
trackz -d -c ml_train python train.py      # in the background
trackz "make && ./bench > out.txt"         # quoted: runs through sh
trackz -- watch -n 1 date                  # -- runs a program named like a subcommand
```

Flags go before the command; everything after it belongs to the command. trackz exits with the command's exit code.

The messages include the command line and, on failure, its last 20 output lines, so keep secrets out of both.

Jobs in the same channel run one after another (`trackz setup channel ml_train --max-parallel 2` allows more); different channels run in parallel.

## Commands

| Command | |
|---|---|
| `trackz [-c channel] [-n name] [-d] <cmd>` | Run a command (`-n`: display name, `-d`: detach) |
| `trackz queue [-c channel] [--clean]` | Running, queued and recent jobs |
| `trackz logs <id> [-f]` | A job's output; `-f` follows it |
| `trackz cancel <id>` | Stop a job (again to kill it right away) |
| `trackz watch [-c channel] [-n name] [-d] <pid>` | Notify when an already running process exits |
| `trackz setup` | Set up the bot and group |
| `trackz setup channel <name> [--max-parallel N] [--default] [--recreate]` | Create a channel or change its settings (`--recreate`: new topic if it was deleted) |
| `trackz channels [rm <name>]` | List or remove channels |
| `trackz test [-c channel]` | Send a test message |
| `trackz token set \| rm` | Store or delete the bot token |
| `trackz version` | Print the version |

## Files

| Path | |
|---|---|
| `~/.config/trackz/config.toml` | Group and channels. No secrets, safe to keep in public dotfiles. |
| `~/.local/share/trackz/token` | Bot token (mode 0600). `TRACKZ_BOT_TOKEN` overrides it. |
| `~/.local/state/trackz/` | Jobs and logs. Finished jobs are removed after 30 days. |

The `XDG_*` variables are respected. On another machine, copy `config.toml` and run `trackz token set`. If the token leaks, revoke it with `/revoke` in @BotFather.

## How it works

There is no daemon. Each trackz process supervises its own job, and processes coordinate through file locks in the state directory: a job takes one of its channel's slots, and the kernel releases the slot if trackz crashes, so a queue never gets stuck.

## License

[MIT](LICENSE)
