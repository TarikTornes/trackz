// Package jobs stores job records and coordinates the per-channel queues between trackz processes.
// There is no daemon: every job is supervised by its own trackz process, which holds a lock on
// locks/<id>.lock for its whole life. The kernel drops the lock when that process dies, which
// makes "is this job still alive?" reliable without trusting PIDs.
package jobs

import (
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"golang.org/x/sys/unix"

	"github.com/TarikTornes/trackz/internal/config"
)

type State string

const (
	Queued    State = "queued"
	Running   State = "running"
	Done      State = "done"
	Failed    State = "failed"
	Cancelled State = "cancelled"
	Lost      State = "lost" // its trackz process died without recording a result
)

func (s State) Final() bool { return s != Queued && s != Running }

type Job struct {
	ID       string    `json:"id"`
	Channel  string    `json:"channel"`
	Name     string    `json:"name"`
	Argv     []string  `json:"argv,omitempty"`
	Shell    bool      `json:"shell,omitempty"` // Argv[0] is run with sh -c
	Dir      string    `json:"dir,omitempty"`
	WatchPID int       `json:"watch_pid,omitempty"` // set for `trackz watch` jobs
	State    State     `json:"state"`
	PID      int       `json:"pid"` // the supervising trackz process
	Enqueued time.Time `json:"enqueued"`
	Started  time.Time `json:"started,omitzero"`
	Finished time.Time `json:"finished,omitzero"`
	ExitCode *int      `json:"exit_code,omitempty"`

	lock *os.File // held while this process owns the job
	slot *os.File // held while the job occupies a queue slot
}

func dir(sub string) string       { return filepath.Join(config.StateDir(), sub) }
func recordPath(id string) string { return filepath.Join(dir("jobs"), id+".json") }
func lockPath(id string) string   { return filepath.Join(dir("locks"), "job-"+id+".lock") }
func LogPath(id string) string    { return filepath.Join(dir("logs"), id+".log") }

// New registers j as a queued job owned by this process.
func New(j Job) (*Job, error) {
	for _, d := range []string{"jobs", "logs", "locks"} {
		if err := os.MkdirAll(dir(d), 0o700); err != nil {
			return nil, err
		}
	}
	for attempt := 0; j.lock == nil; attempt++ {
		b := make([]byte, 2)
		if attempt > 100 { // 4-hex IDs are nearly used up (they're freed after 30 days)
			b = make([]byte, 4)
		}
		_, _ = rand.Read(b)
		id := hex.EncodeToString(b)
		// O_EXCL makes the lock file the claim on the ID.
		f, err := os.OpenFile(lockPath(id), os.O_CREATE|os.O_EXCL|os.O_RDWR, 0o600)
		if errors.Is(err, fs.ErrExist) {
			continue
		}
		if err != nil {
			return nil, err
		}
		// Locked before the first save, so the job can never be seen without a live owner.
		if err := unix.Flock(int(f.Fd()), unix.LOCK_EX|unix.LOCK_NB); err != nil {
			f.Close()
			return nil, err
		}
		j.ID, j.lock = id, f
	}
	j.State, j.PID, j.Enqueued = Queued, os.Getpid(), time.Now()
	return &j, j.Save()
}

// Adopt takes over a job whose lock was inherited from the process that created it (detach).
func Adopt(id string, lock *os.File) (*Job, error) {
	j, err := read(id)
	if err != nil {
		return nil, err
	}
	j.lock, j.PID = lock, os.Getpid()
	return j, j.Save()
}

// LockFile is the job's lock, to be inherited by a detached child.
func (j *Job) LockFile() *os.File { return j.lock }

func (j *Job) Save() error {
	b, err := json.MarshalIndent(j, "", "  ")
	if err != nil {
		return err
	}
	return config.WriteFile(recordPath(j.ID), b, 0o600)
}

// Begin marks the job as running.
func (j *Job) Begin() error {
	j.State, j.Started = Running, time.Now()
	return j.Save()
}

// Finish records the result and frees the queue slot; exitCode is nil when unknown.
func (j *Job) Finish(state State, exitCode *int) error {
	j.State, j.Finished, j.ExitCode = state, time.Now(), exitCode
	err := j.Save()
	if j.slot != nil {
		j.slot.Close()
		j.slot = nil
	}
	return err
}

// Close releases the job's locks; call it when this process is done with the job.
func (j *Job) Close() {
	for _, f := range []*os.File{j.slot, j.lock} {
		if f != nil {
			f.Close()
		}
	}
	j.slot, j.lock = nil, nil
}

// Load reads a job, marking it lost if its process died.
func Load(id string) (*Job, error) {
	j, err := read(id)
	if err != nil {
		return nil, err
	}
	return j, j.settle()
}

// List returns all jobs, oldest first, marking those whose process died as lost.
func List() ([]*Job, error) {
	entries, err := os.ReadDir(dir("jobs"))
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var out []*Job
	for _, e := range entries {
		id, ok := strings.CutSuffix(e.Name(), ".json")
		if !ok {
			continue
		}
		j, err := read(id)
		if err != nil {
			continue // removed concurrently, e.g. by a prune
		}
		if err := j.settle(); err != nil {
			return nil, err
		}
		out = append(out, j)
	}
	slices.SortFunc(out, func(a, b *Job) int {
		if c := a.Enqueued.Compare(b.Enqueued); c != 0 {
			return c
		}
		return strings.Compare(a.ID, b.ID)
	})
	return out, nil
}

// Prune deletes finished jobs (record, log and lock) that ended more than maxAge ago.
func Prune(maxAge time.Duration) error {
	all, err := List()
	if err != nil {
		return err
	}
	for _, j := range all {
		end := j.Finished
		if end.IsZero() {
			end = j.Enqueued
		}
		if j.State.Final() && time.Since(end) >= maxAge {
			for _, p := range []string{recordPath(j.ID), LogPath(j.ID), lockPath(j.ID)} {
				if err := os.Remove(p); err != nil && !errors.Is(err, fs.ErrNotExist) {
					return err
				}
			}
		}
	}
	return nil
}

func read(id string) (*Job, error) {
	b, err := os.ReadFile(recordPath(id))
	if errors.Is(err, fs.ErrNotExist) {
		return nil, fmt.Errorf("no job %q, see: trackz queue", id)
	}
	if err != nil {
		return nil, err
	}
	var j Job
	return &j, json.Unmarshal(b, &j)
}

func (j *Job) settle() error {
	if j.State.Final() || j.live() {
		return nil
	}
	// The owner may have finished since j was read: it saves the result before releasing the
	// lock, so a fresh read shows the final state if there is one.
	fresh, err := read(j.ID)
	if err != nil {
		return err
	}
	if *j = *fresh; j.State.Final() {
		return nil
	}
	j.State = Lost
	return j.Save()
}

// live reports whether some process holds the job's lock.
func (j *Job) live() bool {
	if j.lock != nil {
		return true
	}
	f, err := os.Open(lockPath(j.ID))
	if err != nil {
		return false
	}
	defer f.Close()
	return unix.Flock(int(f.Fd()), unix.LOCK_SH|unix.LOCK_NB) != nil
}
