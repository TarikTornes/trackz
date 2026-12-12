package cli

import (
	"bytes"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/TarikTornes/trackz/internal/runner"
)

const runConfig = `
group_chat_id = -100123
default_channel = "training"

[channels.training]
thread_id = 42
max_parallel = 1

[channels.misc]
thread_id = 7
max_parallel = 1

[channels.par]
thread_id = 9
max_parallel = 2
`

func newRunEnv(t *testing.T) *env {
	e := newEnv(t)
	e.writeConfig(runConfig)
	e.writeToken("1:x")
	return e
}

// texts returns the sent messages in arrival order.
func (e *env) texts() []string {
	var out []string
	for _, c := range e.fake.Calls("sendMessage") {
		out = append(out, c.Params["text"].(string))
	}
	return out
}

// index returns the position of the first message containing s, or -1.
func (e *env) index(s string) int {
	return slices.IndexFunc(e.texts(), func(m string) bool { return strings.Contains(m, s) })
}

func waitFor(t *testing.T, what string, cond func() bool) {
	t.Helper()
	for deadline := time.Now().Add(15 * time.Second); !cond(); time.Sleep(20 * time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for %s", what)
		}
	}
}

func (e *env) waitMsg(s string) {
	e.t.Helper()
	waitFor(e.t, "message "+strconv.Quote(s)+" (got "+strings.Join(e.texts(), " | ")+")", func() bool { return e.index(s) >= 0 })
}

// start runs trackz in the background; read the buffers only after Wait.
func (e *env) start(args ...string) (*exec.Cmd, *bytes.Buffer, *bytes.Buffer) {
	e.t.Helper()
	cmd, stdout, stderr := e.command("", args...)
	if err := cmd.Start(); err != nil {
		e.t.Fatal(err)
	}
	e.t.Cleanup(func() { cmd.Process.Kill(); cmd.Wait() })
	return cmd, stdout, stderr
}

func waitExit(t *testing.T, cmd *exec.Cmd) int {
	t.Helper()
	err := cmd.Wait()
	if ee, ok := err.(*exec.ExitError); ok {
		return ee.ExitCode()
	} else if err != nil {
		t.Fatal(err)
	}
	return 0
}

// queueRow returns the `trackz queue` line of the job with the given id or name.
func (e *env) queueRow(key string) string {
	e.t.Helper()
	out, _, _ := e.run("", "queue")
	for _, l := range strings.Split(out, "\n") {
		if f := strings.Fields(l); len(f) > 2 && (f[0] == key || f[2] == key) {
			return strings.Join(f, " ")
		}
	}
	return ""
}

var jobIDRe = regexp.MustCompile(`job ([0-9a-f]{4}) started in the background`)

func (e *env) detach(args ...string) string {
	e.t.Helper()
	out := e.mustRun("", 0, "started in the background", append([]string{"-d"}, args...)...)
	return jobIDRe.FindStringSubmatch(out)[1]
}

func TestE2ERun(t *testing.T) {
	e := newRunEnv(t)
	e.mustRun("", 0, "no jobs", "queue")

	out := e.mustRun("", 7, "", "sh", "-c", "echo hi; exit 7")
	if out != "hi\n" {
		t.Errorf("stdout = %q, want the child's output", out)
	}
	e.mustRun("", 0, "", "-n", "quick", "-c", "misc", "true")
	e.mustRun("", 3, "", "exit 3") // shell mode
	e.mustRun("", 127, "no such file", "/nonexistent/cmd")
	noexec := filepath.Join(e.dir, "noexec.sh")
	if err := os.WriteFile(noexec, []byte("#!/bin/sh\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	e.mustRun("", 126, "permission denied", noexec)
	e.mustRun("", 1, "unknown flag", "-x", "true")

	calls := e.fake.Calls("sendMessage")
	want := []struct {
		text   string
		thread float64
	}{
		{"▶️ <b>sh -c echo hi; exit 7</b> started", 42},
		{"❌ <b>sh -c echo hi; exit 7</b> failed after 0s (exit 7)\n<pre>hi</pre>", 42},
		{"▶️ <b>quick</b> started", 7},
		{"✅ <b>quick</b> finished in 0s (exit 0)", 7},
		{"▶️ <b>exit 3</b> started", 42},
		{"❌ <b>exit 3</b> failed after 0s (exit 3)", 42},
		{"❌ <b>/nonexistent/cmd</b> could not start", 42},
		{"❌ <b>" + runner.Shorten(noexec, 40) + "</b> could not start", 42},
	}
	if len(calls) != len(want) {
		t.Fatalf("messages = %q, want %d", e.texts(), len(want))
	}
	for i, w := range want {
		if p := calls[i].Params; !strings.HasPrefix(p["text"].(string), w.text) || p["message_thread_id"] != w.thread {
			t.Errorf("message %d = %v (thread %v), want %q in thread %v", i, p["text"], p["message_thread_id"], w.text, w.thread)
		}
	}

	if row := e.queueRow("quick"); !strings.Contains(row, "misc quick done") {
		t.Errorf("queue row = %q", row)
	}
	if out, _, _ := e.run("", "queue"); !strings.Contains(out, "failed (exit 3)") {
		t.Errorf("queue = %q, want the failed job with its exit code", out)
	}
	e.mustRun("", 0, "no jobs", "queue", "--clean")
}

func TestE2EQueueFIFO(t *testing.T) {
	e := newRunEnv(t)
	a, _, _ := e.start("-n", "A", "sleep", "1")
	e.waitMsg("<b>A</b> started")
	_, errOut, code := e.run("", "-n", "B", "true")
	if code != 0 || !strings.Contains(errOut, "queued (position 1) behind A") {
		t.Fatalf("B: exit %d, stderr %q", code, errOut)
	}
	if waitExit(t, a) != 0 {
		t.Fatal("A failed")
	}
	if aEnd, bStart := e.index("<b>A</b> finished"), e.index("<b>B</b> started"); aEnd < 0 || bStart < aEnd {
		t.Fatalf("B started before A finished: %q", e.texts())
	}
}

func TestE2EConcurrency(t *testing.T) {
	e := newRunEnv(t)
	a, _, _ := e.start("-n", "A", "sleep", "2")
	e.waitMsg("<b>A</b> started")

	// Another channel does not wait.
	if _, errOut, code := e.run("", "-c", "misc", "-n", "M", "true"); code != 0 || strings.Contains(errOut, "queued") {
		t.Fatalf("M: exit %d, stderr %q", code, errOut)
	}
	// A channel with max_parallel 2 runs two jobs at once.
	p1, _, _ := e.start("-c", "par", "-n", "P1", "sleep", "2")
	e.waitMsg("<b>P1</b> started")
	if _, errOut, code := e.run("", "-c", "par", "-n", "P2", "true"); code != 0 || strings.Contains(errOut, "queued") {
		t.Fatalf("P2: exit %d, stderr %q", code, errOut)
	}
	if e.index("<b>A</b> finished") >= 0 || e.index("<b>P1</b> finished") >= 0 {
		t.Fatalf("M and P2 did not run concurrently with A and P1: %q", e.texts())
	}
	waitExit(t, a)
	waitExit(t, p1)
}

func TestE2EKilledSupervisor(t *testing.T) {
	e := newRunEnv(t)
	a, _, _ := e.start("-n", "A", "sleep", "2")
	e.waitMsg("<b>A</b> started")
	b, _, _ := e.start("-n", "B", "true")
	waitFor(t, "B to be queued", func() bool { return strings.Contains(e.queueRow("B"), "queued") })
	if out := e.mustRun("", 0, "", "channels"); !strings.Contains(strings.Join(strings.Fields(out), " "), "training ✓ 1 1 1") {
		t.Errorf("channels = %q, want training with 1 running and 1 queued", out)
	}

	if err := a.Process.Kill(); err != nil {
		t.Fatal(err)
	}
	a.Wait()
	if code := waitExit(t, b); code != 0 {
		t.Fatalf("B exit %d", code)
	}
	if row := e.queueRow("A"); !strings.Contains(row, "lost") {
		t.Fatalf("A queue row = %q, want lost", row)
	}
	if e.index("<b>A</b> finished") >= 0 || e.index("<b>B</b> finished") < 0 {
		t.Fatalf("messages = %q", e.texts())
	}
}

func TestE2EDetachAndLogs(t *testing.T) {
	e := newRunEnv(t)
	id := e.detach("-n", "D", "sh", "-c", "echo one; sleep 1; echo two")
	out := e.mustRun("", 0, "", "logs", id, "-f")
	if out != "one\ntwo\n" {
		t.Fatalf("logs -f = %q", out)
	}
	e.waitMsg("✅ <b>D</b> finished")
	if row := e.queueRow(id); !strings.Contains(row, "done") {
		t.Errorf("queue row = %q", row)
	}
	if out := e.mustRun("", 0, "", "logs", id); out != "one\ntwo\n" {
		t.Errorf("logs = %q", out)
	}
	e.mustRun("", 1, "no job", "logs", "ffff")
}

func TestE2ECancel(t *testing.T) {
	e := newRunEnv(t)
	running := e.detach("-n", "S", "sleep", "5")
	e.waitMsg("<b>S</b> started")
	queued := e.detach("-n", "Q", "true")
	waitFor(t, "Q to be queued", func() bool { return strings.Contains(e.queueRow(queued), "queued") })

	e.mustRun("", 0, "asked job "+queued+" (Q) to stop", "cancel", queued)
	waitFor(t, "Q to be cancelled", func() bool { return strings.Contains(e.queueRow(queued), "cancelled") })
	e.mustRun("", 0, "asked job "+running+" (S) to stop", "cancel", running)
	e.waitMsg("⚠️ <b>S</b> cancelled")
	waitFor(t, "S to be cancelled", func() bool { return strings.Contains(e.queueRow(running), "cancelled") })
	if e.index("<b>Q</b>") >= 0 {
		t.Errorf("cancelled queued job sent messages: %q", e.texts())
	}
	e.mustRun("", 1, "already cancelled", "cancel", queued)
}

func TestE2EWatch(t *testing.T) {
	e := newRunEnv(t)
	sleeper := exec.Command("sleep", "1")
	if err := sleeper.Start(); err != nil {
		t.Fatal(err)
	}
	go sleeper.Wait() // reap it, or the zombie would look alive
	pid := strconv.Itoa(sleeper.Process.Pid)

	e.mustRun("", 0, "", "watch", "-n", "napper", pid)
	if e.index("👀 watching <b>napper</b> (pid "+pid+")") != 0 || e.index("✅ <b>napper</b> finished after") != 1 {
		t.Fatalf("messages = %q", e.texts())
	}
	e.mustRun("", 1, "invalid pid", "watch", "abc")
	e.mustRun("", 1, "no process", "watch", "99999999")
}

func TestE2EInterruptRun(t *testing.T) {
	e := newRunEnv(t)
	cmd, _, stderr := e.start("-n", "I", "sleep", "5")
	e.waitMsg("<b>I</b> started")
	if err := cmd.Process.Signal(syscall.SIGINT); err != nil {
		t.Fatal(err)
	}
	start := time.Now()
	if code := waitExit(t, cmd); code != 130 {
		t.Fatalf("exit %d, stderr %q", code, stderr)
	}
	if time.Since(start) > 3*time.Second {
		t.Errorf("took %v to stop, the child did not get the signal", time.Since(start))
	}
	e.waitMsg("⚠️ <b>I</b> cancelled")
}

func TestE2ECancelTwiceKills(t *testing.T) {
	e := newRunEnv(t)
	id := e.detach("-n", "stubborn", "sh", "-c", `trap "" TERM; sleep 30`)
	e.waitMsg("<b>stubborn</b> started")
	e.mustRun("", 0, "asked job "+id, "cancel", id)
	time.Sleep(time.Second)
	if row := e.queueRow(id); !strings.Contains(row, "running") || e.index("<b>stubborn</b> cancelled") >= 0 {
		t.Fatalf("job ended after the first cancel although it ignores SIGTERM: %q", row)
	}
	e.mustRun("", 0, "asked job "+id, "cancel", id)
	e.waitMsg("⚠️ <b>stubborn</b> cancelled")
	waitFor(t, "state cancelled", func() bool { return strings.Contains(e.queueRow(id), "cancelled") })
	logs, _, _ := e.run("", "logs", id)
	if !strings.Contains(logs, "killing the job") {
		t.Errorf("log = %q, want the 'killing the job' warning", logs)
	}
}

func TestE2EUnreachableTelegramDoesNotBlockExit(t *testing.T) {
	e := newRunEnv(t)
	ln, err := net.Listen("tcp", "127.0.0.1:0") // accepts connections, never answers
	if err != nil {
		t.Fatal(err)
	}
	var mu sync.Mutex
	var conns []net.Conn
	t.Cleanup(func() {
		ln.Close()
		mu.Lock()
		defer mu.Unlock()
		for _, c := range conns {
			c.Close()
		}
	})
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			mu.Lock()
			conns = append(conns, c)
			mu.Unlock()
		}
	}()
	e.extraEnv = []string{"TRACKZ_API_URL=http://" + ln.Addr().String()}

	cmd, _, stderr := e.start("true")
	time.Sleep(time.Second) // the job is done; trackz waits for the notifications
	if err := cmd.Process.Signal(syscall.SIGINT); err != nil {
		t.Fatal(err)
	}
	exited := make(chan int)
	go func() { exited <- waitExit(t, cmd) }()
	select {
	case code := <-exited:
		if code != 0 {
			t.Fatalf("exit %d, stderr %q; want the job's exit code 0", code, stderr)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("trackz did not exit promptly after Ctrl-C while notifications were pending")
	}
}
