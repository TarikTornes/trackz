# 📡 trackz

Run any terminal command and get a Telegram message when it starts and when it finishes, with the exit code, the duration and the error output if it fails. Jobs are queued per channel, and each channel is a topic in your own Telegram group.

<table>
  <tr>
    <td><img src="images/terminal_download.png" alt="Downloading an Ubuntu ISO with trackz, then trackz queue"></td>
    <td width="200"><img src="images/phone_notification.png" alt="Lock screen notification: ubuntu_iso finished"></td>
  </tr>
  <tr>
    <td><img src="images/terminal_ml_train.png" alt="Two training jobs in the ml_train channel, one running and one queued"></td>
    <td width="200"><img src="images/phone_ml_train.png" alt="The ml_train topic in Telegram: start, finish and failure messages"></td>
  </tr>
</table>

## Install

```bash
brew install TarikTornes/tap/trackz
# or
go install github.com/TarikTornes/trackz@latest
```

macOS and Linux.

## Setup

```bash
trackz setup
```

The setup is guided and takes at most 2 minutes: you scan a QR code for each step, create a bot and a group on your phone, and trackz does the rest. Add channels with `trackz setup channel ml_train` for example.

<details>
<summary>What the setup looks like</summary>
<br>
<img src="images/setup.png" alt="trackz setup: QR codes for BotFather and for adding the bot to a group" width="600">
</details>

## Usage

The screenshots above come from these commands.

**Get notified when a download is done:**

```bash
trackz -c downloads -n ubuntu_iso "curl -fLO https://releases.ubuntu.com/26.04/ubuntu-26.04-live-server-amd64.iso"
```

**Train two models one after another** (`big_cnn` waits until `small_cnn` is done):

```bash
trackz -c ml_train -d -n small_cnn python3 train.py --model small_cnn
trackz -c ml_train -d -n big_cnn python3 train.py --model big_cnn --lr 1.0
```

- Without `-c` the job goes to the default channel, without `-n` it's named after the command, and `-d` runs it in the background.
- Flags go before the command. Quote the command to use shell syntax like `&&`, `|` or `>`.
- trackz exits with the command's exit code.
- Jobs in a channel run one at a time (`--max-parallel N` allows more); channels run in parallel.

The messages include the command line and, on failure, its last 20 output lines, so keep secrets out of both.

## Commands

| Command | |
|---|---|
| `trackz queue [-c channel] [--clean]` | Running, queued and recent jobs |
| `trackz logs <id> [-f]` | A job's output; `-f` follows it |
| `trackz cancel <id>` | Stop a job (again to kill it right away) |
| `trackz watch [-c channel] [-n name] [-d] <pid>` | Notify when an already running process exits |
| `trackz setup channel <name> [--max-parallel N] [--default] [--recreate]` | Create or change a channel |
| `trackz channels [rm <name>]` | List or remove channels |
| `trackz test [-c channel]` | Send a test message |
| `trackz token set \| rm` | Store or delete the bot token |

## Files

The config `~/.config/trackz/config.toml` has no secrets, so it's safe in public dotfiles. The bot token is in `~/.local/share/trackz/token` (or `TRACKZ_BOT_TOKEN`). On another machine, copy the config and run `trackz token set`.

## License

[MIT](LICENSE)
