package metrics

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"sync"
	"time"

	"github.com/court-vision/typestry/go/metrics"
)

// Run is something that is being timed. Make it with Begin, and have End say how it ended.
type Run struct {
	metric *Metric
	began  time.Time

	mu      sync.Mutex
	more    []More
	outcome metrics.Outcome // what the code said of it itself
	why     string
	over    bool
}

// Begin times what comes until End, which says how it ended:
//
//	func (s *Sender) Send(ctx context.Context, move Move) (err error) {
//		run := moves.Begin(metrics.On("pickup"), metrics.Label("team", move.Team))
//		defer run.End(&err)
//
// It went well unless there is an error, or a panic, which goes on as if this weren't here. An error's reason is its type and not
// what it says, which may be a person's or a provider's words. Where that isn't enough, Refused and Failed say more. The value is
// how long it took, if the metric's unit is ms or s. One whose context was canceled was called off, which is a normal no.
func (m *Metric) Begin(more ...More) *Run {
	return &Run{metric: m, began: time.Now(), more: slices.Clone(more)}
}

// Say is what else there is to say of it, once that is known. A Value stands in for how long it took.
func (r *Run) Say(more ...More) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.more = append(r.more, more...)
}

// Refused: it was a normal no, whether or not an error says so too.
func (r *Run) Refused(why string) { r.ends(metrics.OutcomeRefused, why) }

// Failed: it went wrong, whether or not an error says so too.
func (r *Run) Failed(why string) { r.ends(metrics.OutcomeFailed, why) }

func (r *Run) ends(outcome metrics.Outcome, why string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.outcome, r.why = outcome, why
}

// LeaveOut: it wasn't one of these after all, such as when there was nothing to do.
func (r *Run) LeaveOut() {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.over = true
}

// End says how it ended, by the error that err points to, if any. It has to be what is deferred, and not something in it, to see a
// panic. Only the first one counts.
func (r *Run) End(err *error) {
	took := time.Since(r.began)
	broke := recover()
	if err == nil {
		err = new(error)
	}
	r.end(took, *err, broke != nil)
	if broke != nil {
		panic(broke)
	}
}

func (r *Run) end(took time.Duration, err error, broke bool) {
	r.mu.Lock()
	over, outcome, why, said := r.over, r.outcome, r.why, slices.Clone(r.more)
	r.over = true
	r.mu.Unlock() // an error's own code runs from here on, and may have more to say of the run
	switch {
	case over:
		return
	case outcome != "":
	case broke:
		outcome, why = metrics.OutcomeFailed, "it panicked"
	default:
		outcome, why = ended(err)
	}
	var more []More
	switch r.metric.unit {
	case "ms":
		more = append(more, Took(took))
	case "s":
		more = append(more, Value(took.Seconds()))
	}
	r.metric.add(outcome, why, append(more, said...))
}

// ended is how something ended, by its error. Asking an error what is in it runs code of its own, which panics on a nil of its type
// that was returned as an error. That error was the caller's to hand on, and must not end in a panic because it is measured.
func ended(err error) (outcome metrics.Outcome, why string) {
	defer func() {
		if recover() != nil {
			outcome, why = metrics.OutcomeFailed, fmt.Sprintf("%T", err)
		}
	}()
	switch {
	case err == nil:
		return metrics.OutcomeOk, ""
	case errors.Is(err, context.Canceled):
		return metrics.OutcomeRefused, "called off"
	default:
		return metrics.OutcomeFailed, kind(err)
	}
}

// kind is an error's type, without what wraps it. One that has only words has no type to tell.
func kind(err error) string {
	if errors.Is(err, context.DeadlineExceeded) {
		return "it took too long"
	}
	for inside := err; inside != nil; inside = errors.Unwrap(inside) {
		err = inside
	}
	switch name := fmt.Sprintf("%T", err); name {
	case "*errors.errorString", "*fmt.wrapError", "*fmt.wrapErrors", "*errors.joinError":
		return "an error"
	default:
		return name
	}
}
