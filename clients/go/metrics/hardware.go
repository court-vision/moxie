package metrics

import (
	"fmt"
	"log/slog"
	"os"
	"sync"

	"github.com/court-vision/moxie/clients/go/hardware"
	"github.com/court-vision/moxie/clients/go/internal/host"
	"github.com/court-vision/moxie/clients/go/internal/queue"
)

var (
	own hardware.Meter

	// A service whose container can't be read doesn't say that it measures these
	memory = sync.OnceValue(func() *Metric { return measures(hardware.Memory) })
	cpu    = sync.OnceValue(func() *Metric { return measures(hardware.CPU) })
)

func measures(m hardware.Measure) *Metric {
	return New(Spec{Name: m.Name, About: m.About, Unit: m.Unit})
}

// Hardware measures how much memory and processor the service's container takes, as service.memory and service.cpu. Call it from
// something that comes round often, such as a health check: it looks once in five minutes, and any other call does nothing.
// Requests calls it for every request, so a service that is behind it needs no call.
//
// A container is counted once, however many processes in it say so. Where Linux keeps no such files, nothing is measured.
func Hardware() {
	defer func() { // whoever asked something of the service must never notice this
		if odd := recover(); odd != nil {
			slog.Error("hardware_not_measured", "error", fmt.Sprint(odd))
		}
	}()
	here := host.Own()
	now := here.Now()
	if !queue.Process.Sends() || !own.Due(now) {
		return
	}
	seen := own.Look(hardware.Under(here.Root), now)
	once := Once(fmt.Sprintf("%s %d", container(), hardware.Slot(now)))
	if seen.Memory != nil {
		memory().OK(Value(*seen.Memory), At(now), once)
	}
	if seen.CPU != nil {
		cpu().OK(Value(*seen.CPU), At(now), once)
	}
}

// container tells this one from another that runs the same service.
func container() string {
	if id := os.Getenv("RAILWAY_REPLICA_ID"); id != "" {
		return id
	}
	name, _ := os.Hostname()
	return name
}
