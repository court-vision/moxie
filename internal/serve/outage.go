package serve

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"time"

	"github.com/court-vision/typestry/go/notifier"
	"github.com/rs/zerolog"

	"github.com/court-vision/moxie/internal/notify"
)

// Outage tells the owners that nothing can be saved. An alert lives in the database, so this one can't, and is kept in
// memory. It looks at nothing by itself: every sender tries again at least once a minute, and each try shows how it is.
type Outage struct {
	Sender notify.Sender
	Owners []int
	Page   string
	Log    zerolog.Logger
	// After is how long it may last before anybody hears. A deploy of the database is over sooner.
	After time.Duration
	Now   func() time.Time

	mu      sync.Mutex
	since   time.Time
	tried   bool // somebody may have heard of it
	told    bool // everybody has
	telling bool
	owed    []time.Time // outages that are over, and that somebody is still to hear that of
	again   time.Time   // when to try those again
}

// between is how long to wait before the word that it is over is tried again.
const between = time.Minute

// On says that something wasn't saved.
func (o *Outage) On(why error) {
	o.mu.Lock()
	defer o.mu.Unlock()
	now := o.Now()
	if o.since.IsZero() {
		o.since = now
	}
	if o.told || o.telling || now.Sub(o.since) < o.After || o.Sender == nil || len(o.Owners) == 0 {
		return
	}
	o.telling, o.tried = true, true
	since := o.since
	go o.open(since, notify.Message{
		Key: key(since, "open"), By: notifier.WayPush, Tag: key(since, ""), URL: o.Page,
		Title: "The database isn't taking anything",
		Line:  "Metrics can't be saved, so most likely the whole app is down. Look at Postgres on Railway.",
		Body: fmt.Sprintf("Metrics haven't been saved since %s, so most likely the whole app is down.\n\nIt says: %v\n\nWhat to do: look at Postgres on Railway.",
			since.UTC().Format("Jan 2 15:04 UTC"), why),
	})
}

// Over says that something was saved.
func (o *Outage) Over() {
	o.mu.Lock()
	defer o.mu.Unlock()
	if o.tried {
		o.owed = append(o.owed, o.since)
	}
	o.since, o.tried, o.told = time.Time{}, false, false
	o.settle()
}

// settle tells the next outage that is over, if one is owed and it is time to. The lock is held.
func (o *Outage) settle() {
	if len(o.owed) == 0 || o.telling || o.Now().Before(o.again) {
		return
	}
	o.telling = true
	go o.over(o.owed[0])
}

func (o *Outage) open(since time.Time, m notify.Message) {
	went := o.send(m) == nil
	o.mu.Lock()
	defer o.mu.Unlock()
	o.telling = false
	if o.since.Equal(since) {
		o.told = went
	}
	o.settle() // it may have ended before this went out
}

func (o *Outage) over(since time.Time) {
	const line = "Metrics are saved again. What the services held in between is coming in now."
	err := o.send(notify.Message{
		Key: key(since, "closed"), By: notifier.WayPush, Tag: key(since, ""), URL: o.Page,
		Title: "Recovered: the database takes things again", Line: line, Body: line,
	})
	o.mu.Lock()
	defer o.mu.Unlock()
	o.telling = false
	if err != nil && !errors.Is(err, notify.ErrRefused) {
		o.again = o.Now().Add(between) // the next save after that tries again
		return
	}
	o.owed = o.owed[1:]
	o.settle()
}

func (o *Outage) send(m notify.Message) error {
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	err := notify.SendToAll(ctx, o.Sender, o.Owners, m)
	if err != nil {
		o.Log.Error().Err(err).Str("key", m.Key).Msg("outage_not_sent")
	}
	return err
}

func key(since time.Time, part string) string {
	name := fmt.Sprintf("%soutage-%d", notify.Named, since.Unix())
	if part != "" {
		name += "-" + part
	}
	return name
}
