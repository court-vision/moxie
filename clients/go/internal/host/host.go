// Package host is where the client finds the container it runs in, and the time there. Only the player puts another in its place.
package host

import (
	"sync/atomic"
	"time"
)

type Host struct {
	Root string // where its files are
	Now  func() time.Time
}

var own atomic.Pointer[Host]

func init() { own.Store(&Host{Root: "/", Now: time.Now}) }

func Own() *Host { return own.Load() }

// Pretend is that it is another.
func Pretend(h Host) { own.Store(&h) }
