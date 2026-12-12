package setup

import (
	"bufio"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"os/signal"
	"runtime"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/mdp/qrterminal/v3"
	"golang.org/x/term"
)

// One shared reader, so buffered input is not lost between prompts.
var stdin = bufio.NewReader(os.Stdin)

func isTTY(f *os.File) bool { return term.IsTerminal(int(f.Fd())) }

// Ask prints a question and returns the trimmed answer ("" on EOF).
func Ask(question string) string {
	defer exitOnInterrupt(func() {})()
	fmt.Print(question)
	line, _ := stdin.ReadString('\n')
	return strings.TrimSpace(line)
}

// Confirm asks a yes/no question; anything but y/yes counts as no.
func Confirm(question string) bool {
	a := strings.ToLower(Ask(question + " [y/N] "))
	return a == "y" || a == "yes"
}

// ReadSecret prompts without echo on a terminal and reads one line otherwise (e.g. piped input).
func ReadSecret(prompt string) (string, error) {
	if !isTTY(os.Stdin) {
		if s, _ := stdin.ReadString('\n'); strings.TrimSpace(s) != "" {
			return s, nil
		}
		return "", errors.New("no token given on stdin")
	}
	fd := int(os.Stdin.Fd())
	state, err := term.GetState(fd)
	if err != nil {
		return "", err
	}
	// ReadPassword turns echo off and only restores it on return; a Ctrl-C would leave it off.
	defer exitOnInterrupt(func() { _ = term.Restore(fd, state) })()
	fmt.Print(prompt)
	b, err := term.ReadPassword(fd)
	fmt.Println()
	return string(b), err
}

// exitOnInterrupt makes Ctrl-C exit right away while blocked reading stdin, which ignores the
// command's context; otherwise the interrupt would only take effect after the next Enter.
// It returns a function that uninstalls the handler.
func exitOnInterrupt(cleanup func()) func() {
	sig := make(chan os.Signal, 1)
	signal.Notify(sig, os.Interrupt, syscall.SIGTERM)
	go func() {
		if _, ok := <-sig; ok {
			cleanup()
			fmt.Fprintln(os.Stderr, "\ntrackz: interrupted")
			os.Exit(130)
		}
	}()
	return func() { signal.Stop(sig); close(sig) }
}

// showLink prints a QR code (for the phone) and the URL, and opens it in a local browser if possible.
func showLink(url string) {
	qrterminal.GenerateHalfBlock(url, qrterminal.L, os.Stdout)
	fmt.Println("  " + url)
	if os.Getenv("SSH_CONNECTION") != "" || !isTTY(os.Stdout) {
		return
	}
	opener := "xdg-open"
	if runtime.GOOS == "darwin" {
		opener = "open"
	}
	_ = exec.Command(opener, url).Start() // best effort; the QR code works without it
}

// spinner shows an animated status line on a terminal and plain lines otherwise.
type spinner struct {
	mu   sync.Mutex
	msg  string
	stop chan struct{}
	done chan struct{}
}

func startSpinner(msg string) *spinner {
	s := &spinner{msg: msg, stop: make(chan struct{}), done: make(chan struct{})}
	if !isTTY(os.Stdout) {
		fmt.Println(msg)
		close(s.done)
		return s
	}
	go func() {
		defer close(s.done)
		frames := []rune("⠋⠙⠹⠸⠼⠴⠦⠧⠇⠏")
		t := time.NewTicker(100 * time.Millisecond)
		defer t.Stop()
		for i := 0; ; i++ {
			s.mu.Lock()
			msg := s.msg
			s.mu.Unlock()
			// A wrapped line can't be cleared with \r, so cut it to the terminal width.
			if w, _, err := term.GetSize(int(os.Stdout.Fd())); err == nil && w > 3 && len([]rune(msg)) > w-3 {
				msg = string([]rune(msg)[:w-4]) + "…"
			}
			fmt.Printf("\r\033[K%c %s", frames[i%len(frames)], msg)
			select {
			case <-s.stop:
				fmt.Print("\r\033[K")
				return
			case <-t.C:
			}
		}
	}()
	return s
}

func (s *spinner) set(msg string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if msg != s.msg && !isTTY(os.Stdout) {
		fmt.Println(msg)
	}
	s.msg = msg
}

func (s *spinner) end() {
	select {
	case <-s.done:
	default:
		close(s.stop)
		<-s.done
	}
}
