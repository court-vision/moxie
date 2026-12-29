package metrics

import (
	"crypto/subtle"
	"net/http"
	"sync"
	"sync/atomic"

	"github.com/court-vision/moxie/clients/go/internal/hardware"
	"github.com/court-vision/moxie/clients/go/internal/host"
)

var (
	own     hardware.Meter
	looking sync.Mutex // held by who looks, from reading the time until the meter has what it found

	// A service that never looks doesn't say that it measures these
	memory = sync.OnceValue(func() *Metric {
		return New(Spec{Name: "service.memory", Unit: "MB",
			About: "The memory that a service's container takes, with the files that are kept in it"})
	})
	cpu = sync.OnceValue(func() *Metric {
		return New(Spec{Name: "service.cpu", Unit: "% of a core",
			About: "How much of a processor's core a service's container took since the last look"})
	})

	key atomic.Pointer[string] // the token that Start was given
)

// Hardware measures how much memory and processor the service's container takes now, as service.memory and service.cpu. It keeps
// no time: whoever has a clock says when. ServeHardware is how one asks from outside. While one looks, another has nothing to add.
//
// Where Linux keeps no such files, nothing is measured.
func Hardware() {
	if !looking.TryLock() {
		return
	}
	defer looking.Unlock()
	here := host.Own()
	now := here.Now()
	seen := own.Look(here.Root, now)
	if seen.Memory != nil {
		memory().OK(Value(*seen.Memory), At(now))
	}
	if seen.CPU != nil {
		cpu().OK(Value(*seen.CPU), At(now))
	}
}

// ServeHardware has the service measure its hardware each time it is asked, for a clock to call:
//
//	mux.HandleFunc("POST /hardware", metrics.ServeHardware())
//
// Who asks brings the token that Start was given, as a bearer. Until Start nobody has the right one.
func ServeHardware() http.HandlerFunc {
	memory()
	cpu()
	return func(w http.ResponseWriter, r *http.Request) {
		token := key.Load()
		if token == nil || subtle.ConstantTimeCompare([]byte(r.Header.Get("Authorization")), []byte("Bearer "+*token)) != 1 {
			http.Error(w, "needs the token of the metrics proxy", http.StatusUnauthorized)
			return
		}
		Hardware()
		w.WriteHeader(http.StatusNoContent)
	}
}
