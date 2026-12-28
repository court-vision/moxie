package metrics

import (
	"fmt"
	"log/slog"
	"sync"

	"github.com/court-vision/moxie/clients/go/internal/hardware"
	"github.com/court-vision/moxie/clients/go/internal/host"
	"github.com/court-vision/moxie/clients/go/internal/queue"
)

var (
	own hardware.Meter

	// A service whose container can't be read doesn't say that it measures these
	memory = sync.OnceValue(func() *Metric {
		return New(Spec{Name: "service.memory", Unit: "MB",
			About: "The memory that a service's container takes, with the files that are kept in it"})
	})
	cpu = sync.OnceValue(func() *Metric {
		return New(Spec{Name: "service.cpu", Unit: "% of a core",
			About: "How much of a processor's core a service's container took since the last look"})
	})
)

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
	seen := own.Look(here.Root, now)
	once := Once(hardware.Once(now))
	if seen.Memory != nil {
		memory().OK(Value(*seen.Memory), At(now), once)
	}
	if seen.CPU != nil {
		cpu().OK(Value(*seen.CPU), At(now), once)
	}
}
