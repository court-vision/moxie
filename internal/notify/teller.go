package notify

import (
	"context"
	"errors"
	"sync"
	"time"

	"github.com/court-vision/typestry/go/notifier"
	"github.com/rs/zerolog"

	"github.com/court-vision/moxie/internal/store"
)

// Alerts is where the alerts are that nobody has heard of.
type Alerts interface {
	Untold(ctx context.Context) ([]store.Alert, error)
	Told(ctx context.Context, id int64, closed bool) error
}

// Teller tells the owners about every alert, and doesn't let go of one until it went out. It runs only while there is
// something to tell: a change wakes it, and it tries again, further and further apart, until all of it is told.
type Teller struct {
	Alerts Alerts
	Sender Sender // nil: there is nobody to send with yet, and alerts are only kept
	Owners []int
	Page   string // where an alert opens
	Log    zerolog.Logger
	Waits  []time.Duration // between tries; the last one is for every try after

	mu      sync.Mutex
	running bool
	again   bool
	done    sync.WaitGroup
}

// DefaultWaits is up to a minute apart.
var DefaultWaits = []time.Duration{2 * time.Second, 5 * time.Second, 15 * time.Second, 30 * time.Second, time.Minute}

// Wake has it look at what is untold. It returns at once.
func (t *Teller) Wake(ctx context.Context) {
	if t.Sender == nil || len(t.Owners) == 0 {
		return
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.running {
		t.again = true
		return
	}
	t.running = true
	t.done.Add(1)
	go t.run(ctx)
}

// Wait returns once it has nothing left to do, or ctx of its Wake has ended.
func (t *Teller) Wait() { t.done.Wait() }

func (t *Teller) run(ctx context.Context) {
	defer t.done.Done()
	refused := map[string]bool{} // by key: these aren't asked again until something wakes this
	for try := 0; ; {
		all := t.tell(ctx, refused)
		t.mu.Lock()
		if (all && !t.again) || ctx.Err() != nil {
			t.running = false
			t.mu.Unlock()
			return
		}
		if t.again {
			clear(refused)
		}
		t.again = false
		t.mu.Unlock()
		if all {
			try = 0
			continue
		}
		wait := t.Waits[min(try, len(t.Waits)-1)]
		try++
		select {
		case <-ctx.Done():
		case <-time.After(wait):
		}
	}
}

// tell goes through what is untold once, and says whether all of it went out.
func (t *Teller) tell(ctx context.Context, refused map[string]bool) bool {
	alerts, err := t.Alerts.Untold(ctx)
	if err != nil {
		t.Log.Error().Err(err).Msg("untold_alerts_unreadable")
		return false
	}
	all := true
	for _, a := range alerts {
		closed := a.ClosedAt != nil
		message := Opened(a, t.Page)
		if closed {
			message = Closed(a, t.Page)
		}
		if refused[message.Key] {
			continue
		}
		if err := SendToAll(ctx, t.Sender, t.Owners, message); err != nil {
			t.Log.Error().Err(err).Int64("alert", a.ID).Bool("closed", closed).Msg("alert_not_sent")
			if refused[message.Key] = errors.Is(err, ErrRefused); !refused[message.Key] {
				all = false
			}
			continue
		}
		if err := t.Alerts.Told(ctx, a.ID, closed); err != nil {
			// It is sent again with the same key, and arrives once
			t.Log.Error().Err(err).Int64("alert", a.ID).Msg("alert_sent_not_noted")
			all = false
			continue
		}
		t.Log.Info().Int64("alert", a.ID).Str("metric", a.Metric).Bool("closed", closed).Msg("alert_sent")
	}
	return all
}

// SendToAll sends one message to each owner, and tries every one of them.
func SendToAll(ctx context.Context, sender Sender, owners []int, m Message) error {
	var first error
	for _, owner := range owners {
		m.UserID = notifier.UserID(owner)
		if err := sender.Send(ctx, m); err != nil && (first == nil || errors.Is(first, ErrRefused)) {
			first = err
		}
	}
	return first
}
