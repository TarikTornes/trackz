package setup

import (
	"context"
	"errors"
	"fmt"
	"html"
	"net/http"
	"os"
	"strings"

	"github.com/TarikTornes/trackz/internal/config"
	"github.com/TarikTornes/trackz/internal/telegram"
)

// Run is the interactive first-time setup. Steps that are already done (token, group, default
// channel) are only verified, so it is safe to re-run, e.g. on a second machine.
func Run(ctx context.Context) (*config.Config, error) {
	fmt.Print("trackz setup: 3 steps, about 2 minutes. You only need Telegram on your phone.\n\n")

	client, bot, err := ensureBot(ctx)
	if err != nil {
		return nil, err
	}
	cfg, err := config.Load()
	if err != nil {
		return nil, err
	}
	changed, err := ensureGroup(ctx, cfg, client, bot)
	if err != nil {
		return nil, err
	}

	fmt.Println("\nStep 3/3: Default channel")
	if len(cfg.Channels) == 0 {
		if err := AddChannel(ctx, cfg, client, "default"); err != nil {
			return nil, err
		}
		fmt.Println(`✓ Created channel "default"`)
	} else {
		fmt.Printf("✓ %d channel(s) configured\n", len(cfg.Channels))
	}
	if changed {
		if err := client.SendMessage(ctx, cfg.GroupChatID, 0, "✅ trackz connected"); err != nil {
			return nil, err
		}
	}
	fmt.Println("\n✓ Setup complete. Try: trackz test")
	fmt.Println("  Add more channels with: trackz setup channel <name>")
	return cfg, nil
}

// ensureBot returns a client for a working token, asking for one if needed.
func ensureBot(ctx context.Context) (*telegram.Client, *telegram.User, error) {
	fmt.Println("Step 1/3: Bot")
	if token, err := config.Token(); err == nil {
		client := telegram.New(token)
		bot, err := client.GetMe(ctx)
		if err == nil {
			fmt.Printf("✓ Using bot @%s\n", bot.Username)
			return client, bot, nil
		}
		if !isUnauthorized(err) {
			return nil, nil, err
		}
		fmt.Println("The saved token no longer works (revoked?). Let's set a new one.")
	} else if !errors.Is(err, config.ErrNoToken) {
		return nil, nil, err
	}

	fmt.Println("  Scan the QR code with your phone camera to open @BotFather:")
	showLink("https://t.me/BotFather")
	fmt.Println(`  Send /newbot, choose a name and a username ending in "bot", then copy the token.`)
	fmt.Println("  (Copied on an iPhone? Universal Clipboard lets you paste it here with ⌘V.)")
	for {
		token, err := ReadSecret("Bot token: ")
		if err != nil {
			return nil, nil, err
		}
		bot, err := SetToken(ctx, token)
		if err == nil {
			fmt.Printf("✓ Connected to @%s\n", bot.Username)
			if os.Getenv("TRACKZ_BOT_TOKEN") != "" {
				fmt.Println("  note: TRACKZ_BOT_TOKEN is set and overrides the saved token, unset it")
			}
			return telegram.New(strings.TrimSpace(token)), bot, nil
		}
		fmt.Println("✗", err)
	}
}

// ensureGroup verifies the configured group or walks the user through creating one.
// It reports whether the group was newly set up.
func ensureGroup(ctx context.Context, cfg *config.Config, c *telegram.Client, bot *telegram.User) (bool, error) {
	fmt.Println("\nStep 2/3: Notification group")
	if cfg.GroupChatID != 0 {
		id, title, problem, err := checkGroup(ctx, c, cfg.GroupChatID, bot)
		if err != nil {
			return false, err
		}
		if problem == "" {
			fmt.Printf("✓ Using group %q\n", title)
			changed := id != cfg.GroupChatID // before saveGroup overwrites it
			return changed, saveGroup(ctx, cfg, c, id, title)
		}
		fmt.Printf("The configured group is not usable yet: %s.\n", problem)
	}

	fmt.Printf("  Scan to add @%s to a group as admin:\n", bot.Username)
	showLink("https://t.me/" + bot.Username + "?startgroup=trackz&admin=manage_topics+post_messages+delete_messages")
	fmt.Println(`  Choose "Create new group" (or an existing one) and confirm the admin rights.`)
	fmt.Println("  Then turn on Topics: open the group → tap its name → Edit → Topics.")

	// Keep re-checking the configured group: enabling Topics there produces no update.
	id, title, err := waitForGroup(ctx, c, bot, cfg.GroupChatID)
	if err != nil {
		return false, err
	}
	fmt.Printf("✓ Group %q is ready\n", title)
	return true, saveGroup(ctx, cfg, c, id, title)
}

// saveGroup stores the group. Moving to a different group recreates the existing channels' topics
// there (a migrated group cannot have channels: topics only exist after the migration). The config
// is saved only once all topics exist, so a failure leaves the old, consistent config.
func saveGroup(ctx context.Context, cfg *config.Config, c *telegram.Client, id int64, title string) error {
	moved := cfg.GroupChatID != 0 && cfg.GroupChatID != id
	cfg.GroupChatID, cfg.GroupTitle = id, title
	if moved {
		for name, ch := range cfg.Channels {
			threadID, err := c.CreateForumTopic(ctx, id, name)
			if err != nil {
				return err
			}
			ch.ThreadID = threadID
			fmt.Printf("✓ Recreated channel %q in the new group\n", name)
		}
	}
	return cfg.Save()
}

// waitForGroup polls updates until the bot is admin of a forum group that it can create topics in.
// chatID is a group to keep checking even without updates (0 if none).
func waitForGroup(ctx context.Context, c *telegram.Client, bot *telegram.User, chatID int64) (int64, string, error) {
	// Skip updates from before this run, e.g. groups the bot was added to earlier.
	offset := int64(0)
	if old, err := c.GetUpdates(ctx, -1, 0); err != nil {
		return 0, "", err
	} else if len(old) > 0 {
		offset = old[len(old)-1].UpdateID + 1
	}

	sp := startSpinner(fmt.Sprintf("Waiting for @%s to be added to a group…", bot.Username))
	defer sp.end()
	for {
		if chatID != 0 {
			id, title, problem, err := checkGroup(ctx, c, chatID, bot)
			if err != nil {
				return 0, "", err
			}
			if problem == "" {
				return id, title, nil
			}
			chatID = id
			sp.set(fmt.Sprintf("Waiting: %s", problem))
		}
		updates, err := c.GetUpdates(ctx, offset, 10)
		if err != nil {
			return 0, "", err
		}
		for _, u := range updates {
			offset = u.UpdateID + 1
			if id := groupFrom(u); id != 0 {
				chatID = id
			}
		}
	}
}

// groupFrom returns the group the bot was just added to or promoted in. Plain group messages are
// ignored, so a reused bot that is already in other groups doesn't pick one of those.
func groupFrom(u telegram.Update) int64 {
	isGroup := func(c telegram.Chat) bool { return c.Type == "group" || c.Type == "supergroup" }
	if m := u.MyChatMember; m != nil && isGroup(m.Chat) {
		if s := m.NewChatMember.Status; s == "member" || s == "administrator" {
			return m.Chat.ID
		}
	}
	if m := u.Message; m != nil && isGroup(m.Chat) && m.MigrateToChatID != 0 {
		return m.MigrateToChatID
	}
	return 0
}

// checkGroup returns the group's current id (it changes when Telegram upgrades a group to a
// supergroup, which happens when Topics are enabled) and what is still missing, if anything.
// Telegram errors about the group itself are reported as a problem, not as an error.
func checkGroup(ctx context.Context, c *telegram.Client, chatID int64, bot *telegram.User) (int64, string, string, error) {
	chat, err := c.GetChat(ctx, chatID)
	var apiErr *telegram.APIError
	if errors.As(err, &apiErr) && apiErr.MigrateToChatID != 0 {
		chatID = apiErr.MigrateToChatID
		chat, err = c.GetChat(ctx, chatID)
	}
	if err != nil {
		if errors.As(err, &apiErr) && (apiErr.Code == http.StatusBadRequest || apiErr.Code == http.StatusForbidden) {
			return chatID, "", fmt.Sprintf("@%s is not in the group", bot.Username), nil
		}
		return 0, "", "", err
	}
	m, err := c.GetChatMember(ctx, chatID, bot.ID)
	if err != nil {
		return 0, "", "", err
	}
	switch {
	case m.Status != "administrator":
		return chatID, chat.Title, fmt.Sprintf("make @%s an admin of %q", bot.Username, chat.Title), nil
	case !chat.IsForum:
		return chatID, chat.Title, fmt.Sprintf("turn on Topics in %q (tap its name → Edit → Topics)", chat.Title), nil
	case !m.CanManageTopics:
		return chatID, chat.Title, fmt.Sprintf(`give @%s the "Manage topics" admin right`, bot.Username), nil
	}
	return chatID, chat.Title, "", nil
}

// AddChannel creates a forum topic for the channel and saves it; the first channel becomes the
// default. For an existing channel it replaces a deleted topic and keeps the settings.
func AddChannel(ctx context.Context, cfg *config.Config, c *telegram.Client, name string) error {
	threadID, err := c.CreateForumTopic(ctx, cfg.GroupChatID, name)
	if err != nil {
		return err
	}
	ch := cfg.Channels[name]
	if ch == nil {
		ch = &config.Channel{MaxParallel: 1}
		cfg.Channels[name] = ch
	}
	ch.ThreadID = threadID
	if cfg.DefaultChannel == "" {
		cfg.DefaultChannel = name
	}
	if err := cfg.Save(); err != nil {
		return err
	}
	usage := "trackz -c " + name + " &lt;command&gt;"
	if cfg.DefaultChannel == name {
		usage = "trackz &lt;command&gt;"
	}
	err = c.SendMessage(ctx, cfg.GroupChatID, threadID,
		fmt.Sprintf("👋 Channel <b>%s</b> is ready. Jobs started with <code>%s</code> report here.", html.EscapeString(name), usage))
	if err != nil {
		return fmt.Errorf("channel %q was saved, but the welcome message failed: %w", name, err)
	}
	return nil
}

func isUnauthorized(err error) bool {
	var e *telegram.APIError
	return errors.As(err, &e) && e.Code == http.StatusUnauthorized
}
