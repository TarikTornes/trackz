package runner

import (
	"fmt"
	"html"
	"os"
	"regexp"
	"strings"
	"sync"
	"time"

	"github.com/TarikTornes/trackz/internal/jobs"
)

const (
	maxName   = 100 // user-given names can be arbitrarily long
	tailLines = 20
	tailBytes = 16 << 10
	maxText   = 4096 // Telegram's message limit
)

func startMessage(j *jobs.Job, waited time.Duration) string {
	msg := fmt.Sprintf("▶️ %s started on <i>%s</i>\n<code>%s</code>",
		title(j), html.EscapeString(hostname()), html.EscapeString(Shorten(command(j), 300)))
	if waited >= 5*time.Second {
		msg += "\n⏳ waited " + FormatDuration(waited) + " in queue"
	}
	return msg
}

func endMessage(j *jobs.Job, code int, tail string) string {
	name, took := title(j), FormatDuration(j.Finished.Sub(j.Started))
	if j.State == jobs.Done {
		return fmt.Sprintf("✅ %s finished in %s (exit 0)", name, took)
	}
	if j.State == jobs.Cancelled {
		return fmt.Sprintf("⚠️ %s cancelled after %s", name, took)
	}
	msg := fmt.Sprintf("❌ %s failed after %s (exit %d)", name, took, code)
	if tail == "" {
		return msg
	}
	// Keep the end of the output, which is where errors usually are.
	room := maxText - len(msg) - len("\n<pre></pre>") - 16
	esc := html.EscapeString(tail)
	for len(esc) > room {
		if _, rest, ok := strings.Cut(tail, "\n"); ok {
			tail = rest
		} else { // one huge line
			r := []rune(tail)
			tail = string(r[(len(r)+1)/2:])
		}
		esc = html.EscapeString(tail)
	}
	return msg + "\n<pre>" + esc + "</pre>"
}

// title is the job's name, bold and HTML-escaped.
func title(j *jobs.Job) string { return "<b>" + html.EscapeString(Shorten(j.Name, maxName)) + "</b>" }

func command(j *jobs.Job) string {
	if j.Shell {
		return j.Argv[0]
	}
	return strings.Join(j.Argv, " ")
}

// Shorten cuts s to at most n runes, marking the cut with "…".
func Shorten(s string, n int) string {
	if r := []rune(s); len(r) > n {
		return string(r[:n-1]) + "…"
	}
	return s
}

// FormatDuration renders 2h13m, 3m12s or 45s.
func FormatDuration(d time.Duration) string {
	d = d.Round(time.Second)
	h, m, s := int(d.Hours()), int(d.Minutes())%60, int(d.Seconds())%60
	switch {
	case h > 0:
		return fmt.Sprintf("%dh%02dm", h, m)
	case m > 0:
		return fmt.Sprintf("%dm%02ds", m, s)
	}
	return fmt.Sprintf("%ds", s)
}

func hostname() string {
	h, _ := os.Hostname()
	h, _, _ = strings.Cut(h, ".") // "Tariks-MacBook.local" → "Tariks-MacBook"
	return h
}

// tailBuffer keeps the last bytes of the job's output for the failure message.
type tailBuffer struct {
	mu  sync.Mutex
	buf []byte
}

func (t *tailBuffer) Write(p []byte) (int, error) {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.buf = append(t.buf, p...)
	if len(t.buf) > 2*tailBytes {
		t.buf = append([]byte(nil), t.buf[len(t.buf)-tailBytes:]...)
	}
	return len(p), nil
}

var ansi = regexp.MustCompile(`\x1b(\[[0-?]*[ -/]*[@-~]|\][^\x07\x1b]*(\x07|\x1b\\)|[@-Z\\-_])`)

// lines returns the last n non-empty lines as a terminal would show them: escape codes removed,
// and only the final state of lines redrawn with \r (progress bars).
func (t *tailBuffer) lines(n int) string {
	t.mu.Lock()
	text := ansi.ReplaceAllString(string(t.buf), "")
	t.mu.Unlock()
	var out []string
	for _, l := range strings.Split(text, "\n") {
		l = strings.TrimRight(l, "\r")
		if i := strings.LastIndexByte(l, '\r'); i >= 0 {
			l = l[i+1:]
		}
		l = strings.Map(func(r rune) rune { // other control characters (backspace, ^D, …)
			if r < ' ' && r != '\t' || r == 0x7f {
				return -1
			}
			return r
		}, l)
		if strings.TrimSpace(l) != "" {
			out = append(out, l)
		}
	}
	return strings.Join(out[max(0, len(out)-n):], "\n")
}
