package runner

import (
	"context"
	"os"
	"os/exec"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/TarikTornes/trackz/internal/jobs"
)

func TestFormatDuration(t *testing.T) {
	tests := map[time.Duration]string{
		0:                                 "0s",
		1499 * time.Millisecond:           "1s",
		45 * time.Second:                  "45s",
		3*time.Minute + 12*time.Second:    "3m12s",
		time.Hour:                         "1h00m",
		2*time.Hour + 13*time.Minute + 59: "2h13m",
		26*time.Hour + 5*time.Minute:      "26h05m",
	}
	for d, want := range tests {
		if got := FormatDuration(d); got != want {
			t.Errorf("FormatDuration(%v) = %q, want %q", d, got, want)
		}
	}
}

func TestShorten(t *testing.T) {
	tests := []struct {
		in   string
		n    int
		want string
	}{
		{"short", 10, "short"},
		{"exactly10!", 10, "exactly10!"},
		{"python train.py --epochs 3", 10, "python tr…"},
		{"äöüäöüäöüä-more", 10, "äöüäöüäöü…"}, // counts runes, never splits one
	}
	for _, tt := range tests {
		if got := Shorten(tt.in, tt.n); got != tt.want {
			t.Errorf("Shorten(%q, %d) = %q, want %q", tt.in, tt.n, got, tt.want)
		}
	}
}

func finished(state jobs.State, name string, took time.Duration) *jobs.Job {
	start := time.Now()
	return &jobs.Job{Name: name, State: state, Started: start, Finished: start.Add(took)}
}

func TestEndMessage(t *testing.T) {
	tests := []struct {
		job  *jobs.Job
		code int
		tail string
		want string
	}{
		{finished(jobs.Done, "train", 192*time.Second), 0, "ignored", "✅ <b>train</b> finished in 3m12s (exit 0)"},
		{finished(jobs.Cancelled, "train", 5*time.Second), 130, "ignored", "⚠️ <b>train</b> cancelled after 5s"},
		{finished(jobs.Failed, "a<b>&c", time.Second), 2, "", "❌ <b>a&lt;b&gt;&amp;c</b> failed after 1s (exit 2)"},
		{finished(jobs.Failed, "t", time.Second), 1, "Error: x < y", "❌ <b>t</b> failed after 1s (exit 1)\n<pre>Error: x &lt; y</pre>"},
	}
	for _, tt := range tests {
		if got := endMessage(tt.job, tt.code, tt.tail); got != tt.want {
			t.Errorf("endMessage = %q, want %q", got, tt.want)
		}
	}
}

func TestEndMessageTruncatesTail(t *testing.T) {
	j := finished(jobs.Failed, "t", time.Second)
	var lines []string
	for i := range 2000 {
		lines = append(lines, "line <"+strings.Repeat("x", i%7)+">")
	}
	lines = append(lines, "the real error")
	tests := map[string]string{
		"many lines": strings.Join(lines, "\n"),
		"one line":   strings.Repeat("&", 10000) + "END",
		"multibyte":  strings.Repeat("ü", 5000),
	}
	for name, tail := range tests {
		msg := endMessage(j, 1, tail)
		if len(msg) > 4096 {
			t.Errorf("%s: message is %d bytes, over Telegram's 4096 limit", name, len(msg))
		}
		if !strings.HasSuffix(msg, "</pre>") || !strings.Contains(msg, "<pre>") {
			t.Errorf("%s: message not well formed: …%s", name, msg[max(0, len(msg)-50):])
		}
		if name == "many lines" && !strings.HasSuffix(msg, "the real error</pre>") {
			t.Errorf("%s: the end of the output was not kept", name)
		}
		if name == "one line" && !strings.HasSuffix(msg, "&amp;END</pre>") {
			t.Errorf("%s: escape sequence split or end lost: …%s", name, msg[len(msg)-30:])
		}
		if !strings.Contains(msg, "�") == false {
			t.Errorf("%s: a multibyte character was split", name)
		}
	}
}

func TestTailLines(t *testing.T) {
	tests := []struct {
		name, in string
		n        int
		want     string
	}{
		{"last n", "1\n2\n3\n4\n", 2, "3\n4"},
		{"fewer than n", "only\n", 5, "only"},
		{"empty", "", 3, ""},
		{"blank lines dropped", "a\n\n   \nb\n", 5, "a\nb"},
		{"ansi colors", "\x1b[31mred\x1b[0m \x1b[1;32mgreen\x1b[0m\n", 5, "red green"},
		{"osc title", "\x1b]0;title\x07text\n", 5, "text"},
		{"progress bar", "10%\r50%\r100% done\n", 5, "100% done"},
		{"crlf", "windows\r\nline\r\n", 5, "windows\nline"},
		{"control chars", "a\bb\x04c\x7fd\te\n", 5, "abcd\te"},
		{"no trailing newline", "x\ny", 1, "y"},
	}
	for _, tt := range tests {
		var b tailBuffer
		b.Write([]byte(tt.in))
		if got := b.lines(tt.n); got != tt.want {
			t.Errorf("%s: lines(%d) = %q, want %q", tt.name, tt.n, got, tt.want)
		}
	}

	var b tailBuffer
	for range 10000 {
		b.Write([]byte("0123456789\n"))
	}
	b.Write([]byte("last\n"))
	if len(b.buf) > 2*tailBytes || b.lines(1) != "last" {
		t.Errorf("buffer = %d bytes, last line %q", len(b.buf), b.lines(1))
	}
}

func TestProcessStart(t *testing.T) {
	cmd := exec.Command("sleep", "5")
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	defer func() { cmd.Process.Kill(); cmd.Wait() }()
	time.Sleep(1100 * time.Millisecond)
	if age := time.Since(processStart(cmd.Process.Pid)); age < time.Second || age > 4*time.Second {
		t.Errorf("process age = %v, want about 1s", age)
	}
	if age := time.Since(processStart(1 << 30)); age > time.Second {
		t.Errorf("unknown pid: age = %v, want now", age)
	}
}

// capture records notifications.
type capture struct {
	mu   sync.Mutex
	msgs []string
}

func (c *capture) notify(_ context.Context, html string) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.msgs = append(c.msgs, html)
	return nil
}

func runJob(t *testing.T, j jobs.Job) (int, []string, *jobs.Job) {
	t.Helper()
	t.Setenv("TRACKZ_STATE_DIR", t.TempDir())
	j.Channel, j.Dir = "c", t.TempDir()
	job, err := jobs.New(j)
	if err != nil {
		t.Fatal(err)
	}
	var c capture
	code := Run(context.Background(), Options{Job: job, MaxParallel: 1, Notify: c.notify, Detached: true})
	saved, err := jobs.Load(job.ID)
	if err != nil {
		t.Fatal(err)
	}
	return code, c.msgs, saved
}

func TestRun(t *testing.T) {
	tests := []struct {
		name      string
		job       jobs.Job
		wantCode  int
		wantState jobs.State
		wantMsgs  []string // substrings, one per message
	}{
		{"success", jobs.Job{Name: "ok", Argv: []string{"true"}}, 0, jobs.Done,
			[]string{"▶️ <b>ok</b> started", "✅ <b>ok</b> finished in"}},
		{"failure with tail", jobs.Job{Name: "bad", Argv: []string{"sh", "-c", "echo 'x < y'; echo boom; exit 3"}}, 3, jobs.Failed,
			[]string{"<code>sh -c echo &#39;x &lt; y&#39;", "(exit 3)\n<pre>x &lt; y\nboom</pre>"}},
		{"shell mode", jobs.Job{Name: "sh", Argv: []string{"echo $((6*7)) && exit 4"}, Shell: true}, 4, jobs.Failed,
			[]string{"<code>echo $((6*7)) &amp;&amp; exit 4</code>", "<pre>42</pre>"}},
		{"runs in the job dir", jobs.Job{Name: "pwd", Argv: []string{"sh", "-c", "pwd; exit 1"}}, 1, jobs.Failed,
			[]string{"started", "TestRun"}},
		{"not found", jobs.Job{Name: "nope", Argv: []string{"/nonexistent/cmd"}}, 127, jobs.Failed,
			[]string{"❌ <b>nope</b> could not start"}},
		{"killed by SIGTERM", jobs.Job{Name: "term", Argv: []string{"sh", "-c", "kill -TERM $$"}}, 143, jobs.Cancelled,
			[]string{"started", "⚠️ <b>term</b> cancelled"}},
		{"killed by SIGKILL", jobs.Job{Name: "kill", Argv: []string{"sh", "-c", "kill -KILL $$"}}, 137, jobs.Failed,
			[]string{"started", "(exit 137)"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			code, msgs, saved := runJob(t, tt.job)
			if code != tt.wantCode || saved.State != tt.wantState {
				t.Fatalf("code %d, state %s; want %d, %s (messages %q)", code, saved.State, tt.wantCode, tt.wantState, msgs)
			}
			if len(msgs) != len(tt.wantMsgs) {
				t.Fatalf("messages = %q, want %d", msgs, len(tt.wantMsgs))
			}
			for i, want := range tt.wantMsgs {
				if !strings.Contains(msgs[i], want) {
					t.Errorf("message %d = %q, want containing %q", i, msgs[i], want)
				}
			}
			if saved.ExitCode == nil || *saved.ExitCode != tt.wantCode {
				t.Errorf("saved exit code = %v", saved.ExitCode)
			}
		})
	}
}

func TestRunWritesLog(t *testing.T) {
	_, _, saved := runJob(t, jobs.Job{Name: "log", Argv: []string{"sh", "-c", "echo out; echo err >&2"}})
	b, err := os.ReadFile(jobs.LogPath(saved.ID))
	// stdout and stderr are separate pipes, so their relative order is not defined.
	if err != nil || len(b) != len("out\nerr\n") || !strings.Contains(string(b), "out\n") || !strings.Contains(string(b), "err\n") {
		t.Fatalf("log = %q, %v", b, err)
	}
}

func TestRunCancelledWhileQueued(t *testing.T) {
	t.Setenv("TRACKZ_STATE_DIR", t.TempDir())
	first, err := jobs.New(jobs.Job{Channel: "c", Name: "first"})
	if err != nil {
		t.Fatal(err)
	}
	defer first.Close()
	if err := first.Acquire(context.Background(), 1, nil); err != nil {
		t.Fatal(err)
	}
	j, err := jobs.New(jobs.Job{Channel: "c", Name: "second", Argv: []string{"true"}})
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 200*time.Millisecond)
	defer cancel()
	var c capture
	if code := Run(ctx, Options{Job: j, MaxParallel: 1, Notify: c.notify, Detached: true}); code != 130 {
		t.Fatalf("code = %d, want 130", code)
	}
	if saved, _ := jobs.Load(j.ID); saved.State != jobs.Cancelled || len(c.msgs) != 0 {
		t.Fatalf("state %s, messages %q; want cancelled and no messages", saved.State, c.msgs)
	}
}

// Regression: a huge job name made endMessage loop forever and messages exceed Telegram's limit.
func TestLongName(t *testing.T) {
	j := finished(jobs.Failed, strings.Repeat("n", 4100), time.Second)
	j.Argv = []string{"cmd"}
	done := make(chan []string)
	go func() {
		done <- []string{startMessage(j, 0), endMessage(j, 1, "error"), endMessage(j, 1, strings.Repeat("e\n", 3000))}
	}()
	select {
	case msgs := <-done:
		for i, m := range msgs {
			if len(m) > 4096 || !strings.Contains(m, strings.Repeat("n", 99)+"…") {
				t.Errorf("message %d: %d bytes, name not shortened to 100 runes", i, len(m))
			}
		}
	case <-time.After(2 * time.Second):
		t.Fatal("building messages for a long name hangs")
	}
}

func TestRunNotExecutable(t *testing.T) {
	script := t.TempDir() + "/script.sh"
	if err := os.WriteFile(script, []byte("#!/bin/sh\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	code, msgs, saved := runJob(t, jobs.Job{Name: "noexec", Argv: []string{script}})
	if code != 126 || saved.State != jobs.Failed || len(msgs) != 1 || !strings.Contains(msgs[0], "could not start") {
		t.Fatalf("code %d, state %s, messages %q; want 126 and one 'could not start'", code, saved.State, msgs)
	}
}
