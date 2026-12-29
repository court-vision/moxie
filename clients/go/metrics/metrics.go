// Package metrics is for little checks in the code, and what a service measures.
//
//	var moves = metrics.New(metrics.Spec{
//		Name: "espn.move", About: "A move we sent to ESPN", Subject: "source", Unit: "ms",
//		Alerts: []metrics.InARow{{Count: 3, Across: "team", Level: metrics.Critical,
//			Title: "ESPN isn't taking our moves", Do: "ESPN may have changed its write API. Check one move by hand."}},
//	})
//
//	moves.OK(metrics.On("pickup"), metrics.Label("team", 25), metrics.Took(time.Since(began)))
//	moves.Refused("roster is full", metrics.On("pickup"), metrics.Label("team", 25))        // a normal no, which no rule counts
//	moves.Failed("ESPN gave no reason", metrics.On("pickup"), metrics.Label("team", 25))
//
//	run := moves.Begin(metrics.On("pickup"), metrics.Label("team", 25))        // or this, which times it and sees how it ended
//	defer run.End(&err)
//
//	var prices = metrics.NewCheck(metrics.CheckSpec{
//		Name: "board.prices", About: "A board has enough prices", Subject: "board", Level: metrics.Warning,
//		Do: "The morning build stored a short board. See the Model page.",
//	})
//
//	prices.Is(len(rows) > 300, metrics.On("points"), metrics.Value(float64(len(rows))))
//
// A metric is a problem when so many fail in a row (Alerts), when they fail too often (Often), when they take too long (Over a
// limit) or when nothing comes any more (Silent). It may have a rule of each kind.
//
// Declare one in a package's variables, beside the code that it is about. A label or a subject is an id or one of a small set,
// never a name, an address or what somebody wrote.
//
// A service calls Start once it runs and Stop before it ends. Until Start, and without an address to send to, nothing is kept,
// so a test or a local run needs neither. Nothing here panics but a declaration that is wrong, and nothing waits: a point goes
// in a queue in memory, and a goroutine that lives only while there is something to send sends it. Flush alone waits, for a
// caller that is about to have its points read back.
package metrics

import (
	"log/slog"
	"sync/atomic"
	"time"

	"github.com/court-vision/typestry/go/metrics"

	"github.com/court-vision/moxie/clients/go/internal/queue"
)

// Point is one thing that happened, as the metrics proxy takes it.
type Point = metrics.Point

// Level is how loud an alert is.
type Level = metrics.Level

const (
	Warning  = metrics.LevelWarning  // something to look at. It waits for the morning's email
	Critical = metrics.LevelCritical // something to stop for. It is sent at once
)

// Settings is where a service sends what it measures.
type Settings struct {
	Service    string
	URL, Token string       // of the metrics proxy. Without them nothing is kept
	Log        *slog.Logger // hears what became of the sending. Left out, it is slog's default
}

// Start is called once the service runs.
func Start(s Settings) {
	if s.Log == nil {
		s.Log = slog.Default()
	}
	switch {
	case s.URL != "" && s.Token != "":
		key.Store(&s.Token)
		queue.Process.Start(s.Service, queue.PostsTo(s.URL, s.Token), s.Log)
	case s.URL != "" || s.Token != "":
		s.Log.Warn("metrics_off", "why", "there is only one of an address and a token")
	default:
		s.Log.Info("metrics_off", "why", "no address to send them to")
	}
}

// Stop is called before the service ends. What is queued is sent once more, for as long as the timeout.
func Stop(timeout time.Duration) { queue.Process.Stop(timeout) }

// Flush is only for where somebody is about to read what was just measured: it waits until that is sent, and says whether all
// of it was taken in that time.
func Flush(timeout time.Duration) bool { return queue.Process.Flush(timeout) }

var recorded atomic.Pointer[recording]

func add(point *Point) {
	if into := recorded.Load(); into != nil {
		into.add(*point)
		return
	}
	queue.Process.Add(point)
}
