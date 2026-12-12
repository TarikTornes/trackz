// Package setup implements the interactive bot, group and channel setup.
package setup

import (
	"context"
	"fmt"
	"strings"

	"github.com/TarikTornes/trackz/internal/config"
	"github.com/TarikTornes/trackz/internal/telegram"
)

// SetToken checks the token against Telegram, then stores it and the bot's username.
func SetToken(ctx context.Context, token string) (*telegram.User, error) {
	token = strings.TrimSpace(token)
	if token == "" {
		return nil, fmt.Errorf("empty token")
	}
	bot, err := telegram.New(token).GetMe(ctx)
	if err != nil {
		return nil, fmt.Errorf("could not verify token: %w", err)
	}
	cfg, err := config.Load()
	if err != nil {
		return nil, err
	}
	if err := config.SaveToken(token); err != nil {
		return nil, err
	}
	cfg.BotUsername = bot.Username
	return bot, cfg.Save()
}
