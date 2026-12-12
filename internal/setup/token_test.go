package setup

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/TarikTornes/trackz/internal/config"
	"github.com/TarikTornes/trackz/internal/telegram/telegramtest"
)

func isolate(t *testing.T) *telegramtest.Server {
	t.Helper()
	dir := t.TempDir()
	t.Setenv("TRACKZ_CONFIG", filepath.Join(dir, "config.toml"))
	t.Setenv("XDG_DATA_HOME", dir)
	t.Setenv("TRACKZ_BOT_TOKEN", "")
	return telegramtest.New(t)
}

func TestSetToken(t *testing.T) {
	fake := isolate(t)
	bot, err := SetToken(context.Background(), "  123:abc\n")
	if err != nil {
		t.Fatal(err)
	}
	if bot.Username != "trackz_test_bot" {
		t.Errorf("username = %q", bot.Username)
	}
	if tok, err := config.Token(); err != nil || tok != "123:abc" {
		t.Errorf("stored token = %q, %v", tok, err)
	}
	cfg, err := config.Load()
	if err != nil || cfg.BotUsername != "trackz_test_bot" {
		t.Errorf("config bot_username = %q, %v", cfg.BotUsername, err)
	}
	if n := len(fake.Calls("getMe")); n != 1 {
		t.Errorf("getMe calls = %d, want 1", n)
	}
}

func TestSetTokenKeepsExistingConfig(t *testing.T) {
	isolate(t)
	if err := (&config.Config{GroupChatID: -100, DefaultChannel: "ml"}).Save(); err != nil {
		t.Fatal(err)
	}
	if _, err := SetToken(context.Background(), "123:abc"); err != nil {
		t.Fatal(err)
	}
	cfg, _ := config.Load()
	if cfg.GroupChatID != -100 || cfg.DefaultChannel != "ml" || cfg.BotUsername != "trackz_test_bot" {
		t.Fatalf("config = %+v", cfg)
	}
}

func TestSetTokenRejected(t *testing.T) {
	tests := []struct {
		name, token, wantErr string
		apiErr               *telegramtest.Error
	}{
		{"unauthorized", "123:bad", "could not verify token", &telegramtest.Error{Code: 401, Description: "Unauthorized"}},
		{"empty", "  \n", "empty token", nil},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			fake := isolate(t)
			fake.Handle = func(string, map[string]any) (any, *telegramtest.Error) { return nil, tt.apiErr }
			if _, err := SetToken(context.Background(), tt.token); err == nil || !strings.Contains(err.Error(), tt.wantErr) {
				t.Fatalf("err = %v, want containing %q", err, tt.wantErr)
			}
			if _, err := config.Token(); !errors.Is(err, config.ErrNoToken) {
				t.Errorf("token was stored: %v", err)
			}
			if _, err := os.Stat(os.Getenv("TRACKZ_CONFIG")); !errors.Is(err, os.ErrNotExist) {
				t.Errorf("config was written: %v", err)
			}
		})
	}
}
