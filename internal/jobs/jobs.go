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
	Morning(ctx context.Context) (store.Morning, error)
	ToldMorning(ctx context.Context, m store.Morning) error
	DropOldDays(ctx context.Context) (int, error)
	// Silence says how many it opened also when it then fails
	Silence(ctx context.Context) (opened int, next *time.Time, err error)
	SilenceDue(ctx context.Context) (*time.Time, error)
}

type Jobs struct {
	Store  Store
	Sender notify.Sender // nil: there is nobody to send with yet
	Owners []int
	Page   string
	Log    zerolog.Logger
	Now    func() time.Time
	// Changed is called when an alert opened.
	Changed func()
}

// at is when each that has an hour of its own comes round, by the clock in New York.
var at = map[contract.Job]time.Duration{
	contract.CleanUp: 5 * time.Hour,
	// The data checks run at 7, and what they find is in it
	contract.Morning: 7*time.Hour + 10*time.Minute,
}

// Timers is when each job is due. The look for silence has no hour of its own, and none at all while nothing has a rule for it.
func (j Jobs) Timers(ctx context.Context) ([]contract.Timer, error) {
	var out []contract.Timer
	for _, job := range []contract.Job{contract.CleanUp, contract.Morning} {
		out = append(out, contract.Timer{Job: job, DueAt: j.next(job)})
	}
	due, err := j.Store.SilenceDue(ctx)
	if err != nil {
		return nil, err
	}
	if due != nil {
		out = append(out, contract.Timer{Job: contract.Silence, DueAt: due.UTC()})
	}
	return out, nil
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
	var done contract.JobDone
	var err error
	switch job {
	case contract.Silence:
		done, err = j.silence(ctx)
	case contract.CleanUp:
		done.Did, err = j.cleanUp(ctx)
	default:
		done.Did, err = j.morning(ctx)
	}
	if err != nil {
		return contract.JobDone{}, err
	}
	if job != contract.Silence {
		done.DueAt = j.next(job)
	}
	j.Log.Info().Str("job", string(job)).Str("did", done.Did).Msg("job_done")
	return done, nil
}

// silence says when the next one can be. With no rule left, that is tomorrow: the calendar asks for the timers before then, and
// finds none.
func (j Jobs) silence(ctx context.Context) (contract.JobDone, error) {
	opened, next, err := j.Store.Silence(ctx)
	if opened > 0 {
		j.Changed()
	}
	if err != nil {
		return contract.JobDone{}, err
	}
	due := j.Now().Add(24 * time.Hour)
	if next != nil {
		due = *next
	}
	did := "nothing has gone silent"
	if opened > 0 {
		did = fmt.Sprintf("%d gone silent", opened)
	}
	return contract.JobDone{Did: did, DueAt: due.UTC()}, nil
}

func (j Jobs) morning(ctx context.Context) (string, error) {
	if j.Sender == nil || len(j.Owners) == 0 {
		return "nobody to tell", nil
	}
	found, err := j.Store.Morning(ctx)
	if err != nil {
		return "", err
	}
	message, any := notify.Morning(found, j.Page)
	if !any {
		return "nothing new", nil
	}
	if err := notify.SendToAll(ctx, j.Sender, j.Owners, message); err != nil {
		return "", err
	}
	// Should this fail, the next try tells of the same ones under the same key, and arrives once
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
