package cli

import (
	"bytes"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/TarikTornes/trackz/internal/config"
	"github.com/TarikTornes/trackz/internal/telegram/telegramtest"
)

const groupID = -100555

// fakeTelegram simulates a user who adds the bot to the forum group "Lab" while setup waits.
// The first getUpdates (skipping old updates) returns an update from an earlier, unrelated group.
// Created topics are numbered 11, 12, ... override, if not nil, answers first (nil, nil = fall through).
func fakeTelegram(e *env, override func(method string, p map[string]any) (any, *telegramtest.Error)) {
	var mu sync.Mutex
	nextTopic := 11
	member := func(id int64, chatType string) map[string]any {
		return map[string]any{
			"chat":            map[string]any{"id": id, "type": chatType, "title": "x"},
			"new_chat_member": map[string]any{"status": "administrator"},
		}
	}
	e.fake.Handle = func(method string, p map[string]any) (any, *telegramtest.Error) {
		if override != nil {
			if res, err := override(method, p); res != nil || err != nil {
				return res, err
			}
		}
		switch method {
		case "getUpdates":
			if p["offset"] == float64(-1) {
				return []any{map[string]any{"update_id": 3, "my_chat_member": member(-100999, "supergroup")}}, nil
			}
			if p["offset"] == float64(4) {
				return []any{map[string]any{"update_id": 4, "my_chat_member": member(groupID, "supergroup")}}, nil
			}
			return []any{}, nil
		case "getChat":
			return map[string]any{"id": p["chat_id"], "type": "supergroup", "title": "Lab", "is_forum": true}, nil
		case "getChatMember":
			return map[string]any{"status": "administrator", "can_manage_topics": true}, nil
		case "createForumTopic":
			mu.Lock()
			defer mu.Unlock()
			nextTopic++
			return map[string]any{"message_thread_id": nextTopic - 1}, nil
		}
		return nil, nil
	}
}

// loadConfig reads the config the binary wrote.
func (e *env) loadConfig() *config.Config {
	e.t.Helper()
	e.t.Setenv("TRACKZ_CONFIG", filepath.Join(e.dir, "config.toml"))
	cfg, err := config.Load()
	if err != nil {
		e.t.Fatal(err)
	}
	return cfg
}

// mustRun runs trackz and fails the test unless it exits with wantCode and stdout+stderr contain want.
func (e *env) mustRun(stdin string, wantCode int, want string, args ...string) string {
	e.t.Helper()
	out, errOut, code := e.run(stdin, args...)
	if code != wantCode || !strings.Contains(out+errOut, want) {
		e.t.Fatalf("trackz %v: exit %d, stdout %q, stderr %q; want exit %d and output containing %q",
			args, code, out, errOut, wantCode, want)
	}
	return out
}

func TestE2ESetup(t *testing.T) {
	e := newEnv(t)
	fakeTelegram(e, nil)

	e.mustRun("123:secret\n", 0, "Setup complete", "setup")
	cfg := e.loadConfig()
	if cfg.GroupChatID != groupID || cfg.GroupTitle != "Lab" || cfg.BotUsername != "trackz_test_bot" ||
		cfg.DefaultChannel != "default" || cfg.Channels["default"] == nil || cfg.Channels["default"].ThreadID != 11 {
		t.Fatalf("config after setup = %+v, channels %v", cfg, cfg.Channels)
	}
	t.Setenv("XDG_DATA_HOME", filepath.Join(e.dir, "data"))
	if tok, err := config.Token(); err != nil || tok != "123:secret" {
		t.Fatalf("token = %q, %v", tok, err)
	}
	updates := e.fake.Calls("getUpdates")
	if len(updates) < 2 || updates[0].Params["timeout"] != float64(0) || updates[1].Params["offset"] != float64(4) {
		t.Fatalf("getUpdates calls = %v, want a skip call then offset 4", updates)
	}
	msgs := e.fake.Calls("sendMessage")
	last := msgs[len(msgs)-1].Params
	if _, hasThread := last["message_thread_id"]; last["text"] != "✅ trackz connected" || hasThread || last["chat_id"] != float64(groupID) {
		t.Fatalf("last message = %v, want '✅ trackz connected' to the General topic", last)
	}

	// A second run only verifies, and sends nothing.
	nUpdates, nTopics, nMsgs := len(updates), len(e.fake.Calls("createForumTopic")), len(msgs)
	e.mustRun("", 0, `Using group "Lab"`, "setup")
	if len(e.fake.Calls("getUpdates")) != nUpdates || len(e.fake.Calls("createForumTopic")) != nTopics ||
		len(e.fake.Calls("sendMessage")) != nMsgs {
		t.Fatal("re-running setup polled updates, created topics or sent messages")
	}

	// Channels.
	e.mustRun("", 0, "ml: max parallel 2\n", "setup", "channel", "ml", "--max-parallel", "2")
	e.mustRun("", 0, "ml: max parallel 2, default", "setup", "channel", "ml", "--default")
	e.mustRun("", 1, "--max-parallel must be at least 1", "setup", "channel", "ml", "--max-parallel", "0")
	e.mustRun("", 1, "invalid channel name", "setup", "channel", "Bad Name")
	e.mustRun("", 0, `Created topic for channel "ml"`, "setup", "channel", "ml", "--recreate")
	cfg = e.loadConfig()
	if cfg.DefaultChannel != "ml" || cfg.Channels["ml"].ThreadID != 13 || cfg.Channels["ml"].MaxParallel != 2 {
		t.Fatalf("ml after --recreate = %+v, default %q; want thread 13, settings kept", cfg.Channels["ml"], cfg.DefaultChannel)
	}

	out := e.mustRun("", 0, `Group "Lab" · bot @trackz_test_bot`, "channels")
	lines := strings.Split(out, "\n")
	if strings.Join(strings.Fields(lines[0]), " ") != "CHANNEL DEFAULT MAX PARALLEL RUNNING QUEUED" ||
		strings.Join(strings.Fields(lines[1]), " ") != "default 1 0 0" ||
		strings.Join(strings.Fields(lines[2]), " ") != "ml ✓ 2 0 0" {
		t.Fatalf("channels output:\n%s", out)
	}

	// Removing.
	e.mustRun("y\n", 1, "is the default channel", "channels", "rm", "ml")
	e.mustRun("", 0, "default: max parallel 1, default", "setup", "channel", "default", "--default")
	e.mustRun("n\n", 0, `Removed channel "ml"`, "channels", "rm", "ml")
	if n := len(e.fake.Calls("deleteForumTopic")); n != 0 {
		t.Fatalf("answering n deleted the topic (%d calls)", n)
	}
	if _, ok := e.loadConfig().Channels["ml"]; ok {
		t.Fatal("ml still in config")
	}
	e.mustRun("", 0, `Created topic for channel "gpu"`, "setup", "channel", "gpu")
	e.mustRun("y\n", 0, `Removed channel "gpu"`, "channels", "rm", "gpu")
	del := e.fake.Calls("deleteForumTopic")
	if len(del) != 1 || del[0].Params["message_thread_id"] != float64(14) || del[0].Params["chat_id"] != float64(groupID) {
		t.Fatalf("deleteForumTopic calls = %v, want thread 14", del)
	}
	e.mustRun("", 1, "unknown channel", "channels", "rm", "gpu")
}

func TestE2EChannelRmTopicAlreadyDeleted(t *testing.T) {
	e := newEnv(t)
	e.writeConfig(testConfig)
	e.mustRun("1:x\n", 0, "saved", "token", "set")
	e.fake.Handle = func(method string, _ map[string]any) (any, *telegramtest.Error) {
		if method == "deleteForumTopic" {
			return nil, &telegramtest.Error{Code: 400, Description: "Bad Request: message thread not found"}
		}
		return nil, nil
	}
	e.mustRun("yes\n", 0, `Removed channel "misc"`, "channels", "rm", "misc")
}

func TestE2ESetupChannelRunsWizardFirst(t *testing.T) {
	e := newEnv(t)
	fakeTelegram(e, nil)
	e.mustRun("123:secret\n", 0, "ml: max parallel 1\n", "setup", "channel", "ml")
	cfg := e.loadConfig()
	if cfg.GroupChatID != groupID || cfg.DefaultChannel != "default" || cfg.Channels["ml"] == nil || cfg.Channels["default"] == nil {
		t.Fatalf("config = %+v, channels %v", cfg, cfg.Channels)
	}
}

func TestE2ENotSetUp(t *testing.T) {
	e := newEnv(t)
	for _, args := range [][]string{{"channels"}, {"channels", "rm", "x"}} {
		e.mustRun("", 1, "trackz setup", args...)
	}
}

const labConfig = `
group_chat_id = -100555
default_channel = "default"

[channels.default]
thread_id = 11
max_parallel = 1
`

func (e *env) writeToken(token string) {
	e.t.Helper()
	path := filepath.Join(e.dir, "data", "trackz", "token")
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		e.t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(token+"\n"), 0o600); err != nil {
		e.t.Fatal(err)
	}
}

func TestE2ESetupWaitsForTopics(t *testing.T) {
	e := newEnv(t)
	e.writeConfig(labConfig)
	e.writeToken("1:x")
	var getChats atomic.Int32
	fakeTelegram(e, func(method string, p map[string]any) (any, *telegramtest.Error) {
		switch method {
		case "getUpdates":
			return []any{}, nil // enabling Topics produces no update
		case "getChat": // Topics are turned on while setup waits
			return map[string]any{"id": groupID, "type": "supergroup", "title": "Lab", "is_forum": getChats.Add(1) >= 3}, nil
		}
		return nil, nil
	})

	e.mustRun("", 0, "Setup complete", "setup")
	if getChats.Load() != 3 || len(e.fake.Calls("createForumTopic")) != 0 {
		t.Fatalf("getChat calls = %d, createForumTopic calls = %d", getChats.Load(), len(e.fake.Calls("createForumTopic")))
	}
	msgs := e.fake.Calls("sendMessage")
	if len(msgs) != 1 || msgs[0].Params["text"] != "✅ trackz connected" {
		t.Fatalf("sendMessage calls = %v, want one '✅ trackz connected'", msgs)
	}
}

func TestE2ESetupRevokedToken(t *testing.T) {
	e := newEnv(t)
	e.writeConfig(labConfig)
	fakeTelegram(e, nil)
	// Requests carry the token in the path, which the Handle hook cannot see: put a proxy in front.
	var mu sync.Mutex
	var paths []string
	proxy := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		paths = append(paths, r.URL.Path)
		mu.Unlock()
		if strings.HasPrefix(r.URL.Path, "/botold:revoked/") {
			w.WriteHeader(401)
			w.Write([]byte(`{"ok":false,"error_code":401,"description":"Unauthorized"}`))
			return
		}
		e.fake.Config.Handler.ServeHTTP(w, r)
	}))
	t.Cleanup(proxy.Close)
	e.extraEnv = []string{"TRACKZ_BOT_TOKEN=old:revoked", "TRACKZ_API_URL=" + proxy.URL} // later entries win

	out := e.mustRun("new:token\n", 0, "no longer works", "setup")
	if !strings.Contains(out, "TRACKZ_BOT_TOKEN is set") || !strings.Contains(out, "Setup complete") {
		t.Fatalf("stdout = %q, want the TRACKZ_BOT_TOKEN note", out)
	}
	t.Setenv("XDG_DATA_HOME", filepath.Join(e.dir, "data"))
	t.Setenv("TRACKZ_BOT_TOKEN", "")
	if tok, err := config.Token(); err != nil || tok != "new:token" {
		t.Fatalf("saved token = %q, %v", tok, err)
	}
	mu.Lock()
	defer mu.Unlock()
	if len(paths) < 2 || paths[0] != "/botold:revoked/getMe" {
		t.Fatalf("paths = %v, want getMe with the old token first", paths)
	}
	for _, p := range paths[1:] {
		if !strings.HasPrefix(p, "/botnew:token/") {
			t.Errorf("request %s does not use the new token", p)
		}
	}
	if n := len(e.fake.Calls("sendMessage")); n != 0 {
		t.Errorf("sendMessage calls = %d, want 0 (group unchanged)", n)
	}
}

func TestE2ESetupInterrupted(t *testing.T) {
	e := newEnv(t)
	e.writeToken("1:x")
	e.fake.Handle = func(method string, _ map[string]any) (any, *telegramtest.Error) {
		if method == "getUpdates" {
			time.Sleep(20 * time.Millisecond) // stand-in for the long poll
			return []any{}, nil
		}
		return nil, nil
	}
	cmd, stdout, stderr := e.command("", "setup")
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	for deadline := time.Now().Add(10 * time.Second); len(e.fake.Calls("getUpdates")) < 2; {
		if time.Now().After(deadline) {
			cmd.Process.Kill()
			cmd.Wait()
			t.Fatalf("setup never started polling; stdout %q, stderr %q", stdout, stderr)
		}
		time.Sleep(10 * time.Millisecond)
	}
	if err := cmd.Process.Signal(os.Interrupt); err != nil {
		t.Fatal(err)
	}
	err := cmd.Wait()
	if ee, ok := err.(*exec.ExitError); !ok || ee.ExitCode() != 130 || !strings.Contains(stderr.String(), "trackz: interrupted") {
		t.Fatalf("err = %v, stderr %q; want exit 130 and 'trackz: interrupted'", err, stderr)
	}
}

// syncBuffer can be read while the child process writes to it.
type syncBuffer struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (s *syncBuffer) Write(p []byte) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.Write(p)
}
func (s *syncBuffer) String() string { s.mu.Lock(); defer s.mu.Unlock(); return s.b.String() }

func TestE2EInterruptAtPrompt(t *testing.T) {
	e := newEnv(t)
	e.writeConfig(testConfig)
	e.writeToken("1:x")
	cmd, _, stderr := e.command("", "channels", "rm", "misc")
	stdinR, stdinW, err := os.Pipe() // kept open, so the prompt blocks
	if err != nil {
		t.Fatal(err)
	}
	defer stdinW.Close()
	stdout := &syncBuffer{}
	cmd.Stdin, cmd.Stdout = stdinR, stdout
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	stdinR.Close()
	for deadline := time.Now().Add(10 * time.Second); !strings.Contains(stdout.String(), "[y/N]"); {
		if time.Now().After(deadline) {
			cmd.Process.Kill()
			cmd.Wait()
			t.Fatalf("no prompt; stdout %q", stdout)
		}
		time.Sleep(10 * time.Millisecond)
	}
	if err := cmd.Process.Signal(os.Interrupt); err != nil {
		t.Fatal(err)
	}
	err = cmd.Wait()
	if ee, ok := err.(*exec.ExitError); !ok || ee.ExitCode() != 130 || !strings.Contains(stderr.String(), "interrupted") {
		t.Fatalf("err = %v, stderr %q; want exit 130 and 'interrupted'", err, stderr)
	}
	if _, ok := e.loadConfig().Channels["misc"]; !ok {
		t.Error("channel was removed despite the interrupt")
	}
	if n := len(e.fake.Calls("deleteForumTopic")); n != 0 {
		t.Errorf("deleteForumTopic calls = %d, want 0", n)
	}
}

func TestE2ESetupGroupMigrated(t *testing.T) {
	e := newEnv(t)
	e.writeConfig(strings.Replace(labConfig, "-100555", "-555", 1))
	e.writeToken("1:x")
	fakeTelegram(e, nil)
	// The fake cannot send migrate_to_chat_id: answer getChat on the old id from a proxy.
	proxy := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		if strings.HasSuffix(r.URL.Path, "/getChat") && strings.Contains(string(body), `"chat_id":-555`) {
			w.WriteHeader(400)
			w.Write([]byte(`{"ok":false,"error_code":400,"description":"Bad Request: group chat was upgraded to a supergroup chat","parameters":{"migrate_to_chat_id":-100555}}`))
			return
		}
		r.Body = io.NopCloser(bytes.NewReader(body))
		e.fake.Config.Handler.ServeHTTP(w, r)
	}))
	t.Cleanup(proxy.Close)
	e.extraEnv = []string{"TRACKZ_API_URL=" + proxy.URL}

	e.mustRun("", 0, "Setup complete", "setup")
	cfg := e.loadConfig()
	if cfg.GroupChatID != groupID || cfg.Channels["default"].ThreadID != 11 {
		t.Fatalf("config = %+v, default = %+v; want migrated id and recreated topic", cfg, cfg.Channels["default"])
	}
	var connected int
	for _, m := range e.fake.Calls("sendMessage") {
		if m.Params["text"] == "✅ trackz connected" {
			connected++
		}
	}
	if connected != 1 || len(e.fake.Calls("getUpdates")) != 0 {
		t.Fatalf("'connected' sent %d times, getUpdates %d calls; want 1 and 0", connected, len(e.fake.Calls("getUpdates")))
	}
}
