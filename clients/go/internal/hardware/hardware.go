// Package hardware reads what the container that this runs in takes of its machine: its memory and its processor time, from the
// files that Linux keeps about it.
package hardware

import (
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync/atomic"
	"time"
)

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
	CPU    *float64 // in percent of one core, since the look before
}

// Meter looks again and again. It keeps the processor time that the last look found.
type Meter struct{ last atomic.Pointer[took] }

type took struct {
	at   time.Time
	used time.Duration
}

// Look reads the files, below root: "/" but in a test. The first look can't tell how busy the processor was, since that takes two.
func (m *Meter) Look(root string, now time.Time) Reading {
	var r Reading
	about, err := read(root, cpuFile)
	if err != nil {
		return r // not Linux, or one that keeps these files another way: what there is may then be about the machine it shares
	}
	if used, is := line(about, "usage_usec"); is {
		r.CPU = m.busy(took{at: now, used: time.Duration(used) * time.Microsecond})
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

func (m *Meter) busy(now took) *float64 {
	before := m.last.Swap(&now)
	if before == nil || now.used < before.used || !now.at.After(before.at) { // the first, or it started again
		return nil
	}
	percent := 100 * float64(now.used-before.used) / float64(now.at.Sub(before.at))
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
