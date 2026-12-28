package metrics

import (
	"slices"
	"sync"
)

type recording struct {
	mu     sync.Mutex
	points []Point
}

func (r *recording) add(point Point) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.points = append(r.points, point)
}

// Recording is for a service's own tests: until stop is called, what is measured is kept for points, and goes nowhere else.
// It is the whole process's, so tests that use it can't run beside each other.
func Recording() (points func() []Point, stop func()) {
	mine := &recording{}
	before := recorded.Swap(mine)
	return func() []Point {
		mine.mu.Lock()
		defer mine.mu.Unlock()
		return slices.Clone(mine.points)
	}, func() { recorded.Store(before) }
}
