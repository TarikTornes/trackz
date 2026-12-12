package telegram

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/TarikTornes/trackz/internal/telegram/telegramtest"
)

const token = "123456:SECRET-token"

func newClient(t *testing.T) *Client {
	t.Helper()
	c := New(token)
	c.backoff = time.Millisecond
	return c
}

func TestGetMe(t *testing.T) {
	fake := telegramtest.New(t)
	u, err := newClient(t).GetMe(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if u.Username != "trackz_test_bot" || u.ID != 1 {
		t.Fatalf("got %+v", u)
	}
	if n := len(fake.Calls("getMe")); n != 1 {
		t.Fatalf("getMe calls = %d, want 1", n)
	}
}

func TestSendMessageParams(t *testing.T) {
	tests := []struct {
		name       string
		threadID   int64
		wantThread any // nil = omitted
	}{
		{"general topic", 0, nil},
		{"forum topic", 42, float64(42)},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			fake := telegramtest.New(t)
			if err := newClient(t).SendMessage(context.Background(), -100123, tt.threadID, "<b>hi</b>"); err != nil {
				t.Fatal(err)
			}
			calls := fake.Calls("sendMessage")
			if len(calls) != 1 {
				t.Fatalf("sendMessage calls = %d, want 1", len(calls))
			}
			p := calls[0].Params
			if p["chat_id"] != float64(-100123) || p["text"] != "<b>hi</b>" || p["parse_mode"] != "HTML" {
				t.Errorf("params = %v", p)
			}
			if lp, _ := p["link_preview_options"].(map[string]any); lp["is_disabled"] != true {
				t.Errorf("link_preview_options = %v, want is_disabled=true", p["link_preview_options"])
			}
			if _, ok := p["disable_web_page_preview"]; ok {
				t.Error("deprecated disable_web_page_preview is still sent")
			}
			if got, ok := p["message_thread_id"]; got != tt.wantThread || ok != (tt.wantThread != nil) {
				t.Errorf("message_thread_id = %v (present %v), want %v", got, ok, tt.wantThread)
			}
		})
	}
}

// failN makes the first n calls fail with e, then lets calls succeed.
func failN(fake *telegramtest.Server, n int, e telegramtest.Error) {
	var count atomic.Int32
	fake.Handle = func(string, map[string]any) (any, *telegramtest.Error) {
		if int(count.Add(1)) <= n {
			return nil, &e
		}
		return nil, nil
	}
}

func TestRetry(t *testing.T) {
	tests := []struct {
		name      string
		failures  int
		err       telegramtest.Error
		wantCalls int
		wantErr   bool
	}{
		{"500 then success", 1, telegramtest.Error{Code: 500, Description: "Internal"}, 2, false},
		{"429 without retry_after", 2, telegramtest.Error{Code: 429, Description: "Too Many Requests"}, 3, false},
		{"400 not retried", 5, telegramtest.Error{Code: 400, Description: "Bad Request"}, 1, true},
		{"401 not retried", 5, telegramtest.Error{Code: 401, Description: "Unauthorized"}, 1, true},
		{"gives up after 3 attempts", 5, telegramtest.Error{Code: 502, Description: "Bad Gateway"}, 3, true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			fake := telegramtest.New(t)
			failN(fake, tt.failures, tt.err)
			err := newClient(t).SendMessage(context.Background(), 1, 0, "x")
			if (err != nil) != tt.wantErr {
				t.Fatalf("err = %v, wantErr %v", err, tt.wantErr)
			}
			if n := len(fake.Calls("sendMessage")); n != tt.wantCalls {
				t.Fatalf("calls = %d, want %d", n, tt.wantCalls)
			}
			var apiErr *APIError
			if tt.wantErr && (!errors.As(err, &apiErr) || apiErr.Code != tt.err.Code || apiErr.Method != "sendMessage") {
				t.Fatalf("err = %#v, want *APIError with code %d", err, tt.err.Code)
			}
		})
	}
}

func TestRetryAfter(t *testing.T) {
	fake := telegramtest.New(t)
	failN(fake, 1, telegramtest.Error{Code: 429, Description: "Too Many Requests: retry after 1", RetryAfter: 1})
	start := time.Now()
	if err := newClient(t).SendMessage(context.Background(), 1, 0, "x"); err != nil {
		t.Fatal(err)
	}
	if d := time.Since(start); d < time.Second {
		t.Errorf("retried after %v, want >= retry_after (1s)", d)
	}
	if n := len(fake.Calls("sendMessage")); n != 2 {
		t.Fatalf("calls = %d, want 2", n)
	}
}

func TestLongRetryAfterNotRetried(t *testing.T) {
	fake := telegramtest.New(t)
	failN(fake, 5, telegramtest.Error{Code: 429, Description: "Too Many Requests", RetryAfter: 31})
	start := time.Now()
	var e *APIError
	if err := newClient(t).SendMessage(context.Background(), 1, 0, "x"); !errors.As(err, &e) || e.RetryAfter != 31 {
		t.Fatalf("err = %#v, want APIError with RetryAfter 31", err)
	}
	if n := len(fake.Calls("sendMessage")); n != 1 || time.Since(start) > 5*time.Second {
		t.Fatalf("calls = %d after %v, want 1 immediate call", n, time.Since(start))
	}
}

func TestFakeErrorCodeZeroIs400(t *testing.T) {
	fake := telegramtest.New(t)
	fake.Handle = func(string, map[string]any) (any, *telegramtest.Error) {
		return nil, &telegramtest.Error{Description: "Bad Request: chat not found"}
	}
	var e *APIError
	if err := newClient(t).SendMessage(context.Background(), 1, 0, "x"); !errors.As(err, &e) || e.Code != 400 {
		t.Fatalf("err = %#v, want code 400", err)
	}
	if n := len(fake.Calls("sendMessage")); n != 1 {
		t.Fatalf("calls = %d, want 1 (400 is not retried)", n)
	}
}

func TestAPIErrorString(t *testing.T) {
	tests := []struct {
		err  APIError
		want string
	}{
		{APIError{Method: "getMe", Code: 401, Description: "Unauthorized"}, "telegram getMe: Unauthorized (401)"},
		{APIError{Method: "getMe", Description: "invalid response"}, "telegram getMe: invalid response"},
	}
	for _, tt := range tests {
		if got := tt.err.Error(); got != tt.want {
			t.Errorf("Error() = %q, want %q", got, tt.want)
		}
	}
}

func TestRetryStopsOnContextCancel(t *testing.T) {
	fake := telegramtest.New(t)
	failN(fake, 5, telegramtest.Error{Code: 500, Description: "Internal"})
	c := newClient(t)
	c.backoff = time.Hour
	ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
	defer cancel()
	if err := c.SendMessage(ctx, 1, 0, "x"); err == nil {
		t.Fatal("want error")
	}
	if n := len(fake.Calls("sendMessage")); n != 1 {
		t.Fatalf("calls = %d, want 1", n)
	}
}

func TestMigrateToChatID(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(400)
		w.Write([]byte(`{"ok":false,"error_code":400,"description":"Bad Request: group chat was upgraded to a supergroup chat","parameters":{"migrate_to_chat_id":-100999}}`))
	}))
	defer srv.Close()
	t.Setenv("TRACKZ_API_URL", srv.URL)
	var e *APIError
	if err := newClient(t).SendMessage(context.Background(), 1, 0, "x"); !errors.As(err, &e) || e.MigrateToChatID != -100999 {
		t.Fatalf("err = %#v, want MigrateToChatID -100999", err)
	}
}

func TestInvalidResponse(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, "<html>bad gateway</html>", http.StatusBadGateway)
	}))
	defer srv.Close()
	t.Setenv("TRACKZ_API_URL", srv.URL)
	var e *APIError
	if err := newClient(t).SendMessage(context.Background(), 1, 0, "x"); !errors.As(err, &e) || e.Code != 502 {
		t.Fatalf("err = %#v, want APIError with code 502", err)
	}
}

func TestIsThreadNotFound(t *testing.T) {
	tests := []struct {
		err  error
		want bool
	}{
		{&APIError{Code: 400, Description: "Bad Request: message thread not found"}, true},
		{&APIError{Code: 400, Description: "Bad Request: Message Thread Not Found"}, true},
		{&APIError{Code: 400, Description: "Bad Request: chat not found"}, false},
		{errors.New("thread not found"), false},
		{nil, false},
	}
	for _, tt := range tests {
		if got := IsThreadNotFound(tt.err); got != tt.want {
			t.Errorf("IsThreadNotFound(%v) = %v, want %v", tt.err, got, tt.want)
		}
	}

	fake := telegramtest.New(t)
	fake.Handle = func(string, map[string]any) (any, *telegramtest.Error) {
		return nil, &telegramtest.Error{Code: 400, Description: "Bad Request: message thread not found"}
	}
	if err := newClient(t).SendMessage(context.Background(), 1, 9, "x"); !IsThreadNotFound(err) {
		t.Fatalf("err = %v, want thread not found", err)
	}
}

func TestNetworkErrorHidesToken(t *testing.T) {
	srv := httptest.NewServer(http.NotFoundHandler())
	srv.Close() // connections are now refused
	t.Setenv("TRACKZ_API_URL", srv.URL)
	_, err := newClient(t).GetMe(context.Background())
	if err == nil {
		t.Fatal("want network error")
	}
	if strings.Contains(err.Error(), "SECRET") || strings.Contains(err.Error(), "123456") {
		t.Fatalf("error leaks the token: %v", err)
	}
}

func TestInvalidURLHidesToken(t *testing.T) {
	t.Setenv("TRACKZ_API_URL", "http://bad host\x7f")
	_, err := newClient(t).GetMe(context.Background())
	if err == nil || strings.Contains(err.Error(), "SECRET") {
		t.Fatalf("err = %v, want error without token", err)
	}
}

// respond makes the fake answer each method with a fixed result.
func respond(fake *telegramtest.Server, results map[string]any) {
	fake.Handle = func(method string, _ map[string]any) (any, *telegramtest.Error) { return results[method], nil }
}

func TestGroupMethods(t *testing.T) {
	fake := telegramtest.New(t)
	respond(fake, map[string]any{
		"getUpdates": []any{
			map[string]any{"update_id": 7, "my_chat_member": map[string]any{
				"chat":            map[string]any{"id": -100555, "type": "supergroup", "title": "Lab", "is_forum": true},
				"new_chat_member": map[string]any{"status": "administrator", "can_manage_topics": true},
			}},
			map[string]any{"update_id": 8, "message": map[string]any{
				"chat": map[string]any{"id": -5, "type": "group"}, "migrate_to_chat_id": -100555,
			}},
		},
		"getChat":          map[string]any{"id": -100555, "type": "supergroup", "title": "Lab", "is_forum": true},
		"getChatMember":    map[string]any{"status": "administrator", "can_manage_topics": true},
		"createForumTopic": map[string]any{"message_thread_id": 99, "name": "ml"},
	})
	c, ctx := newClient(t), context.Background()

	updates, err := c.GetUpdates(ctx, 5, 10)
	if err != nil {
		t.Fatal(err)
	}
	if len(updates) != 2 || updates[0].UpdateID != 7 || updates[0].MyChatMember == nil ||
		updates[0].MyChatMember.Chat != (Chat{ID: -100555, Type: "supergroup", Title: "Lab", IsForum: true}) ||
		updates[0].MyChatMember.NewChatMember != (ChatMember{Status: "administrator", CanManageTopics: true}) ||
		updates[1].Message == nil || updates[1].Message.MigrateToChatID != -100555 || updates[1].MyChatMember != nil {
		t.Fatalf("updates decoded wrong: %+v", updates)
	}

	chat, err := c.GetChat(ctx, -100555)
	if err != nil || *chat != (Chat{ID: -100555, Type: "supergroup", Title: "Lab", IsForum: true}) {
		t.Fatalf("GetChat = %+v, %v", chat, err)
	}
	m, err := c.GetChatMember(ctx, -100555, 1)
	if err != nil || *m != (ChatMember{Status: "administrator", CanManageTopics: true}) {
		t.Fatalf("GetChatMember = %+v, %v", m, err)
	}
	id, err := c.CreateForumTopic(ctx, -100555, "ml")
	if err != nil || id != 99 {
		t.Fatalf("CreateForumTopic = %d, %v", id, err)
	}
	if err := c.DeleteForumTopic(ctx, -100555, 99); err != nil {
		t.Fatal(err)
	}

	wantParams := map[string]string{
		"getUpdates":       `map[allowed_updates:[message my_chat_member] offset:5 timeout:10]`,
		"getChat":          `map[chat_id:-100555]`,
		"getChatMember":    `map[chat_id:-100555 user_id:1]`,
		"createForumTopic": `map[chat_id:-100555 name:ml]`,
		"deleteForumTopic": `map[chat_id:-100555 message_thread_id:99]`,
	}
	for method, want := range wantParams {
		calls := fake.Calls(method)
		if len(calls) != 1 {
			t.Errorf("%s: %d calls, want 1", method, len(calls))
			continue
		}
		if got := fmt.Sprint(calls[0].Params); got != want {
			t.Errorf("%s params = %s, want %s", method, got, want)
		}
	}
}
