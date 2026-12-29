package metrics_test

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"testing"
	"time"

	"github.com/court-vision/moxie/clients/go/metrics"
)

func TestHowARunEnds(t *testing.T) {
	full := errors.New("the roster of somebody is full")
	for name, c := range map[string]struct {
		err     error
		outcome string
		why     string
	}{
		"well":               {nil, "ok", ""},
		"words alone":        {full, "failed", "an error"},
		"wrapped":            {fmt.Errorf("move: %w", &fs.PathError{Op: "open", Path: "/home/somebody", Err: full}), "failed", "an error"},
		"a type of its own":  {fmt.Errorf("move: %w", fs.ErrInvalid), "failed", "an error"},
		"a type with a name": {fmt.Errorf("move: %w", codeError(502)), "failed", "metrics_test.codeError"},
		"many":               {errors.Join(full, full), "failed", "an error"},
		"it is given up":     {fmt.Errorf("move: %w", context.Canceled), "refused", "called off"},
		"it takes too long":  {fmt.Errorf("move: %w", context.DeadlineExceeded), "failed", "it took too long"},
	} {
		points := recorded(t, func() {
			err := func() (err error) {
				defer moves.Begin(metrics.On("pickup")).End(&err)
				return c.err
			}()
			if err != c.err {
				t.Errorf("%s: it hands back %v", name, err)
			}
		})
		if len(points) != 1 || string(points[0].Outcome) != c.outcome || why(points[0]) != c.why || points[0].Value == nil {
			t.Errorf("%s: %+v, %q", name, points, why(points[0]))
		}
	}
}

// A nil of a type of its own is an error to whoever gets it, and asking it for what is in it panics.
type wrapped struct{ inside error }

func (w *wrapped) Error() string { return "somebody's words" }
func (w *wrapped) Unwrap() error { return w.inside }

func TestAnErrorThatCantBeAsked(t *testing.T) {
	points := recorded(t, func() {
		err := func() (err error) {
			defer moves.Begin().End(&err)
			var none *wrapped
			return none
		}()
		if none, is := err.(*wrapped); !is || none != nil {
			t.Errorf("it hands back %#v", err)
		}
	})
	if len(points) != 1 || string(points[0].Outcome) != "failed" || why(points[0]) != "*metrics_test.wrapped" {
		t.Errorf("%+v, %q", points, why(points[0]))
	}
}

type codeError int

func (c codeError) Error() string { return fmt.Sprintf("answered %d to somebody", int(c)) }

func why(p metrics.Point) string {
	if p.Why == nil {
		return ""
	}
	return *p.Why
}

func TestAPanicGoesOn(t *testing.T) {
	points := recorded(t, func() {
		defer func() {
			if odd := recover(); odd != "somebody's words" {
				t.Errorf("what goes on is %v", odd)
			}
		}()
		defer moves.Begin().End(nil)
		panic("somebody's words")
	})
	if len(points) != 1 || points[0].Outcome != "failed" || why(points[0]) != "it panicked" {
		t.Errorf("%+v", points)
	}
}

func TestARunIsToldOnce(t *testing.T) {
	first := []metrics.More{metrics.On("pickup")}
	points := recorded(t, func() {
		run := moves.Begin(first...)
		run.Say(metrics.Took(time.Second), metrics.Label("team", 25))
		run.Refused("roster is full")
		run.End(nil)
		run.End(nil)
	})
	if len(points) != 1 || *points[0].Value != 1000 || points[0].Labels["team"] != "25" || why(points[0]) != "roster is full" {
		t.Errorf("%+v", points)
	}
}

func TestARuleThatTheProxyWouldntTake(t *testing.T) {
	for name, spec := range map[string]metrics.Spec{
		"fewer than it counts": {Often: []metrics.Often{{Count: 3, Of: 2, Level: metrics.Warning, Title: "t", Do: "d"}}},
		"none to look at":      {Over: []metrics.Over{{Limit: 1, Count: 1, Level: metrics.Warning, Title: "t", Do: "d"}}},
		"no hours":             {Silent: []metrics.Silent{{Level: metrics.Warning, Title: "t", Do: "d"}}},
		"nothing to do":        {Silent: []metrics.Silent{{Hours: 26, Level: metrics.Warning, Title: "t"}}},
	} {
		func() {
			defer func() {
				if recover() == nil {
					t.Errorf("%s: it is taken", name)
				}
			}()
			spec.Name, spec.About = "rules.wrong", "A thing"
			metrics.New(spec)
		}()
	}
}

// talkative has more to say of the run once somebody asks what it is.
type talkative struct{ run *metrics.Run }

func (talkative) Error() string { return "somebody's words" }
func (e talkative) Is(error) bool {
	e.run.Say(metrics.Label("lane", "late"))
	return false
}

func TestAnErrorThatSaysMoreOfTheRun(t *testing.T) {
	m := metrics.New(metrics.Spec{Name: "test.talkative", About: "A thing"})
	points := recorded(t, func() {
		run := m.Begin(metrics.Label("team", 25))
		var err error = talkative{run}
		run.End(&err)
	})
	if len(points) != 1 || points[0].Outcome != "failed" || why(points[0]) != "metrics_test.talkative" {
		t.Errorf("%+v", points)
	}
}
