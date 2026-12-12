package config

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// isolate points all config/token paths at a fresh temp dir.
func isolate(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	t.Setenv("TRACKZ_CONFIG", filepath.Join(dir, "config", "config.toml"))
	t.Setenv("XDG_DATA_HOME", filepath.Join(dir, "data"))
	t.Setenv("TRACKZ_BOT_TOKEN", "")
	return dir
}

// writeFile creates path (and its parent dirs) with the given content.
func writeFile(t *testing.T, path, content string, perm os.FileMode) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(content), perm); err != nil {
		t.Fatal(err)
	}
}

func TestLoadMissingFile(t *testing.T) {
	isolate(t)
	c, err := Load()
	if err != nil {
		t.Fatal(err)
	}
	if c.GroupChatID != 0 || c.Channels == nil || len(c.Channels) != 0 {
		t.Fatalf("want empty config with non-nil channels, got %+v", c)
	}
}

func TestSaveLoadRoundtrip(t *testing.T) {
	isolate(t)
	want := &Config{
		BotUsername:    "bot",
		GroupChatID:    -1001234567890,
		DefaultChannel: "ml",
		Channels:       map[string]*Channel{"ml": {ThreadID: 42, MaxParallel: 2}, "misc": {ThreadID: 7}},
	}
	if err := want.Save(); err != nil {
		t.Fatal(err)
	}
	got, err := Load()
	if err != nil {
		t.Fatal(err)
	}
	if got.BotUsername != want.BotUsername || got.GroupChatID != want.GroupChatID || got.DefaultChannel != want.DefaultChannel {
		t.Fatalf("got %+v, want %+v", got, want)
	}
	if len(got.Channels) != 2 || *got.Channels["ml"] != *want.Channels["ml"] || *got.Channels["misc"] != *want.Channels["misc"] {
		t.Fatalf("channels: got %v", got.Channels)
	}
	fi, err := os.Stat(configPath())
	if err != nil {
		t.Fatal(err)
	}
	if fi.Mode().Perm() != 0o644 {
		t.Errorf("config mode = %v, want 0644", fi.Mode().Perm())
	}
}

func TestLoadInvalidFile(t *testing.T) {
	isolate(t)
	writeFile(t, configPath(), "not = = toml", 0o644)
	if _, err := Load(); err == nil {
		t.Fatal("want error for invalid TOML")
	}
}

func TestChannel(t *testing.T) {
	cfg := &Config{
		GroupChatID:    -100,
		DefaultChannel: "training",
		Channels:       map[string]*Channel{"training": {ThreadID: 1}, "misc": {ThreadID: 2}},
	}
	tests := []struct {
		name, in, wantName, wantErr string
		wantThread                  int64
	}{
		{name: "default", in: "", wantName: "training", wantThread: 1},
		{name: "explicit", in: "misc", wantName: "misc", wantThread: 2},
		{name: "typo", in: "trainign", wantErr: `did you mean "training"`},
		{name: "unknown", in: "zzzzzzzz", wantErr: "trackz setup channel zzzzzzzz"},
		{name: "short name, no suggestion", in: "c", wantErr: "trackz setup channel c"},
		{name: "distance above len/2", in: "mi", wantErr: "trackz setup channel mi"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			name, ch, err := cfg.Channel(tt.in)
			if tt.wantErr != "" {
				if err == nil || !strings.Contains(err.Error(), tt.wantErr) {
					t.Fatalf("err = %v, want containing %q", err, tt.wantErr)
				}
				return
			}
			if err != nil || name != tt.wantName || ch.ThreadID != tt.wantThread {
				t.Fatalf("got (%q, %+v, %v), want (%q, thread %d)", name, ch, err, tt.wantName, tt.wantThread)
			}
		})
	}

	t.Run("no default channel", func(t *testing.T) {
		for _, chans := range []map[string]*Channel{{}, cfg.Channels} {
			_, _, err := (&Config{GroupChatID: -100, Channels: chans}).Channel("")
			if err == nil || !strings.Contains(err.Error(), "no default channel set") {
				t.Errorf("channels %v: err = %v, want 'no default channel set'", chans, err)
			}
		}
	})

	t.Run("not set up", func(t *testing.T) {
		_, _, err := (&Config{Channels: cfg.Channels}).Channel("misc")
		if !errors.Is(err, ErrNotSetUp) {
			t.Fatalf("err = %v, want ErrNotSetUp", err)
		}
	})
}

func TestSuggest(t *testing.T) {
	cfg := &Config{Channels: map[string]*Channel{"a": {}, "ab": {}, "ml-b": {}, "ml-a": {}, "training": {}}}
	tests := map[string]string{
		"c":        "",         // threshold min(2, 1/2) = 0
		"abc":      "ab",       // distance 1, threshold 1
		"xyz":      "",         // too far
		"trainign": "training", // distance 2, threshold 2
		"ml-c":     "ml-a",     // tie between ml-a and ml-b: lowest name wins
	}
	for in, want := range tests {
		for range 20 { // map order is random, repeat to catch nondeterministic ties
			if got := cfg.suggest(in); got != want {
				t.Fatalf("suggest(%q) = %q, want %q", in, got, want)
			}
		}
	}
}

func TestValidateName(t *testing.T) {
	tests := map[string]bool{
		"ml":                    true,
		"a":                     true,
		"gpu-1_x":               true,
		strings.Repeat("a", 32): true,
		"":                      false,
		strings.Repeat("a", 33): false,
		"ML":                    false,
		"with space":            false,
		"dot.name":              false,
		"ümlaut":                false,
		"ok\n":                  false,
	}
	for name, valid := range tests {
		if err := ValidateName(name); (err == nil) != valid {
			t.Errorf("ValidateName(%q) = %v, want valid=%v", name, err, valid)
		}
	}
}

func TestToken(t *testing.T) {
	isolate(t)

	if _, err := Token(); !errors.Is(err, ErrNoToken) {
		t.Fatalf("missing file: err = %v, want ErrNoToken", err)
	}

	writeFile(t, TokenPath(), "  \n", 0o600)
	if _, err := Token(); !errors.Is(err, ErrNoToken) {
		t.Fatalf("empty file: err = %v, want ErrNoToken", err)
	}

	if err := SaveToken("123:file"); err != nil {
		t.Fatal(err)
	}
	if tok, err := Token(); err != nil || tok != "123:file" {
		t.Fatalf("Token() = %q, %v", tok, err)
	}
	fi, err := os.Stat(TokenPath())
	if err != nil {
		t.Fatal(err)
	}
	if fi.Mode().Perm() != 0o600 {
		t.Errorf("token mode = %v, want 0600", fi.Mode().Perm())
	}

	t.Setenv("TRACKZ_BOT_TOKEN", " 456:env\n")
	if tok, err := Token(); err != nil || tok != "456:env" {
		t.Fatalf("env override: Token() = %q, %v", tok, err)
	}
}

func TestTokenNotInConfig(t *testing.T) {
	isolate(t)
	const secret = "123456:SECRET-token"
	if err := SaveToken(secret); err != nil {
		t.Fatal(err)
	}
	if err := (&Config{BotUsername: "bot", GroupChatID: 1}).Save(); err != nil {
		t.Fatal(err)
	}
	b, err := os.ReadFile(configPath())
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(b), "SECRET") {
		t.Fatalf("config.toml contains the token:\n%s", b)
	}
}

func TestRemoveToken(t *testing.T) {
	isolate(t)
	if err := RemoveToken(); err != nil {
		t.Fatalf("remove missing: %v", err)
	}
	if err := SaveToken("x"); err != nil {
		t.Fatal(err)
	}
	if err := RemoveToken(); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(TokenPath()); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("token file still exists: %v", err)
	}
	if err := RemoveToken(); err != nil {
		t.Fatalf("second remove: %v", err)
	}
}

func TestPaths(t *testing.T) {
	t.Setenv("TRACKZ_CONFIG", "")
	t.Setenv("XDG_CONFIG_HOME", "/cfg")
	t.Setenv("XDG_DATA_HOME", "/data")
	t.Setenv("TRACKZ_STATE_DIR", "")
	t.Setenv("XDG_STATE_HOME", "/state")
	for _, c := range [][2]string{
		{configPath(), "/cfg/trackz/config.toml"},
		{TokenPath(), "/data/trackz/token"},
		{StateDir(), "/state/trackz"},
	} {
		if c[0] != c[1] {
			t.Errorf("got %q, want %q", c[0], c[1])
		}
	}
	t.Setenv("HOME", "/home/u")
	t.Setenv("XDG_CONFIG_HOME", "relative/cfg")
	if got := configPath(); got != "/home/u/.config/trackz/config.toml" {
		t.Errorf("relative XDG_CONFIG_HOME: configPath() = %q, want fallback to ~/.config", got)
	}

	t.Setenv("TRACKZ_STATE_DIR", "/override")
	if StateDir() != "/override" {
		t.Errorf("StateDir() = %q, want /override", StateDir())
	}
}

func TestSaveFollowsSymlink(t *testing.T) {
	dir := isolate(t)
	target := filepath.Join(dir, "dotfiles", "config.toml")
	writeFile(t, target, "", 0o644)
	if err := os.MkdirAll(filepath.Dir(configPath()), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(target, configPath()); err != nil {
		t.Fatal(err)
	}
	if err := (&Config{GroupChatID: 5}).Save(); err != nil {
		t.Fatal(err)
	}
	if fi, err := os.Lstat(configPath()); err != nil || fi.Mode()&os.ModeSymlink == 0 {
		t.Fatalf("config.toml is no longer a symlink: %v", err)
	}
	b, err := os.ReadFile(target)
	if err != nil || !strings.Contains(string(b), "group_chat_id = 5") {
		t.Fatalf("symlink target = %q, %v", b, err)
	}
}
