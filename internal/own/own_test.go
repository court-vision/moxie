package own

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/rs/zerolog"

	"github.com/court-vision/moxie/internal/contract"
	"github.com/court-vision/moxie/internal/store"
)

type fake struct {
	files map[string]string
	err   error // of reading them
	known map[string]bool
	got   []string
	ids   []uuid.UUID
}

func (f *fake) Files(context.Context) (map[string]string, error) { return f.files, f.err }

func (f *fake) Take(_ context.Context, b contract.Points) (took store.Took, _ error) {
	for _, p := range b.Points {
		f.ids = append(f.ids, p.ID)
		f.got = append(f.got, fmt.Sprintf("%s %s %g", b.Service, p.Metric, *p.Value))
		if !f.known[b.Service+p.Metric] {
			took.Unsaid = append(took.Unsaid, p.Metric)
		}
	}
	return took, nil
}

func (f *fake) Declare(_ context.Context, m contract.Metrics) (map[string]float64, error) {
	if !m.Adds {
		return nil, errors.New("these are all it has")
	}
	for _, one := range m.Metrics {
		f.known[m.Service+one.Name] = true
		f.got = append(f.got, fmt.Sprintf("%s measures %s", m.Service, one.Name))
	}
	return nil, nil
}

func (f *fake) said() string {
	said := strings.Join(f.got, ", ")
	f.got = nil
	return said
}

func TestBothAreLookedAtOnceInFiveMinutes(t *testing.T) {
	const memory, cpu = "/sys/fs/cgroup/memory.current", "/sys/fs/cgroup/cpu.stat"
	now := time.Date(2026, 12, 28, 12, 0, 0, 0, time.UTC)
	db := &fake{known: map[string]bool{}, files: map[string]string{memory: "688000000\n", cpu: "usage_usec 1000000\n"}}
	service := map[string]string{cpu: "usage_usec 500000\n", "/proc/meminfo": "MemTotal: 40000 kB\nMemFree: 20000 kB\n"}
	var log bytes.Buffer
	h := &Hardware{Store: db, Files: in(service), Log: zerolog.New(&log), Now: func() time.Time { return now }}

	h.Look(t.Context())
	h.Look(t.Context())
	if got := db.said(); got != "moxie service.memory 20.48, moxie measures service.memory, "+
		"postgres service.memory 688, postgres measures service.memory" {
		t.Error(got)
	}
	now = now.Add(5 * time.Minute)
	db.files[cpu], service[cpu] = "usage_usec 16000000\n", "usage_usec 3500000\n"
	h.Look(t.Context())
	if got := db.said(); got != "moxie service.memory 20.48, moxie service.cpu 1, moxie measures service.memory, moxie measures service.cpu, "+
		"postgres service.memory 688, postgres service.cpu 5, postgres measures service.memory, postgres measures service.cpu" {
		t.Error(got)
	}
	if log.Len() > 0 {
		t.Error(log.String())
	}

	now = now.Add(5 * time.Minute)
	db.err = errors.New("no such function")
	h.Look(t.Context())
	if got := db.said(); got != "moxie service.memory 20.48, moxie service.cpu 0" || !strings.Contains(log.String(), "no such function") {
		t.Error(got, log.String())
	}
}

func TestWhereNothingCanBeRead(t *testing.T) {
	db := &fake{files: map[string]string{"/proc/meminfo": "MemTotal: 40000 kB\nMemFree: 20000 kB\n"}}
	h := &Hardware{Store: db, Files: func(string) (string, error) { return "", os.ErrNotExist }, Log: zerolog.Nop(), Now: time.Now}
	if h.Look(t.Context()); db.said() != "" {
		t.Error(db.got)
	}
}

// A deploy has two of us for a moment, and both look at the one database.
func TestTwoOfUsCountOnce(t *testing.T) {
	files := map[string]string{"/sys/fs/cgroup/cpu.stat": "usage_usec 1\n", "/sys/fs/cgroup/memory.current": "1000000\n"}
	db := &fake{files: files, known: map[string]bool{}}
	for at, replica := range []string{"old", "new"} {
		t.Setenv("RAILWAY_REPLICA_ID", replica)
		now := time.Date(2026, 12, 28, 12, 1+at, 0, 0, time.UTC)
		(&Hardware{Store: db, Files: in(files), Log: zerolog.Nop(), Now: func() time.Time { return now }}).Look(t.Context())
	}
	if len(db.ids) != 4 || db.ids[0] == db.ids[2] || db.ids[1] != db.ids[3] {
		t.Errorf("each has its own and the database's: %v", db.ids)
	}
}
