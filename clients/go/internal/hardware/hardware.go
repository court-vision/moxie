// Package hardware reads what the container that this runs in takes of its machine: its memory and its processor time, from the
// files that Linux keeps about it.
package hardware

import (
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

// Every is how long a look counts for: there is one in each five minutes of the clock.
const Every = 5 * time.Minute

// shortest is the least time that says how busy the processor is. Two looks may be seconds apart, around a boundary of five minutes.
const shortest = time.Minute

// A container has the first two about itself. One that is a small machine of its own has nothing in the first, and its memory is
// then the whole machine's, in the third.
const (
	memoryFile  = "sys/fs/cgroup/memory.current"
	cpuFile     = "sys/fs/cgroup/cpu.stat"
	machineFile = "proc/meminfo"
)

// Reading is what a look found. What couldn't be told is nil.
type Reading struct {
	Memory *float64 // in MB, a million bytes each
	CPU    *float64 // in percent of one core, since the last look
}

// Meter looks again and again.
type Meter struct {
	slot atomic.Int64 // the five minutes that the last look was in

	mu   sync.Mutex
	at   time.Time // when the processor time was last read
	used time.Duration
}

// slotOf is which five minutes a moment is in. None crosses midnight UTC, and what counts once does so by the day.
func slotOf(now time.Time) int64 { return now.Unix() / int64(Every/time.Second) }

// Once is what a container's readings of these five minutes have in common, whichever process looked: they count once. Another
// container of the same service has its own.
func Once(now time.Time) string {
	container := os.Getenv("RAILWAY_REPLICA_ID")
	if container == "" {
		container, _ = os.Hostname()
	}
	return fmt.Sprintf("%s %d", container, slotOf(now))
}

// Due says whether to look now. It says so to one caller in each five minutes, and not to one that comes late, with a moment
// from before the last look.
func (m *Meter) Due(now time.Time) bool {
	slot, last := slotOf(now), m.slot.Load()
	return slot > last && m.slot.CompareAndSwap(last, slot)
}

// Look reads the files, below root: "/" but in a test. The first look can't tell how busy the processor was, since that takes two.
func (m *Meter) Look(root string, now time.Time) Reading {
	var r Reading
	about, err := read(root, cpuFile)
	if err != nil {
		return r // not Linux, or one that keeps these files another way: what there is may then be about the machine it shares
	}
	if used, is := line(about, "usage_usec"); is {
		r.CPU = m.busy(time.Duration(used)*time.Microsecond, now)
	}
	if text, _ := read(root, memoryFile); text != "" {
		if bytes, err := strconv.ParseInt(strings.TrimSpace(text), 10, 64); err == nil {
			r.Memory = megabytes(bytes)
		}
	} else if text, err := read(root, machineFile); err == nil {
		all, is := line(text, "MemTotal:")
		free, too := line(text, "MemFree:")
		if is && too {
			r.Memory = megabytes((all - free) * 1024)
		}
	}
	return r
}

func (m *Meter) busy(used time.Duration, now time.Time) *float64 {
	m.mu.Lock()
	defer m.mu.Unlock()
	before, since := m.used, m.at
	if !since.IsZero() && now.Sub(since) < shortest {
		return nil // the next look goes by the one before this. Less than nothing has passed when a later look was faster
	}
	m.used, m.at = used, now
	if since.IsZero() || used < before { // it started again
		return nil
	}
	percent := 100 * float64(used-before) / float64(now.Sub(since))
	return &percent
}

func read(root, path string) (string, error) {
	text, err := os.ReadFile(filepath.Join(root, path))
	return string(text), err
}

func megabytes(bytes int64) *float64 {
	mb := float64(bytes) / 1e6
	return &mb
}

// line finds the number after a word, of a file that has a word and a number on each line.
func line(text, word string) (int64, bool) {
	for each := range strings.Lines(text) {
		if words := strings.Fields(each); len(words) > 1 && words[0] == word {
			n, err := strconv.ParseInt(words[1], 10, 64)
			return n, err == nil
		}
	}
	return 0, false
}
