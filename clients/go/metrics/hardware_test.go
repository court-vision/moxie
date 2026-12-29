package metrics_test

import (
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/court-vision/moxie/clients/go/internal/host"
	"github.com/court-vision/moxie/clients/go/metrics"
)

func TestOneLookAtATime(t *testing.T) {
	root, before := t.TempDir(), *host.Own()
	defer host.Pretend(before)
	files := filepath.Join(root, "sys/fs/cgroup")
	if err := os.MkdirAll(files, 0o755); err != nil {
		t.Fatal(err)
	}
	for name, text := range map[string]string{"cpu.stat": "usage_usec 1000000\n", "memory.current": "5000000\n"} {
		if err := os.WriteFile(filepath.Join(files, name), []byte(text), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	began, goOn := make(chan bool), make(chan bool)
	host.Pretend(host.Host{Root: root, Now: func() time.Time {
		began <- true
		<-goOn
		return time.Now()
	}})
	points := recorded(t, func() {
		done := make(chan bool)
		go func() {
			metrics.Hardware()
			close(done)
		}()
		<-began
		metrics.Hardware() // it would wait for `began` to be read, were it to look
		close(goOn)
		<-done
	})
	if len(points) != 1 || points[0].Metric != "service.memory" {
		t.Errorf("%+v", points)
	}
}
