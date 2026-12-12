package setup

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/TarikTornes/trackz/internal/config"
	"github.com/TarikTornes/trackz/internal/telegram"
	"github.com/TarikTornes/trackz/internal/telegram/telegramtest"
)

var bot = &telegram.User{ID: 1, Username: "trackz_test_bot"}

func TestGroupFrom(t *testing.T) {
	member := func(chatType, status string) string {
		return `{"update_id":1,"my_chat_member":{"chat":{"id":-100,"type":"` + chatType + `"},"new_chat_member":{"status":"` + status + `"}}}`
	}
	tests := []struct {
		name, update string
		want         int64
	}{
		{"admin in supergroup", member("supergroup", "administrator"), -100},
		{"member in group", member("group", "member"), -100},
		{"left", member("supergroup", "left"), 0},
		{"kicked", member("supergroup", "kicked"), 0},
		{"private chat", member("private", "member"), 0},
		{"channel", member("channel", "administrator"), 0},
		{"group message", `{"update_id":1,"message":{"chat":{"id":-5,"type":"group"}}}`, 0},
		{"migration wins", `{"update_id":1,"message":{"chat":{"id":-5,"type":"group"},"migrate_to_chat_id":-100777}}`, -100777},
		{"private message", `{"update_id":1,"message":{"chat":{"id":42,"type":"private"}}}`, 0},
		{"empty", `{"update_id":1}`, 0},
	}
	for _, tt := range tests {
		var u telegram.Update
		if err := json.Unmarshal([]byte(tt.update), &u); err != nil {
			t.Fatal(err)
		}
		if got := groupFrom(u); got != tt.want {
			t.Errorf("%s: groupFrom = %d, want %d", tt.name, got, tt.want)
		}
	}
}

func TestCheckGroup(t *testing.T) {
	type obj = map[string]any
	forum := obj{"id": -100, "type": "supergroup", "title": "Lab", "is_forum": true}
	admin := obj{"status": "administrator", "can_manage_topics": true}
	tests := []struct {
		name        string
		chat        any
		chatErr     *telegramtest.Error
		member      any
		wantTitle   string
		wantProblem string
		wantErr     bool
	}{
		{name: "ready", chat: forum, member: admin, wantTitle: "Lab"},
		{name: "not admin wins over not forum", chat: obj{"id": -100, "title": "Lab"}, member: obj{"status": "member"},
			wantTitle: "Lab", wantProblem: `make @trackz_test_bot an admin of "Lab"`},
		{name: "not forum", chat: obj{"id": -100, "title": "Lab"}, member: admin, wantTitle: "Lab", wantProblem: "turn on Topics"},
		{name: "no manage topics", chat: forum, member: obj{"status": "administrator"}, wantTitle: "Lab", wantProblem: `"Manage topics"`},
		{name: "403", chatErr: &telegramtest.Error{Code: 403, Description: "Forbidden: bot was kicked"}, wantProblem: "is not in the group"},
		{name: "400", chatErr: &telegramtest.Error{Code: 400, Description: "Bad Request: chat not found"}, wantProblem: "is not in the group"},
		{name: "401 is an error", chatErr: &telegramtest.Error{Code: 401, Description: "Unauthorized"}, wantErr: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			fake := telegramtest.New(t)
			fake.Handle = func(method string, _ map[string]any) (any, *telegramtest.Error) {
				if method == "getChat" {
					return tt.chat, tt.chatErr
				}
				return tt.member, nil
			}
			id, title, problem, err := checkGroup(context.Background(), telegram.New("1:x"), -100, bot)
			if tt.wantErr {
				if err == nil {
					t.Fatal("want error")
				}
				return
			}
			if err != nil || id != -100 || title != tt.wantTitle ||
				(tt.wantProblem == "") != (problem == "") || !strings.Contains(problem, tt.wantProblem) {
				t.Fatalf("got (%d, %q, %q, %v), want (-100, %q, problem containing %q)", id, title, problem, err, tt.wantTitle, tt.wantProblem)
			}
		})
	}
}

func TestCheckGroupMigrated(t *testing.T) {
	var chatIDs []float64
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var p map[string]any
		json.NewDecoder(r.Body).Decode(&p)
		switch {
		case strings.HasSuffix(r.URL.Path, "/getChat") && p["chat_id"] == float64(-5):
			chatIDs = append(chatIDs, -5)
			w.WriteHeader(400)
			w.Write([]byte(`{"ok":false,"error_code":400,"description":"Bad Request: group chat was upgraded to a supergroup chat","parameters":{"migrate_to_chat_id":-100777}}`))
		case strings.HasSuffix(r.URL.Path, "/getChat"):
			chatIDs = append(chatIDs, p["chat_id"].(float64))
			w.Write([]byte(`{"ok":true,"result":{"id":-100777,"type":"supergroup","title":"Lab","is_forum":true}}`))
		default:
			if p["chat_id"] != float64(-100777) {
				t.Errorf("getChatMember chat_id = %v, want the migrated id", p["chat_id"])
			}
			w.Write([]byte(`{"ok":true,"result":{"status":"administrator","can_manage_topics":true}}`))
		}
	}))
	defer srv.Close()
	t.Setenv("TRACKZ_API_URL", srv.URL)

	id, title, problem, err := checkGroup(context.Background(), telegram.New("1:x"), -5, bot)
	if err != nil || id != -100777 || title != "Lab" || problem != "" {
		t.Fatalf("got (%d, %q, %q, %v), want (-100777, Lab, no problem)", id, title, problem, err)
	}
	if len(chatIDs) != 2 || chatIDs[1] != -100777 {
		t.Fatalf("getChat chat ids = %v", chatIDs)
	}
}

// topicFake numbers created topics 10, 11, ...
func topicFake(t *testing.T) *telegramtest.Server {
	fake := isolate(t)
	next := 10
	fake.Handle = func(method string, _ map[string]any) (any, *telegramtest.Error) {
		if method == "createForumTopic" {
			next++
			return map[string]any{"message_thread_id": next - 1}, nil
		}
		return nil, nil
	}
	return fake
}

func TestAddChannel(t *testing.T) {
	fake := topicFake(t)
	cfg := &config.Config{GroupChatID: -100, Channels: map[string]*config.Channel{}}
	c := telegram.New("1:x")
	for _, name := range []string{"ml", "gpu"} {
		if err := AddChannel(context.Background(), cfg, c, name); err != nil {
			t.Fatal(err)
		}
	}

	saved, err := config.Load()
	if err != nil {
		t.Fatal(err)
	}
	if saved.DefaultChannel != "ml" || *saved.Channels["ml"] != (config.Channel{ThreadID: 10, MaxParallel: 1}) ||
		*saved.Channels["gpu"] != (config.Channel{ThreadID: 11, MaxParallel: 1}) {
		t.Fatalf("saved config = %+v ml=%+v gpu=%+v", saved, saved.Channels["ml"], saved.Channels["gpu"])
	}
	for _, c := range fake.Calls("createForumTopic") {
		if c.Params["chat_id"] != float64(-100) {
			t.Errorf("createForumTopic params = %v", c.Params)
		}
	}
	msgs := fake.Calls("sendMessage")
	if len(msgs) != 2 {
		t.Fatalf("sendMessage calls = %d, want 2", len(msgs))
	}
	for i, want := range []struct {
		thread float64
		usage  string
	}{{10, "<code>trackz &lt;command&gt;</code>"}, {11, "<code>trackz -c gpu &lt;command&gt;</code>"}} {
		p := msgs[i].Params
		if p["message_thread_id"] != want.thread || !strings.Contains(p["text"].(string), want.usage) {
			t.Errorf("welcome %d: params = %v, want thread %v and %q", i, p, want.thread, want.usage)
		}
	}
}

func TestSaveGroup(t *testing.T) {
	tests := []struct {
		name        string
		from, to    int64
		wantCreated int
	}{
		{"same group", -100, -100, 0},
		{"first group", 0, -200, 0},
		{"moved", -100, -200, 2},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			fake := topicFake(t)
			cfg := &config.Config{GroupChatID: tt.from, DefaultChannel: "a",
				Channels: map[string]*config.Channel{"a": {ThreadID: 1, MaxParallel: 3}, "b": {ThreadID: 2, MaxParallel: 1}}}
			if err := saveGroup(context.Background(), cfg, telegram.New("1:x"), tt.to, "New"); err != nil {
				t.Fatal(err)
			}
			saved, err := config.Load()
			if err != nil {
				t.Fatal(err)
			}
			if saved.GroupChatID != tt.to || saved.GroupTitle != "New" || saved.Channels["a"].MaxParallel != 3 {
				t.Fatalf("saved = %+v", saved)
			}
			created := fake.Calls("createForumTopic")
			if len(created) != tt.wantCreated {
				t.Fatalf("createForumTopic calls = %d, want %d", len(created), tt.wantCreated)
			}
			threads := map[int64]bool{}
			for _, c := range created {
				if c.Params["chat_id"] != float64(tt.to) {
					t.Errorf("topic created in chat %v, want %d", c.Params["chat_id"], tt.to)
				}
				threads[saved.Channels[c.Params["name"].(string)].ThreadID] = true
			}
			if tt.wantCreated > 0 && (!threads[10] || !threads[11]) {
				t.Errorf("channels not updated with new thread ids: a=%d b=%d", saved.Channels["a"].ThreadID, saved.Channels["b"].ThreadID)
			}
		})
	}
}

func TestAddChannelExistingKeepsSettings(t *testing.T) {
	fake := topicFake(t)
	cfg := &config.Config{GroupChatID: -100, DefaultChannel: "ml",
		Channels: map[string]*config.Channel{"ml": {ThreadID: 5, MaxParallel: 4}}}
	if err := AddChannel(context.Background(), cfg, telegram.New("1:x"), "ml"); err != nil {
		t.Fatal(err)
	}
	saved, err := config.Load()
	if err != nil {
		t.Fatal(err)
	}
	if saved.DefaultChannel != "ml" || *saved.Channels["ml"] != (config.Channel{ThreadID: 10, MaxParallel: 4}) {
		t.Fatalf("saved = %+v, ml = %+v; want new thread 10 and max_parallel 4 kept", saved, saved.Channels["ml"])
	}
	if msgs := fake.Calls("sendMessage"); len(msgs) != 1 || msgs[0].Params["message_thread_id"] != float64(10) {
		t.Fatalf("welcome messages = %v", msgs)
	}
}

func TestAddChannelWelcomeFails(t *testing.T) {
	fake := isolate(t)
	fake.Handle = func(method string, _ map[string]any) (any, *telegramtest.Error) {
		switch method {
		case "createForumTopic":
			return map[string]any{"message_thread_id": 10}, nil
		case "sendMessage":
			return nil, &telegramtest.Error{Code: 403, Description: "Forbidden: not enough rights"}
		}
		return nil, nil
	}
	cfg := &config.Config{GroupChatID: -100, Channels: map[string]*config.Channel{}}
	err := AddChannel(context.Background(), cfg, telegram.New("1:x"), "x")
	if err == nil || !strings.Contains(err.Error(), `channel "x" was saved, but the welcome message failed`) ||
		!strings.Contains(err.Error(), "not enough rights") {
		t.Fatalf("err = %v", err)
	}
	if saved, err := config.Load(); err != nil || saved.Channels["x"] == nil || saved.Channels["x"].ThreadID != 10 {
		t.Fatalf("channel not saved: %+v, %v", saved, err)
	}
}

func TestWaitForGroupMigration(t *testing.T) {
	fake := isolate(t)
	fake.Handle = func(method string, p map[string]any) (any, *telegramtest.Error) {
		switch method {
		case "getUpdates":
			if p["offset"] == float64(-1) {
				return []any{}, nil
			}
			return []any{map[string]any{"update_id": 9, "message": map[string]any{
				"chat": map[string]any{"id": -5, "type": "group"}, "migrate_to_chat_id": -100777,
			}}}, nil
		case "getChat":
			return map[string]any{"id": p["chat_id"], "type": "supergroup", "title": "Lab", "is_forum": true}, nil
		case "getChatMember":
			return map[string]any{"status": "administrator", "can_manage_topics": true}, nil
		}
		return nil, nil
	}
	id, title, err := waitForGroup(context.Background(), telegram.New("1:x"), bot, 0)
	if err != nil || id != -100777 || title != "Lab" {
		t.Fatalf("got (%d, %q, %v), want (-100777, Lab)", id, title, err)
	}
	for _, c := range fake.Calls("getChat") {
		if c.Params["chat_id"] != float64(-100777) {
			t.Errorf("getChat on %v, want only the migrated id", c.Params["chat_id"])
		}
	}
	if u := fake.Calls("getUpdates"); len(u) != 2 || u[1].Params["offset"] != float64(0) || u[1].Params["timeout"] != float64(10) {
		t.Errorf("getUpdates calls = %v", u)
	}
}
