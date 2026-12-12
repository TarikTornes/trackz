// Package config stores trackz settings (config.toml, no secrets) and the bot token (separate file).
package config

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"

	"github.com/BurntSushi/toml"
)

type Channel struct {
	ThreadID    int64 `toml:"thread_id"`
	MaxParallel int   `toml:"max_parallel"`
}

type Config struct {
	BotUsername    string              `toml:"bot_username"`
	GroupChatID    int64               `toml:"group_chat_id"`
	GroupTitle     string              `toml:"group_title"`
	DefaultChannel string              `toml:"default_channel"`
	Channels       map[string]*Channel `toml:"channels"`
}

var (
	ErrNotSetUp = errors.New("trackz is not set up yet, run: trackz setup")
	ErrNoToken  = errors.New("no bot token found, run: trackz token set")
)

// Load returns an empty config if none exists yet.
func Load() (*Config, error) {
	c := &Config{Channels: map[string]*Channel{}}
	if _, err := toml.DecodeFile(configPath(), c); err != nil && !errors.Is(err, os.ErrNotExist) {
		return nil, fmt.Errorf("read config: %w", err)
	}
	if c.Channels == nil {
		c.Channels = map[string]*Channel{}
	}
	return c, nil
}

func (c *Config) Save() error {
	var b strings.Builder
	if err := toml.NewEncoder(&b).Encode(c); err != nil {
		return err
	}
	return WriteFile(configPath(), []byte(b.String()), 0o644)
}

// Channel resolves a channel by name; an empty name means the default channel.
func (c *Config) Channel(name string) (string, *Channel, error) {
	if c.GroupChatID == 0 {
		return "", nil, ErrNotSetUp
	}
	if name == "" {
		name = c.DefaultChannel
	}
	if name == "" {
		return "", nil, errors.New("no default channel set, use -c <channel> or run: trackz setup channel <name> --default")
	}
	if ch, ok := c.Channels[name]; ok {
		return name, ch, nil
	}
	if s := c.suggest(name); s != "" {
		return "", nil, fmt.Errorf("unknown channel %q, did you mean %q?", name, s)
	}
	return "", nil, fmt.Errorf("unknown channel %q, create it with: trackz setup channel %s", name, name)
}

// suggest returns the closest channel name, if it is close enough to be a likely typo.
func (c *Config) suggest(name string) string {
	best, bestDist := "", min(2, len(name)/2)+1
	for n := range c.Channels {
		if d := editDistance(name, n); d < bestDist || (d == bestDist && n < best) {
			best, bestDist = n, d
		}
	}
	return best
}

var validName = regexp.MustCompile(`^[a-z0-9_-]{1,32}$`)

func ValidateName(name string) error {
	if !validName.MatchString(name) {
		return fmt.Errorf("invalid channel name %q: use 1-32 of a-z, 0-9, _ or -", name)
	}
	return nil
}

// Token prefers TRACKZ_BOT_TOKEN over the token file.
func Token() (string, error) {
	if t := strings.TrimSpace(os.Getenv("TRACKZ_BOT_TOKEN")); t != "" {
		return t, nil
	}
	b, err := os.ReadFile(TokenPath())
	t := strings.TrimSpace(string(b))
	if errors.Is(err, os.ErrNotExist) || (err == nil && t == "") {
		return "", ErrNoToken
	}
	return t, err
}

func SaveToken(token string) error {
	return WriteFile(TokenPath(), []byte(token+"\n"), 0o600)
}

func RemoveToken() error {
	err := os.Remove(TokenPath())
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	return err
}

func configPath() string {
	if p := os.Getenv("TRACKZ_CONFIG"); p != "" {
		return p
	}
	return filepath.Join(xdg("XDG_CONFIG_HOME", ".config"), "trackz", "config.toml")
}

func TokenPath() string {
	return filepath.Join(xdg("XDG_DATA_HOME", ".local/share"), "trackz", "token")
}

func StateDir() string {
	if p := os.Getenv("TRACKZ_STATE_DIR"); p != "" {
		return p
	}
	return filepath.Join(xdg("XDG_STATE_HOME", ".local/state"), "trackz")
}

// xdg uses the XDG variable if set, else ~/fallback (also on macOS, where CLI users expect ~/.config).
// Relative XDG values are ignored, as the spec requires.
func xdg(env, fallback string) string {
	if d := os.Getenv(env); filepath.IsAbs(d) {
		return d
	}
	home, _ := os.UserHomeDir() // HOME unset is rare; a cwd-relative path beats a shared dir like /tmp
	return filepath.Join(home, fallback)
}

// WriteFile writes atomically (temp file + rename), so readers never see a partial file.
func WriteFile(path string, data []byte, perm os.FileMode) error {
	if p, err := filepath.EvalSymlinks(path); err == nil {
		path = p // keep dotfile-manager symlinks intact
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return err
	}
	f, err := os.CreateTemp(filepath.Dir(path), ".tmp-*")
	if err != nil {
		return err
	}
	defer os.Remove(f.Name()) // no-op after a successful rename
	if _, err := f.Write(data); err != nil {
		f.Close()
		return err
	}
	if err := f.Chmod(perm); err != nil {
		f.Close()
		return err
	}
	if err := f.Sync(); err != nil {
		f.Close()
		return err
	}
	if err := f.Close(); err != nil {
		return err
	}
	return os.Rename(f.Name(), path)
}

func editDistance(a, b string) int {
	prev := make([]int, len(b)+1)
	for j := range prev {
		prev[j] = j
	}
	for i := 1; i <= len(a); i++ {
		cur := make([]int, len(b)+1)
		cur[0] = i
		for j := 1; j <= len(b); j++ {
			cost := 1
			if a[i-1] == b[j-1] {
				cost = 0
			}
			cur[j] = min(prev[j]+1, cur[j-1]+1, prev[j-1]+cost)
		}
		prev = cur
	}
	return prev[len(b)]
}
