package jobs

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"strings"
	"sync"
	"testing"
	"time"
)

// TestMain doubles as a helper process that owns a job until it is killed (see TestLiveness).
func TestMain(m *testing.M) {
	if os.Getenv("JOBS_TEST_OWNER") == "1" {
		j, err := New(Job{Channel: "c", Name: "owned elsewhere"})
		if err != nil {
			fmt.Println("error:", err)
			os.Exit(1)
		}
		fmt.Println(j.ID)
		select {} // hold the lock until killed
	}
	os.Exit(m.Run())
}

func isolate(t *testing.T) {
	t.Helper()
	t.Setenv("TRACKZ_STATE_DIR", t.TempDir())
}

func newJob(t *testing.T, j Job) *Job {
	t.Helper()
	job, err := New(j)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(job.Close)
	return job
}

func TestNewSaveLoad(t *testing.T) {
	isolate(t)
	j := newJob(t, Job{Channel: "ml", Name: "train", Argv: []string{"python", "t.py"}, Dir: "/tmp"})
	if len(j.ID) != 4 || j.State != Queued || j.PID != os.Getpid() || j.Enqueued.IsZero() {
		t.Fatalf("new job = %+v", j)
	}
	if err := j.Begin(); err != nil {
		t.Fatal(err)
	}
	got, err := Load(j.ID)
	if err != nil {
		t.Fatal(err)
	}
	if got.State != Running || got.Name != "train" || got.Channel != "ml" || strings.Join(got.Argv, " ") != "python t.py" ||
		got.Dir != "/tmp" || got.Started.IsZero() || !got.Enqueued.Equal(j.Enqueued) {
		t.Fatalf("loaded = %+v", got)
	}

	code := 3
	if err := j.Finish(Failed, &code); err != nil {
		t.Fatal(err)
	}
	j.Close()
	got, err = Load(j.ID)
	if err != nil || got.State != Failed || got.ExitCode == nil || *got.ExitCode != 3 || got.Finished.IsZero() {
		t.Fatalf("finished job = %+v, %v (a final state must survive its owner)", got, err)
	}

	if _, err := Load("zzzz"); err == nil || !strings.Contains(err.Error(), "trackz queue") {
		t.Fatalf("Load(missing) err = %v", err)
	}
}

func TestUniqueIDs(t *testing.T) {
	isolate(t)
	seen := map[string]bool{}
	for range 200 {
		j := newJob(t, Job{Channel: "c"})
		if seen[j.ID] {
			t.Fatalf("duplicate id %s", j.ID)
		}
		seen[j.ID] = true
	}
	all, err := List()
	if err != nil || len(all) != 200 {
		t.Fatalf("List() = %d jobs, %v", len(all), err)
	}
	for i := 1; i < len(all); i++ {
		if all[i].Enqueued.Before(all[i-1].Enqueued) {
			t.Fatal("List is not ordered by enqueue time")
		}
	}
}

func TestLostWhenOwnerCloses(t *testing.T) {
	isolate(t)
	j := newJob(t, Job{Channel: "c"})
	if got, _ := Load(j.ID); got.State != Queued {
		t.Fatalf("state = %s, want queued while owned", got.State)
	}
	j.Close()
	if got, _ := Load(j.ID); got.State != Lost {
		t.Fatalf("state = %s, want lost after the owner let go", got.State)
	}
}

func TestLiveness(t *testing.T) {
	isolate(t)
	owner := exec.Command(os.Args[0], "-test.run=^$")
	owner.Env = append(os.Environ(), "JOBS_TEST_OWNER=1")
	out, err := owner.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := owner.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { owner.Process.Kill(); owner.Wait() })
	id, err := bufio.NewReader(out).ReadString('\n')
	if err != nil {
		t.Fatal(err)
	}
	id = strings.TrimSpace(id)

	if j, err := Load(id); err != nil || j.State != Queued {
		t.Fatalf("job owned by a live process: %+v, %v", j, err)
	}
	owner.Process.Kill()
	owner.Wait()
	all, err := List()
	if err != nil || len(all) != 1 || all[0].State != Lost {
		t.Fatalf("after the owner died: %+v, %v", all, err)
	}
	if j, _ := read(id); j.State != Lost {
		t.Fatalf("lost state was not saved: %s", j.State)
	}
}

type waitLog struct {
	mu    sync.Mutex
	calls []string
}

func (w *waitLog) fn(name string) func(int, string) {
	return func(pos int, ahead string) {
		w.mu.Lock()
		defer w.mu.Unlock()
		w.calls = append(w.calls, fmt.Sprintf("%s:%d:%s", name, pos, ahead))
	}
}

func (w *waitLog) has(s string) bool {
	w.mu.Lock()
	defer w.mu.Unlock()
	for _, c := range w.calls {
		if c == s {
			return true
		}
	}
	return false
}

// waitUntil polls cond for up to 5s.
func waitUntil(t *testing.T, what string, cond func() bool) {
	t.Helper()
	for deadline := time.Now().Add(5 * time.Second); !cond(); time.Sleep(20 * time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for %s", what)
		}
	}
}

// next receives from order with a timeout.
func next(t *testing.T, order <-chan string) string {
	t.Helper()
	select {
	case got := <-order:
		return got
	case <-time.After(5 * time.Second):
		t.Fatal("timed out waiting for a job to acquire")
		return ""
	}
}

func TestAcquireFIFO(t *testing.T) {
	isolate(t)
	ctx := context.Background()
	newJob(t, Job{Channel: "q", Name: "watch", WatchPID: 1}) // enqueued first, but watch jobs never queue
	a, b, c := newJob(t, Job{Channel: "q", Name: "a"}), newJob(t, Job{Channel: "q", Name: "b"}), newJob(t, Job{Channel: "q", Name: "c"})
	other := newJob(t, Job{Channel: "other", Name: "other"})

	if err := a.Acquire(ctx, 1, nil); err != nil || a.State != Running {
		t.Fatalf("a: %v, state %s", err, a.State)
	}
	if err := other.Acquire(ctx, 1, nil); err != nil {
		t.Fatalf("a busy channel must not block another channel: %v", err)
	}

	var w waitLog
	order := make(chan string, 2)
	for _, j := range []*Job{c, b} { // started in reverse: the queue order must still be b, c
		go func() {
			if err := j.Acquire(ctx, 1, w.fn(j.Name)); err != nil {
				t.Error(err)
			}
			order <- j.Name
		}()
	}
	waitUntil(t, "waiting calls b:1:a and c:2:b", func() bool { return w.has("b:1:a") && w.has("c:2:b") })
	if err := a.Finish(Done, nil); err != nil {
		t.Fatal(err)
	}
	if got := next(t, order); got != "b" {
		t.Fatalf("first after a: %s, want b", got)
	}
	select {
	case got := <-order:
		t.Fatalf("%s started while b holds the only slot", got)
	case <-time.After(1500 * time.Millisecond):
	}
	if err := b.Finish(Done, nil); err != nil {
		t.Fatal(err)
	}
	if got := next(t, order); got != "c" {
		t.Fatalf("got %s, want c", got)
	}
}

func TestAcquireParallelAndCancel(t *testing.T) {
	isolate(t)
	a, b, c := newJob(t, Job{Channel: "q", Name: "a"}), newJob(t, Job{Channel: "q", Name: "b"}), newJob(t, Job{Channel: "q", Name: "c"})
	for _, j := range []*Job{a, b} {
		if err := j.Acquire(context.Background(), 2, nil); err != nil {
			t.Fatal(err)
		}
	}
	ctx, cancel := context.WithCancel(context.Background())
	var w waitLog
	done := make(chan error)
	go func() { done <- c.Acquire(ctx, 2, w.fn("c")) }()
	waitUntil(t, "waiting call c:1:b (first in line, no free slot)", func() bool { return w.has("c:1:b") })
	cancel()
	var err error
	select {
	case err = <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("Acquire did not return after cancel")
	}
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("err = %v, want context.Canceled", err)
	}
	if got, _ := Load(c.ID); got.State != Queued {
		t.Fatalf("cancelled job state = %s, want still queued (the caller finishes it)", got.State)
	}
}

func TestAcquireSlotFreedByDeadOwner(t *testing.T) {
	isolate(t)
	a, b := newJob(t, Job{Channel: "q", Name: "a"}), newJob(t, Job{Channel: "q", Name: "b"})
	if err := a.Acquire(context.Background(), 1, nil); err != nil {
		t.Fatal(err)
	}
	a.Close() // like a crash: no Finish, locks released
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	if err := b.Acquire(ctx, 1, nil); err != nil {
		t.Fatalf("b did not get the dead job's slot: %v", err)
	}
	if got, _ := Load(a.ID); got.State != Lost {
		t.Fatalf("a = %s, want lost", got.State)
	}
}

func TestPrune(t *testing.T) {
	isolate(t)
	old := newJob(t, Job{Channel: "c", Name: "old"})
	recent := newJob(t, Job{Channel: "c", Name: "recent"})
	active := newJob(t, Job{Channel: "c", Name: "active"})
	for _, j := range []*Job{old, recent} {
		if err := j.Finish(Done, nil); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(LogPath(j.ID), []byte("out"), 0o600); err != nil {
			t.Fatal(err)
		}
		j.Close()
	}
	old.Finished = time.Now().Add(-48 * time.Hour)
	active.Enqueued = old.Finished
	for _, j := range []*Job{old, active} {
		if err := j.Save(); err != nil {
			t.Fatal(err)
		}
	}

	if err := Prune(24 * time.Hour); err != nil {
		t.Fatal(err)
	}
	for _, p := range []string{recordPath(old.ID), LogPath(old.ID), lockPath(old.ID)} {
		if _, err := os.Stat(p); !errors.Is(err, os.ErrNotExist) {
			t.Errorf("%s not pruned: %v", p, err)
		}
	}
	for _, id := range []string{recent.ID, active.ID} {
		if _, err := Load(id); err != nil {
			t.Errorf("job %s pruned: %v", id, err)
		}
	}

	if err := Prune(0); err != nil {
		t.Fatal(err)
	}
	all, _ := List()
	if len(all) != 1 || all[0].ID != active.ID {
		t.Fatalf("after Prune(0): %+v, want only the active job", all)
	}
}

// Regression: a reader settling a job that finishes concurrently must not overwrite Done with Lost.
func TestSettleDoesNotOverwriteFinished(t *testing.T) {
	isolate(t)
	stop := make(chan struct{})
	var wg sync.WaitGroup
	for range 3 {
		wg.Go(func() {
			for {
				select {
				case <-stop:
					return
				default:
					_, _ = List()
				}
			}
		})
	}
	var ids []string
	for range 100 {
		j, err := New(Job{Channel: "c"})
		if err != nil {
			t.Fatal(err)
		}
		if err := j.Begin(); err != nil {
			t.Fatal(err)
		}
		if err := j.Finish(Done, nil); err != nil {
			t.Fatal(err)
		}
		j.Close()
		ids = append(ids, j.ID)
	}
	close(stop)
	wg.Wait()
	for _, id := range ids {
		if j, err := read(id); err != nil || j.State != Done {
			t.Fatalf("job %s = %v, %v; want done", id, j.State, err)
		}
	}
}
