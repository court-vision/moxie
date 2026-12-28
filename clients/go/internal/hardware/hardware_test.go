package hardware

import (
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"
)

// Two requests come in around a boundary of five minutes, and the one from before it is the slower.
func TestALateLookDoesntUndoALaterOne(t *testing.T) {
	var m Meter
	before := time.Date(2026, 12, 28, 12, 4, 59, 0, time.UTC)
	after := before.Add(time.Second)
	root := t.TempDir()
	used := func(usec string) {
		file := filepath.Join(root, cpuFile)
		if err := errors.Join(os.MkdirAll(filepath.Dir(file), 0o700), os.WriteFile(file, []byte("usage_usec "+usec+"\n"), 0o600)); err != nil {
			t.Fatal(err)
		}
	}
	used("1000000")
	if !m.Due(before) || !m.Due(after) {
		t.Fatal("each is the first of its five minutes")
	}
	m.Look(root, after)
	if late := m.Look(root, before); late.CPU != nil {
		t.Errorf("%g", *late.CPU)
	}
	if m.Due(before) || m.Due(after.Add(time.Second)) {
		t.Error("the later five minutes were looked at")
	}
	used("4000000")
	if next := m.Look(root, after.Add(Every)); next.CPU == nil || *next.CPU != 1 {
		t.Errorf("3 seconds in 5 minutes are 1%%: %v", next.CPU)
	}
}
