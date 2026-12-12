package jobs

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"time"

	"golang.org/x/sys/unix"
)

// Acquire blocks until j is first in its channel's queue and one of the channel's maxParallel
// slots is free, then marks it running. Slots are locks held until Finish, so a crashed job frees
// its slot automatically. waiting is called on every poll while the job waits.
func (j *Job) Acquire(ctx context.Context, maxParallel int, waiting func(pos int, ahead string)) error {
	mu, err := openLock("channel-" + j.Channel + ".lock")
	if err != nil {
		return err
	}
	defer mu.Close()
	for {
		if err := unix.Flock(int(mu.Fd()), unix.LOCK_EX); err != nil {
			return err
		}
		pos, ahead, err := j.tryClaim(maxParallel)
		_ = unix.Flock(int(mu.Fd()), unix.LOCK_UN)
		if err != nil || pos == 0 {
			return err
		}
		if waiting != nil {
			waiting(pos, ahead)
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(time.Second):
		}
	}
}

// tryClaim takes a slot if j is next in line. Otherwise it returns j's queue position (1-based)
// and the job it waits for. Must be called with the channel lock held.
func (j *Job) tryClaim(maxParallel int) (int, string, error) {
	all, err := List()
	if err != nil {
		return 0, "", err
	}
	var queue []*Job
	var running string
	for _, o := range all {
		if o.Channel != j.Channel || o.WatchPID != 0 {
			continue
		}
		switch o.State {
		case Queued:
			queue = append(queue, o)
		case Running:
			running = o.Name
		case Done, Failed, Cancelled, Lost:
		}
	}
	i := slices.IndexFunc(queue, func(o *Job) bool { return o.ID == j.ID })
	if i < 0 {
		return 0, "", errors.New("job is no longer queued")
	}
	if i == 0 {
		for k := range maxParallel {
			f, err := openLock(fmt.Sprintf("channel-%s.slot%d", j.Channel, k))
			if err != nil {
				return 0, "", err
			}
			if unix.Flock(int(f.Fd()), unix.LOCK_EX|unix.LOCK_NB) == nil {
				j.slot = f
				return 0, "", j.Begin()
			}
			f.Close()
		}
		return 1, running, nil
	}
	return i + 1, queue[i-1].Name, nil
}

func openLock(name string) (*os.File, error) {
	return os.OpenFile(filepath.Join(dir("locks"), name), os.O_CREATE|os.O_RDWR, 0o600)
}
