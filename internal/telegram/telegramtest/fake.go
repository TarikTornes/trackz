// Package telegramtest provides a fake Bot API server that records every call.
package telegramtest

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
)

type Call struct {
	Method string
	Params map[string]any
}

// Error makes the fake answer with ok=false.
type Error struct {
	Code        int
	Description string
	RetryAfter  int
}

type Server struct {
	*httptest.Server
	// Handle overrides the response for a method; return (nil, nil) to fall back to the defaults.
	Handle func(method string, params map[string]any) (any, *Error)

	mu    sync.Mutex
	calls []Call
}

// New starts a fake server and points TRACKZ_API_URL at it for the duration of the test.
func New(t testing.TB) *Server {
	s := &Server{}
	s.Server = httptest.NewServer(http.HandlerFunc(s.serve))
	t.Cleanup(s.Close)
	t.Setenv("TRACKZ_API_URL", s.URL)
	return s
}

// Calls returns the recorded calls of one method, or all calls if method is empty.
func (s *Server) Calls(method string) []Call {
	s.mu.Lock()
	defer s.mu.Unlock()
	var out []Call
	for _, c := range s.calls {
		if method == "" || c.Method == method {
			out = append(out, c)
		}
	}
	return out
}

func (s *Server) serve(w http.ResponseWriter, r *http.Request) {
	method := r.URL.Path[strings.LastIndex(r.URL.Path, "/")+1:]
	var params map[string]any
	_ = json.NewDecoder(r.Body).Decode(&params)

	s.mu.Lock()
	s.calls = append(s.calls, Call{method, params})
	s.mu.Unlock()

	var result any
	var apiErr *Error
	if s.Handle != nil {
		result, apiErr = s.Handle(method, params)
	}
	if result == nil && apiErr == nil {
		result = defaultResult(method)
	}
	if apiErr != nil {
		code := apiErr.Code
		if code == 0 {
			code = http.StatusBadRequest
		}
		w.WriteHeader(code)
		_ = json.NewEncoder(w).Encode(map[string]any{
			"ok": false, "error_code": code, "description": apiErr.Description,
			"parameters": map[string]any{"retry_after": apiErr.RetryAfter},
		})
		return
	}
	_ = json.NewEncoder(w).Encode(map[string]any{"ok": true, "result": result})
}

func defaultResult(method string) any {
	switch method {
	case "getMe":
		return map[string]any{"id": 1, "is_bot": true, "first_name": "trackz", "username": "trackz_test_bot"}
	case "sendMessage":
		return map[string]any{"message_id": 1}
	case "getUpdates":
		return []any{}
	case "getChat":
		return map[string]any{"id": -100, "type": "supergroup", "title": "trackz", "is_forum": true}
	case "getChatMember":
		return map[string]any{"status": "administrator", "can_manage_topics": true}
	case "createForumTopic":
		return map[string]any{"message_thread_id": 2, "name": "topic"}
	default:
		return true
	}
}
