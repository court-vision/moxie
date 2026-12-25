package serve

import (
	"context"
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
	told    bool
	telling bool
}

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
	o.telling = true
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
	since, told := o.since, o.told
	o.since, o.told = time.Time{}, false
	if !told {
		return
	}
	go o.over(since)
}

func (o *Outage) open(since time.Time, m notify.Message) {
	went := o.send(m)
	o.mu.Lock()
	o.telling = false
	ended := !o.since.Equal(since) // it was over before this went out
	o.told = went && !ended
	o.mu.Unlock()
	if went && ended {
		o.over(since)
	}
}

func (o *Outage) over(since time.Time) {
	const line = "Metrics are saved again. What the services held in between is coming in now."
	o.send(notify.Message{
		Key: key(since, "closed"), By: notifier.WayPush, Tag: key(since, ""), URL: o.Page,
		Title: "Recovered: the database takes things again", Line: line, Body: line,
	})
}

func (o *Outage) send(m notify.Message) bool {
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	if err := notify.SendToAll(ctx, o.Sender, o.Owners, m); err != nil {
		o.Log.Error().Err(err).Msg("outage_not_sent") // the next save that fails tries again
		return false
	}
	return true
}

func key(since time.Time, part string) string {
	name := fmt.Sprintf("metrics-outage-%d", since.Unix())
	if part != "" {
		name += "-" + part
	}
	return name
}
