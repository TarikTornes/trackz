// Package telegram is a minimal Telegram Bot API client covering only what trackz uses.
package telegram

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"os"
	"strings"
	"time"
)

const (
	maxAttempts    = 3
	requestTimeout = 15 * time.Second
	maxRetryAfter  = 30 // seconds; longer rate limits are not worth blocking for
)

type Client struct {
	token   string
	baseURL string
	http    *http.Client
	backoff time.Duration
}

// New creates a client. TRACKZ_API_URL overrides the API endpoint (tests, self-hosted Bot API server).
func New(token string) *Client {
	base := os.Getenv("TRACKZ_API_URL")
	if base == "" {
		base = "https://api.telegram.org"
	}
	return &Client{token: token, baseURL: base, http: &http.Client{}, backoff: time.Second}
}

type APIError struct {
	Method          string
	Code            int
	Description     string
	RetryAfter      int
	MigrateToChatID int64
}

func (e *APIError) Error() string {
	if e.Code == 0 {
		return fmt.Sprintf("telegram %s: %s", e.Method, e.Description)
	}
	return fmt.Sprintf("telegram %s: %s (%d)", e.Method, e.Description, e.Code)
}

// IsThreadNotFound reports whether the target forum topic was deleted.
func IsThreadNotFound(err error) bool {
	var e *APIError
	return errors.As(err, &e) && strings.Contains(strings.ToLower(e.Description), "thread not found")
}

type User struct {
	ID        int64  `json:"id"`
	FirstName string `json:"first_name"`
	Username  string `json:"username"`
}

type Chat struct {
	ID      int64  `json:"id"`
	Type    string `json:"type"`
	Title   string `json:"title"`
	IsForum bool   `json:"is_forum"`
}

type ChatMember struct {
	Status          string `json:"status"`
	CanManageTopics bool   `json:"can_manage_topics"`
}

type Update struct {
	UpdateID int64 `json:"update_id"`
	Message  *struct {
		Chat            Chat  `json:"chat"`
		MigrateToChatID int64 `json:"migrate_to_chat_id"`
	} `json:"message"`
	MyChatMember *struct {
		Chat          Chat       `json:"chat"`
		NewChatMember ChatMember `json:"new_chat_member"`
	} `json:"my_chat_member"`
}

func (c *Client) GetMe(ctx context.Context) (*User, error) {
	return get[User](ctx, c, "getMe", struct{}{})
}

// GetUpdates long-polls for pollSeconds, which must stay below requestTimeout.
func (c *Client) GetUpdates(ctx context.Context, offset int64, pollSeconds int) ([]Update, error) {
	u, err := get[[]Update](ctx, c, "getUpdates", map[string]any{
		"offset": offset, "timeout": pollSeconds, "allowed_updates": []string{"message", "my_chat_member"},
	})
	if err != nil {
		return nil, err
	}
	return *u, nil
}

func (c *Client) GetChat(ctx context.Context, chatID int64) (*Chat, error) {
	return get[Chat](ctx, c, "getChat", map[string]any{"chat_id": chatID})
}

func (c *Client) GetChatMember(ctx context.Context, chatID, userID int64) (*ChatMember, error) {
	return get[ChatMember](ctx, c, "getChatMember", map[string]any{"chat_id": chatID, "user_id": userID})
}

// CreateForumTopic returns the new topic's message_thread_id.
func (c *Client) CreateForumTopic(ctx context.Context, chatID int64, name string) (int64, error) {
	t, err := get[struct {
		ID int64 `json:"message_thread_id"`
	}](ctx, c, "createForumTopic", map[string]any{"chat_id": chatID, "name": name})
	if err != nil {
		return 0, err
	}
	return t.ID, nil
}

func (c *Client) DeleteForumTopic(ctx context.Context, chatID, threadID int64) error {
	return c.call(ctx, "deleteForumTopic", map[string]any{"chat_id": chatID, "message_thread_id": threadID}, nil)
}

// SendMessage sends HTML text; threadID 0 means the group's General topic.
func (c *Client) SendMessage(ctx context.Context, chatID, threadID int64, text string) error {
	p := map[string]any{"chat_id": chatID, "text": text, "parse_mode": "HTML",
		"link_preview_options": map[string]bool{"is_disabled": true}}
	if threadID != 0 {
		p["message_thread_id"] = threadID
	}
	return c.call(ctx, "sendMessage", p, nil)
}

func get[T any](ctx context.Context, c *Client, method string, params any) (*T, error) {
	var v T
	if err := c.call(ctx, method, params, &v); err != nil {
		return nil, err
	}
	return &v, nil
}

// call retries network errors, 5xx and 429 responses. A timed-out request may still have been
// delivered, so a retry can rarely duplicate a message; that beats losing a notification.
func (c *Client) call(ctx context.Context, method string, params, out any) error {
	body, err := json.Marshal(params)
	if err != nil {
		return err
	}
	for attempt := 1; ; attempt++ {
		err = c.do(ctx, method, body, out)
		delay, retry := c.retryDelay(err, attempt)
		if !retry || attempt == maxAttempts || ctx.Err() != nil {
			return err
		}
		select {
		case <-time.After(delay):
		case <-ctx.Done():
			return err
		}
	}
}

func (c *Client) retryDelay(err error, attempt int) (time.Duration, bool) {
	if err == nil {
		return 0, false
	}
	var e *APIError
	if !errors.As(err, &e) {
		return c.backoff << (attempt - 1), true // network error
	}
	if e.Code == http.StatusTooManyRequests && e.RetryAfter > 0 {
		return time.Duration(e.RetryAfter) * time.Second, e.RetryAfter <= maxRetryAfter
	}
	return c.backoff << (attempt - 1), e.Code == http.StatusTooManyRequests || e.Code >= 500
}

func (c *Client) do(ctx context.Context, method string, body []byte, out any) error {
	ctx, cancel := context.WithTimeout(ctx, requestTimeout)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.baseURL+"/bot"+c.token+"/"+method, bytes.NewReader(body))
	if err != nil {
		// Not wrapped (it would contain the token); an APIError with code 0 is not retried.
		return &APIError{Method: method, Description: "invalid API URL"}
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := c.http.Do(req)
	if err != nil {
		var ue *url.Error
		if errors.As(err, &ue) {
			err = ue.Err // drop the URL, it contains the token
		}
		return fmt.Errorf("telegram %s: %w", method, err)
	}
	defer resp.Body.Close()

	var r struct {
		OK          bool            `json:"ok"`
		Result      json.RawMessage `json:"result"`
		ErrorCode   int             `json:"error_code"`
		Description string          `json:"description"`
		Parameters  struct {
			RetryAfter      int   `json:"retry_after"`
			MigrateToChatID int64 `json:"migrate_to_chat_id"`
		} `json:"parameters"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&r); err != nil {
		return &APIError{Method: method, Code: resp.StatusCode, Description: "invalid response: " + resp.Status}
	}
	if !r.OK {
		return &APIError{method, r.ErrorCode, r.Description, r.Parameters.RetryAfter, r.Parameters.MigrateToChatID}
	}
	if out == nil {
		return nil
	}
	return json.Unmarshal(r.Result, out)
}
