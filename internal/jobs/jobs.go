// Package jobs is the work of this service that comes round by the calendar. Nothing in it waits for its time: gofer's
// calendar has each job run when it is due, and the answer says when that is again.
package jobs

import (
	"context"
	"fmt"
	"time"

	"github.com/rs/zerolog"

	"github.com/court-vision/moxie/internal/contract"
	"github.com/court-vision/moxie/internal/notify"
	"github.com/court-vision/moxie/internal/store"
)

type Store interface {
	Morning(ctx context.Context, today time.Time) (store.Morning, error)
	ToldMorning(ctx context.Context, m store.Morning) error
	DropOldDays(ctx context.Context) (int, error)
}

type Jobs struct {
	Store  Store
	Sender notify.Sender // nil: there is nobody to send with yet
	Owners []int
	Page   string
	Log    zerolog.Logger
	Now    func() time.Time
}

// at is when each comes round, by the clock in New York.
var at = map[contract.Job]time.Duration{
	contract.CleanUp: 5 * time.Hour,
	// The data checks run at 7, and what they find is in it
	contract.Morning: 7*time.Hour + 10*time.Minute,
}

// Timers is when each job is due.
func (j Jobs) Timers() []contract.Timer {
	var out []contract.Timer
	for _, job := range []contract.Job{contract.CleanUp, contract.Morning} {
		out = append(out, contract.Timer{Job: job, DueAt: j.next(job)})
	}
	return out
}

func (j Jobs) next(job contract.Job) time.Time {
	now := j.Now().In(notify.Eastern)
	hour, minute := int(at[job].Hours()), int(at[job].Minutes())%60
	due := time.Date(now.Year(), now.Month(), now.Day(), hour, minute, 0, 0, notify.Eastern)
	if !due.After(now) {
		due = time.Date(now.Year(), now.Month(), now.Day()+1, hour, minute, 0, 0, notify.Eastern)
	}
	return due.UTC()
}

// Run runs one. An error means that it is worth another try.
func (j Jobs) Run(ctx context.Context, job contract.Job) (contract.JobDone, error) {
	run := j.morning
	if job == contract.CleanUp {
		run = j.cleanUp
	}
	did, err := run(ctx)
	if err != nil {
		return contract.JobDone{}, err
	}
	j.Log.Info().Str("job", string(job)).Str("did", did).Msg("job_done")
	return contract.JobDone{Did: did, DueAt: j.next(job)}, nil
}

func (j Jobs) morning(ctx context.Context) (string, error) {
	if j.Sender == nil || len(j.Owners) == 0 {
		return "nobody to tell", nil
	}
	now := j.Now().In(notify.Eastern)
	found, err := j.Store.Morning(ctx, time.Date(now.Year(), now.Month(), now.Day(), 0, 0, 0, 0, notify.Eastern))
	if err != nil {
		return "", err
	}
	message, any := notify.Morning(found, j.Page, now)
	if !any {
		return "nothing new", nil
	}
	if err := notify.SendToAll(ctx, j.Sender, j.Owners, message); err != nil {
		return "", err
	}
	// Should this fail, the next try has the same key, and arrives once
	if err := j.Store.ToldMorning(ctx, found); err != nil {
		return "", err
	}
	return fmt.Sprintf("%d warnings told, %d critical still open", len(found.New)+len(found.Back), len(found.Critical)), nil
}

func (j Jobs) cleanUp(ctx context.Context) (string, error) {
	days, err := j.Store.DropOldDays(ctx)
	if err != nil {
		return "", err
	}
	return fmt.Sprintf("the points of %d days dropped", days), nil
}
