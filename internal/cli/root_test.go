package cli

import (
	"bytes"
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/TarikTornes/trackz/internal/telegram/telegramtest"
)

func TestParseRun(t *testing.T) {
	dir := t.TempDir()
	exe := filepath.Join(dir, "my script.sh")
	if err := os.WriteFile(exe, []byte("#!/bin/sh\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	plain := filepath.Join(dir, "not executable.txt")
	if err := os.WriteFile(plain, nil, 0o644); err != nil {
		t.Fatal(err)
	}
	t.Chdir(dir) // "my script.sh" without a slash is not a path, exec would search PATH

	tests := []struct {
		args    []string
		want    runOpts
		wantErr string
	}{
		{args: []string{"ls"}, want: runOpts{argv: []string{"ls"}}},
		{args: []string{"-c", "x", "python", "t.py", "-n", "3"}, want: runOpts{channel: "x", argv: []string{"python", "t.py", "-n", "3"}}},
		{args: []string{"--channel=x", "make"}, want: runOpts{channel: "x", argv: []string{"make"}}},
		{args: []string{"--channel", "x", "-n=job", "make"}, want: runOpts{channel: "x", name: "job", argv: []string{"make"}}},
		{args: []string{"--name", "my job", "-d", "make"}, want: runOpts{name: "my job", detach: true, argv: []string{"make"}}},
		{args: []string{"--detach", "--", "-weird", "-c"}, want: runOpts{detach: true, argv: []string{"-weird", "-c"}}},
		{args: []string{"-c=", "make"}, wantErr: "-c needs a value"},
		{args: []string{"-", "x"}, want: runOpts{argv: []string{"-", "x"}}},
		{args: []string{"-c", "x", "-h", "ignored"}, want: runOpts{channel: "x", help: true}},
		{args: []string{"--help"}, want: runOpts{help: true}},
		{args: []string{"make && ./run > out.log"}, want: runOpts{argv: []string{"make && ./run > out.log"}, shell: true}},
		{args: []string{"echo\tx"}, want: runOpts{argv: []string{"echo\tx"}, shell: true}},
		{args: []string{exe}, want: runOpts{argv: []string{exe}}},
		{args: []string{"./my script.sh"}, want: runOpts{argv: []string{"./my script.sh"}}},
		{args: []string{"my script.sh"}, want: runOpts{argv: []string{"my script.sh"}, shell: true}},
		{args: []string{plain}, want: runOpts{argv: []string{plain}, shell: true}},
		{args: []string{"echo", "a b"}, want: runOpts{argv: []string{"echo", "a b"}}},
		{args: []string{"-d=1", "make"}, wantErr: "-d takes no value"},
		{args: []string{"-c"}, wantErr: "-c needs a value"},
		{args: []string{"--name"}, wantErr: "--name needs a value"},
		{args: []string{"-x", "make"}, wantErr: "unknown flag -x"},
		{args: []string{"--verbose=1", "make"}, wantErr: "unknown flag --verbose"},
		{args: []string{"-c", "x"}, wantErr: "no command given"},
		{args: []string{"--"}, wantErr: "no command given"},
		{args: []string{}, wantErr: "no command given"},
	}
	for _, tt := range tests {
		t.Run(strings.Join(tt.args, " "), func(t *testing.T) {
			got, err := parseRun(tt.args)
			if tt.wantErr != "" {
				if err == nil || !strings.Contains(err.Error(), tt.wantErr) {
					t.Fatalf("err = %v, want containing %q", err, tt.wantErr)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			if !reflect.DeepEqual(got, tt.want) {
				t.Fatalf("got %+v, want %+v", got, tt.want)
			}
		})
	}
}

func TestIsRun(t *testing.T) {
	root := newRoot()
	tests := map[string]bool{
		"":                      false,
		"-h":                    false,
		"--help":                false,
		"-v":                    false,
		"--version":             false,
		"help":                  false,
		"completion zsh":        false,
		"__complete te":         false,
		"test":                  false,
		"test -c ml":            false,
		"token set":             false,
		"version":               false,
		"setup channel ml":      false,
		"channels rm ml":        false,
		"ls -la":                true,
		"-c ml make":            true,
		"-d python train.py":    true,
		"--channel=ml -- tests": true,
		"testing":               true,
	}
	for in, want := range tests {
		if got := isRun(root, strings.Fields(in)); got != want {
			t.Errorf("isRun(%q) = %v, want %v", in, got, want)
		}
	}
}

// End-to-end tests run the real binary against the fake Bot API.

var binary string

func TestMain(m *testing.M) {
	dir, err := os.MkdirTemp("", "trackz-test")
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	binary = filepath.Join(dir, "trackz")
	out, err := exec.Command("go", "build", "-o", binary, "github.com/TarikTornes/trackz").CombinedOutput()
	code := 1
	if err != nil {
		fmt.Fprintf(os.Stderr, "build trackz: %v\n%s", err, out)
	} else {
		code = m.Run()
	}
	os.RemoveAll(dir)
	os.Exit(code)
}

type env struct {
	t        *testing.T
	dir      string
	fake     *telegramtest.Server
	extraEnv []string
}

func newEnv(t *testing.T) *env {
	return &env{t: t, dir: t.TempDir(), fake: telegramtest.New(t)}
}

func (e *env) writeConfig(toml string) {
	e.t.Helper()
	if err := os.WriteFile(filepath.Join(e.dir, "config.toml"), []byte(toml), 0o644); err != nil {
		e.t.Fatal(err)
	}
}

// command prepares trackz with the env's isolated paths; it is killed after 30s so a hanging
// wizard cannot hang the suite.
func (e *env) command(stdin string, args ...string) (cmd *exec.Cmd, stdout, stderr *bytes.Buffer) {
	// The race detector cannot see the ordering through the child process; taking the fake's lock
	// orders the test's earlier writes (Handle, its captured state) before the fake handles requests.
	e.fake.Calls("")
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	e.t.Cleanup(cancel)
	cmd = exec.CommandContext(ctx, binary, args...)
	cmd.Env = append([]string{
		"PATH=" + os.Getenv("PATH"),
		"HOME=" + e.dir,
		"TRACKZ_CONFIG=" + filepath.Join(e.dir, "config.toml"),
		"XDG_DATA_HOME=" + filepath.Join(e.dir, "data"),
		"TRACKZ_API_URL=" + e.fake.URL,
		"TRACKZ_STATE_DIR=" + filepath.Join(e.dir, "state"),
	}, e.extraEnv...)
	cmd.Stdin = strings.NewReader(stdin)
	stdout, stderr = new(bytes.Buffer), new(bytes.Buffer)
	cmd.Stdout, cmd.Stderr = stdout, stderr
	return cmd, stdout, stderr
}

// run executes trackz and returns stdout, stderr and the exit code.
func (e *env) run(stdin string, args ...string) (string, string, int) {
	e.t.Helper()
	cmd, stdout, stderr := e.command(stdin, args...)
	err := cmd.Run()
	code := 0
	if ee, ok := err.(*exec.ExitError); ok {
		code = ee.ExitCode()
	} else if err != nil {
		e.t.Fatal(err)
	}
	return stdout.String(), stderr.String(), code
}

const testConfig = `
group_chat_id = -100123
default_channel = "training"

[channels.training]
thread_id = 42

[channels.misc]
thread_id = 7
`

func TestE2ETokenSetAndTest(t *testing.T) {
	e := newEnv(t)
	e.writeConfig(testConfig)

	out, errOut, code := e.run("123:secret\n", "token", "set")
	if code != 0 || !strings.Contains(out, "@trackz_test_bot") {
		t.Fatalf("token set: code %d, stdout %q, stderr %q", code, out, errOut)
	}
	tok, err := os.ReadFile(filepath.Join(e.dir, "data", "trackz", "token"))
	if err != nil || strings.TrimSpace(string(tok)) != "123:secret" {
		t.Fatalf("token file = %q, %v", tok, err)
	}
	cfg, _ := os.ReadFile(filepath.Join(e.dir, "config.toml"))
	if strings.Contains(string(cfg), "secret") || !strings.Contains(string(cfg), "trackz_test_bot") {
		t.Fatalf("config.toml after token set:\n%s", cfg)
	}

	tests := []struct {
		args       []string
		wantThread float64
	}{
		{[]string{"test"}, 42},
		{[]string{"test", "-c", "misc"}, 7},
	}
	for i, tt := range tests {
		out, errOut, code := e.run("", tt.args...)
		if code != 0 || !strings.Contains(out, "sent to channel") {
			t.Fatalf("%v: code %d, stdout %q, stderr %q", tt.args, code, out, errOut)
		}
		calls := e.fake.Calls("sendMessage")
		if len(calls) != i+1 {
			t.Fatalf("%v: sendMessage calls = %d, want %d", tt.args, len(calls), i+1)
		}
		p := calls[i].Params
		if p["chat_id"] != float64(-100123) || p["message_thread_id"] != tt.wantThread ||
			!strings.HasPrefix(p["text"].(string), "🔔 trackz test from ") {
			t.Errorf("%v: params = %v", tt.args, p)
		}
	}

	if out, errOut, code := e.run("", "token", "rm"); code != 0 {
		t.Fatalf("token rm: code %d, %q %q", code, out, errOut)
	}
	if _, errOut, code := e.run("", "test"); code != 1 || !strings.Contains(errOut, "trackz token set") {
		t.Fatalf("test without token: code %d, stderr %q", code, errOut)
	}
	if _, errOut, code := e.run("", "token", "set"); code != 1 || !strings.Contains(errOut, "no token given on stdin") {
		t.Fatalf("token set with empty stdin: code %d, stderr %q", code, errOut)
	}
}

func TestE2EErrors(t *testing.T) {
	tests := []struct {
		name    string
		config  string
		args    []string
		handle  func(string, map[string]any) (any, *telegramtest.Error)
		wantErr string
	}{
		{name: "typo", config: testConfig, args: []string{"-c", "trainign", "x"}, wantErr: `did you mean "training"`},
		{name: "unknown subcommand channel", config: testConfig, args: []string{"test", "-c", "nope"}, wantErr: "trackz setup channel nope"},
		{name: "not set up", args: []string{"test"}, wantErr: "trackz setup"},
		{name: "unknown run flag", args: []string{"-x", "ls"}, wantErr: "unknown flag -x"},
		{
			name: "topic deleted", config: testConfig, args: []string{"test"}, wantErr: "trackz setup channel training --recreate",
			handle: func(string, map[string]any) (any, *telegramtest.Error) {
				return nil, &telegramtest.Error{Code: 400, Description: "Bad Request: message thread not found"}
			},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			e := newEnv(t)
			e.fake.Handle = tt.handle
			if tt.config != "" {
				e.writeConfig(tt.config)
			}
			tokenFile := filepath.Join(e.dir, "data", "trackz", "token")
			if err := os.MkdirAll(filepath.Dir(tokenFile), 0o700); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(tokenFile, []byte("1:x\n"), 0o600); err != nil {
				t.Fatal(err)
			}

			out, errOut, code := e.run("", tt.args...)
			if code != 1 || !strings.Contains(errOut, tt.wantErr) {
				t.Fatalf("code %d, stdout %q, stderr %q; want exit 1 and stderr containing %q", code, out, errOut, tt.wantErr)
			}
		})
	}
}

func TestE2EVersion(t *testing.T) {
	e := newEnv(t)
	short, _, code := e.run("", "version")
	long, _, code2 := e.run("", "--version")
	v := strings.TrimSpace(short)
	if code != 0 || code2 != 0 || v == "" || strings.HasPrefix(v, "v") || strings.TrimSpace(long) != "trackz version "+v {
		t.Fatalf("version = %q, --version = %q; want the same version, without a leading v", short, long)
	}
}
