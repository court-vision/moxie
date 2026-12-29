package store

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/court-vision/moxie/internal/contract"
)

// at has the store think that it is so late, and that it has been there for long.
func (s *Store) at(now time.Time) {
	s.now = func() time.Time { return now }
	s.deaf = now.Add(-time.Hour)
}

func silent(hours int, subjects ...string) contract.Rule {
	return contract.Rule{Kind: contract.Silent, Count: 1, Hours: hours, Subjects: subjects, Level: contract.Critical,
		Title: "It no longer runs", Do: "Look."}
}

func (s *Store) mustLook(t *testing.T) (int, time.Duration) {
	t.Helper()
	opened, next, err := s.Silence(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if next == nil {
		return opened, 0
	}
	return opened, next.Sub(s.now())
}

func TestOneThatNoLongerRuns(t *testing.T) {
	s, db := open(t)
	start := now().Add(-40 * time.Hour)
	s.at(start)
	if opened, next := s.mustLook(t); opened != 0 || next != 0 {
		t.Errorf("without a rule, %d opened and the next look is in %s", opened, next)
	}
	builds := contract.Metric{Name: "engine.build", About: "a build", Rules: []contract.Rule{silent(26)}}
	s.mustSay(t, builds)
	if due, err := s.SilenceDue(t.Context()); err != nil || due == nil || !due.Equal(start.Add(26*time.Hour)) {
		t.Errorf("a new rule is due at %v, %v", due, err)
	}
	// It ran, and that it was refused or failed is a sign of life too
	s.mustTake(t, point("engine.build", "one", contract.OK, start.Add(-time.Hour)), point("engine.build", "two", contract.Refused, start))
	s.at(start.Add(2 * time.Hour))
	s.mustTake(t, point("engine.build", "", contract.Failed, start.Add(2*time.Hour)))
	s.at(start.Add(27 * time.Hour))
	s.mustSay(t, builds) // a deploy, which starts nothing over
	if opened, next := s.mustLook(t); opened != 0 || next != time.Hour {
		t.Errorf("%d opened, the next look is in %s", opened, next)
	}
	s.at(start.Add(28*time.Hour - time.Minute))
	if opened, next := s.mustLook(t); opened != 0 || next != together {
		t.Errorf("right before, %d opened, the next look is in %s", opened, next)
	}
	s.at(start.Add(28 * time.Hour))
	if opened, next := s.mustLook(t); opened != 1 || next != 26*time.Hour {
		t.Errorf("%d opened, the next look is in %s", opened, next)
	}
	if opened, _ := s.mustLook(t); opened != 0 {
		t.Error("it opened twice")
	}
	untold, err := s.Untold(t.Context())
	if err != nil || len(untold) != 1 {
		t.Fatalf("%v %+v", err, untold)
	}
	if a := untold[0]; a.Kind != contract.Silent || a.Why != "nothing for 26 hours" || !a.OpenedAt.Equal(start.Add(2*time.Hour)) || a.Failures != 0 || a.Subject != "" {
		t.Errorf("%+v", a)
	}
	if s.mustTake(t, point("engine.build", "one", contract.OK, start)).Changed {
		t.Error("one from long ago, which comes late, ends it")
	}
	s.at(start.Add(30 * time.Hour))
	if !s.mustTake(t, point("engine.build", "one", contract.Failed, start.Add(30*time.Hour))).Changed {
		t.Error("it ran, and it is still open")
	}
	if got := one[string](t, db, `SELECT closed_by || ' ' || (closed_at - opened_at) FROM ops.alerts`); got != "well 1 day 04:00:00" {
		t.Errorf("closed %s", got)
	}
}

func TestSilenceOfSomeSubjects(t *testing.T) {
	s, db := open(t)
	start := now().Add(-60 * time.Hour)
	s.at(start)
	m := contract.Metric{Name: "job.run", About: "a job", Rules: []contract.Rule{silent(3, "news", "schedule"), silent(48)}}
	s.mustSay(t, m)
	s.at(start.Add(2 * time.Hour))
	s.mustTake(t, point("job.run", "news", contract.OK, s.now()), point("job.run", "another", contract.OK, s.now()))
	s.at(start.Add(3 * time.Hour))
	if opened, next := s.mustLook(t); opened != 1 || next != 2*time.Hour {
		t.Errorf("%d opened, the next look is in %s", opened, next)
	}
	const open = `SELECT coalesce(string_agg(subject, ',' ORDER BY subject), '') FROM ops.alerts WHERE closed_at IS NULL`
	if got := one[string](t, db, open); got != "schedule" {
		t.Errorf("open for %q", got)
	}
	// A service that says its list without it, and with it again soon after: an older build, for a moment
	s.mustSay(t)
	if opened, next := s.mustLook(t); opened != 0 || next != 0 {
		t.Errorf("one that is off the list: %d opened, the next look is in %s", opened, next)
	}
	if _, err := db.Exec(t.Context(), `UPDATE ops.metrics SET gone_at = $1`, s.now()); err != nil {
		t.Fatal(err)
	}
	s.at(start.Add(3*time.Hour + 10*time.Minute))
	s.mustSay(t, m)
	if opened, _ := s.mustLook(t); opened != 1 {
		t.Errorf("back on the list, %d opened", opened)
	}
	// Gone for long, it starts over
	s.mustSay(t)
	if _, err := db.Exec(t.Context(), `UPDATE ops.metrics SET gone_at = $1`, s.now()); err != nil {
		t.Fatal(err)
	}
	s.at(start.Add(30 * time.Hour))
	s.mustSay(t, m)
	if opened, next := s.mustLook(t); opened != 0 || next != 3*time.Hour {
		t.Errorf("after a day off the list %d opened, the next look is in %s", opened, next)
	}
	// The same ones in another order are the same
	m.Rules = []contract.Rule{silent(3, "schedule", "news")}
	s.at(start.Add(31 * time.Hour))
	s.mustSay(t, m)
	if opened, next := s.mustLook(t); opened != 0 || next != 2*time.Hour {
		t.Errorf("in another order %d opened, the next look is in %s", opened, next)
	}
	// Another limit starts over
	m.Rules = []contract.Rule{silent(4, "news", "schedule")}
	s.at(start.Add(33 * time.Hour))
	s.mustSay(t, m)
	if opened, next := s.mustLook(t); opened != 0 || next != 4*time.Hour {
		t.Errorf("with another limit %d opened, the next look is in %s", opened, next)
	}
}

func TestNothingIsSilentWhileWeCouldntHear(t *testing.T) {
	s, _ := open(t)
	start := now().Add(-5 * time.Hour)
	s.at(start)
	s.mustSay(t, contract.Metric{Name: "m", About: "a thing", Rules: []contract.Rule{silent(3)}})
	s.at(start.Add(4 * time.Hour))
	s.deaf = s.now().Add(-time.Minute) // we just started, and what a sender held may still come
	if opened, next := s.mustLook(t); opened != 0 || next != time.Minute {
		t.Errorf("%d opened, the next look is in %s", opened, next)
	}
	s.deaf = s.now().Add(-catchUp)
	if opened, _ := s.mustLook(t); opened != 1 {
		t.Errorf("%d opened", opened)
	}
	s.pool.Close()
	if _, err := s.Take(t.Context(), contract.Points{Service: "backend"}); err == nil {
		t.Error("a batch was saved without a database")
	}
	if !s.deaf.Equal(s.now()) {
		t.Error("a batch that couldn't be saved is forgotten")
	}
	if _, _, err := s.Silence(t.Context()); err != nil {
		t.Errorf("a look so soon after asks the database: %v", err)
	}
	s.deaf = s.now().Add(-catchUp)
	if _, _, err := s.Silence(t.Context()); err == nil || errors.Is(err, t.Context().Err()) {
		t.Errorf("without a database: %v", err)
	}
}

func TestABatchThatIsLostWhileALookWaitsForIt(t *testing.T) {
	s, db := open(t)
	start := now().Add(-5 * time.Hour)
	s.at(start)
	s.mustSay(t, contract.Metric{Name: "m", About: "a thing", Rules: []contract.Rule{silent(3)}})
	late := start.Add(4 * time.Hour)
	s.at(late)
	s.mustTake(t, point("another", "", contract.OK, late)) // so the day has its table
	inTheWay, err := db.Begin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = inTheWay.Rollback(context.Background()) }()
	if _, err := inTheWay.Exec(t.Context(), `LOCK TABLE ops.metric_points IN ACCESS EXCLUSIVE MODE`); err != nil {
		t.Fatal(err)
	}
	waits := func(kind string) {
		t.Helper()
		for range 2000 {
			if one[int](t, db, `
				SELECT count(*) FROM pg_locks
				WHERE locktype = $1 AND NOT granted AND database = (SELECT oid FROM pg_database WHERE datname = current_database())`, kind) > 0 {
				return
			}
			time.Sleep(5 * time.Millisecond)
		}
		t.Fatalf("nobody waits for a lock of the kind %s", kind)
	}
	ctx, lose := context.WithCancel(t.Context())
	lost := make(chan error, 1)
	go func() {
		_, err := s.Take(ctx, contract.Points{Service: "backend", Points: []contract.Point{point("m", "", contract.OK, late)}})
		lost <- err
	}()
	waits("relation") // it has the service's lock, and can't save
	type found struct {
		opened int
		next   *time.Time
		err    error
	}
	looked := make(chan found, 1)
	go func() {
		opened, next, err := s.Silence(t.Context())
		looked <- found{opened, next, err}
	}()
	waits("advisory")
	lose()
	if err := <-lost; err == nil {
		t.Fatal("it was saved")
	}
	if err := inTheWay.Rollback(t.Context()); err != nil {
		t.Fatal(err)
	}
	if got := <-looked; got.err != nil || got.opened != 0 || got.next == nil || got.next.Sub(late) > together {
		t.Errorf("%+v", got)
	}
}

func TestOneServiceThatCantBeLookedAt(t *testing.T) {
	s, db := open(t)
	start := now().Add(-5 * time.Hour)
	s.at(start)
	s.mustSay(t, contract.Metric{Name: "m", About: "a thing", Rules: []contract.Rule{silent(3)}})
	if _, err := db.Exec(t.Context(), `
		INSERT INTO ops.metrics SELECT (jsonb_populate_record(m, '{"service": "later", "rules": [{"kind": "silent", "hours": "no number"}]}')).*
		FROM ops.metrics AS m`); err != nil {
		t.Fatal(err)
	}
	s.at(start.Add(4 * time.Hour))
	opened, _, err := s.Silence(t.Context())
	if err == nil || opened != 1 || one[int](t, db, `SELECT count(*) FROM ops.alerts`) != 1 {
		t.Errorf("%d opened, %v", opened, err)
	}
}
