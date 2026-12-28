package hardware

import (
	"testing"
	"time"
)

// Two requests come in around a boundary of five minutes, and the one from before it is the slower.
func TestALateLookDoesntUndoALaterOne(t *testing.T) {
	var m Meter
	before := time.Date(2026, 12, 28, 12, 4, 59, 0, time.UTC)
	after := before.Add(time.Second)
	used := "usage_usec 1000000\n"
	files := func(path string) (string, error) { return used, nil }
	if !m.Due(before) || !m.Due(after) {
		t.Fatal("each is the first of its five minutes")
	}
	m.Look(files, after)
	if late := m.Look(files, before); late.CPU != nil {
		t.Errorf("%g", *late.CPU)
	}
	if m.Due(before) || m.Due(after.Add(time.Second)) {
		t.Error("the later five minutes were looked at")
	}
	used = "usage_usec 4000000\n"
	if next := m.Look(files, after.Add(5*time.Minute)); next.CPU == nil || *next.CPU != 1 {
		t.Errorf("3 seconds in 5 minutes are 1%%: %v", next.CPU)
	}
}
