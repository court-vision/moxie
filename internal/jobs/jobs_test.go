package jobs

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/rs/zerolog"

	"github.com/court-vision/moxie/internal/contract"
	"github.com/court-vision/moxie/internal/notify"
	"github.com/court-vision/moxie/internal/store"
)

type table struct {
	morning store.Morning
	told    int
	err     error
	untold  error // noting them as told goes wrong
	silent  int
	next    *time.Time
}

func (f *table) Morning(context.Context) (store.Morning, error) { return f.morning, f.err }
func (f *table) ToldMorning(_ context.Context, m store.Morning) error {
	f.told += len(m.New) + len(m.Back)
	return f.untold
}
func (f *table) DropOldDays(context.Context) (int, error) { return 3, f.err }
func (f *table) Silence(context.Context) (int, *time.Time, error) {
	return f.silent, f.next, f.err
}
func (f *table) SilenceDue(context.Context) (*time.Time, error) { return f.next, f.err }

type inbox struct {
	got []notify.Message
	err error
}

func (i *inbox) Send(_ context.Context, m notify.Message) error {
	if i.err == nil {
		i.got = append(i.got, m)
	}
	return i.err
}

func all(f *table, i *inbox, now time.Time) Jobs {
	return Jobs{Store: f, Sender: i, Owners: []int{11, 12}, Log: zerolog.Nop(), Now: func() time.Time { return now }}
}

func TestWhenTheyAreDue(t *testing.T) {
	for now, want := range map[string][2]string{
		"2026-12-28T09:59:00Z": {"2026-12-28T10:00:00Z", "2026-12-28T12:10:00Z"}, // 5 AM and 7:10 AM in New York
		"2026-12-28T10:00:00Z": {"2026-12-29T10:00:00Z", "2026-12-28T12:10:00Z"},
		"2026-12-29T01:00:00Z": {"2026-12-29T10:00:00Z", "2026-12-29T12:10:00Z"}, // the evening before, there
		"2027-03-13T20:00:00Z": {"2027-03-14T09:00:00Z", "2027-03-14T11:10:00Z"}, // the clocks go forward that night
	} {
		at, _ := time.Parse(time.RFC3339, now)
		due, err := all(&table{}, nil, at).Timers(t.Context())
		if err != nil || len(due) != 2 || due[0].Job != contract.CleanUp || due[1].Job != contract.Morning {
			t.Fatalf("%+v", due)
		}
		for i := range want {
			if got := due[i].DueAt.Format(time.RFC3339); got != want[i] {
				t.Errorf("at %s, %s is due at %s and not %s", now, due[i].Job, got, want[i])
			}
		}
	}
}

func TestTheMorning(t *testing.T) {
	now := time.Date(2026, 12, 28, 12, 10, 0, 0, time.UTC)
	found := store.Morning{New: []store.Alert{{ID: 1, Title: "t", Do: "d"}}, Back: []store.Alert{{ID: 2, Title: "t", Do: "d"}}}
	run := func(f *table, i *inbox) (contract.JobDone, error) {
		return all(f, i, now).Run(t.Context(), contract.Morning)
	}

	f, i := &table{morning: found}, &inbox{}
	done, err := run(f, i)
	if err != nil || len(i.got) != 2 || f.told != 2 || !done.DueAt.Equal(now.AddDate(0, 0, 1)) || done.Did != "2 warnings told, 0 critical still open" {
		t.Errorf("%+v %v, %d sent, %d told", done, err, len(i.got), f.told)
	}
	f, i = &table{}, &inbox{}
	if done, err = run(f, i); err != nil || len(i.got) != 0 || done.Did != "nothing new" {
		t.Errorf("%+v %v, %d sent", done, err, len(i.got))
	}
	f, i = &table{morning: found}, &inbox{err: errors.New("502")}
	if _, err = run(f, i); err == nil || f.told != 0 {
		t.Errorf("one that didn't go out is told: %v, %d", err, f.told)
	}
	f, i = &table{morning: found, untold: errors.New("the database is away")}, &inbox{}
	if _, err = run(f, i); err == nil {
		t.Error("one that isn't noted as told is done")
	}
	if _, err = run(f, i); err == nil || i.got[0].Key != i.got[2].Key {
		t.Errorf("the next try has another key: %v, %v", err, i.got)
	}
	f = &table{morning: found}
	j := all(f, nil, now)
	j.Sender = nil
	if done, err = j.Run(t.Context(), contract.Morning); err != nil || f.told != 0 || done.Did != "nobody to tell" {
		t.Errorf("%+v %v, %d told", done, err, f.told)
	}
}

func TestTheCleanUp(t *testing.T) {
	now := time.Date(2026, 12, 28, 10, 0, 1, 0, time.UTC)
	if done, err := all(&table{}, nil, now).Run(t.Context(), contract.CleanUp); err != nil || done.Did != "the points of 3 days dropped" {
		t.Errorf("%+v %v", done, err)
	}
	if _, err := all(&table{err: errors.New("locked")}, nil, now).Run(t.Context(), contract.CleanUp); err == nil {
		t.Error("one that failed is done")
	}
}

func TestSilence(t *testing.T) {
	now := time.Date(2026, 12, 28, 10, 0, 0, 0, time.UTC)
	next := now.Add(3 * time.Hour)
	due, err := all(&table{next: &next}, nil, now).Timers(t.Context())
	if err != nil || len(due) != 3 || due[2] != (contract.Timer{Job: contract.Silence, DueAt: next}) {
		t.Errorf("%+v %v", due, err)
	}
	if _, err := all(&table{err: errors.New("locked")}, nil, now).Timers(t.Context()); err == nil {
		t.Error("the calendar hears that nothing can be silent, and we don't know")
	}
	for _, c := range []struct {
		table table
		want  contract.JobDone
		told  int
	}{
		{table{next: &next}, contract.JobDone{Did: "nothing has gone silent", DueAt: next}, 0},
		{table{next: &next, silent: 2}, contract.JobDone{Did: "2 gone silent", DueAt: next}, 1},
		{table{}, contract.JobDone{Did: "nothing has gone silent", DueAt: now.Add(24 * time.Hour)}, 0}, // its rules are gone
	} {
		told := 0
		j := all(&c.table, nil, now)
		j.Changed = func() { told++ }
		if done, err := j.Run(t.Context(), contract.Silence); err != nil || done != c.want || told != c.told {
			t.Errorf("%+v %v, told %d times", done, err, told)
		}
	}
	told := 0
	j := all(&table{err: errors.New("locked"), silent: 1}, nil, now)
	j.Changed = func() { told++ }
	if _, err := j.Run(t.Context(), contract.Silence); err == nil || told != 1 {
		t.Errorf("one that opened an alert and then failed: %v, told %d times", err, told)
	}
}
