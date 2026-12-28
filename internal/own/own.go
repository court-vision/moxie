// Package own measures the two containers that have no client in them: this service's own, and the database's.
package own

import (
	"context"
	"errors"
	"time"

	"github.com/google/uuid"
	"github.com/rs/zerolog"

	"github.com/court-vision/moxie/clients/go/hardware"
	"github.com/court-vision/moxie/internal/contract"
	"github.com/court-vision/moxie/internal/store"
)

type Store interface {
	Take(ctx context.Context, batch contract.Points) (store.Took, error)
	Declare(ctx context.Context, said contract.Metrics) (map[string]float64, error)
	// Files are the database's, by their path. One that isn't there is left out.
	Files(ctx context.Context) (map[string]string, error)
}

// Hardware measures how much memory and processor the two take, as every client does for its own service.
type Hardware struct {
	Store Store
	Files hardware.Files // of this service's container
	Log   zerolog.Logger
	Now   func() time.Time

	service, database hardware.Meter
}

// Look is called with every health check, and looks once in five minutes. A reading that can't be saved is let go of.
func (h *Hardware) Look(ctx context.Context) {
	now := h.Now()
	if !h.service.Due(now) {
		return
	}
	err := h.save(ctx, "moxie", hardware.Container(), h.service.Look(h.Files, now), now)
	files, unread := h.Store.Files(ctx)
	if unread == nil {
		unread = h.save(ctx, "postgres", "postgres", h.database.Look(in(files), now), now)
	}
	if err := errors.Join(err, unread); err != nil {
		h.Log.Warn().Err(err).Msg("hardware_not_measured")
	}
}

func in(files map[string]string) hardware.Files {
	return func(path string) (string, error) {
		if text, there := files[path]; there {
			return text, nil
		}
		return "", errors.New("the database has no " + path)
	}
}

// onces makes the id of what counts once, as in every client (the README has it). A deploy has two of us for a moment, and both
// look at the one database.
var onces = uuid.MustParse("6f0c3b0e-3d0b-5c0a-9a52-6d0d1b7b5a11")

func (h *Hardware) save(ctx context.Context, service, container string, seen hardware.Reading, now time.Time) error {
	points := contract.Points{Service: service}
	what := contract.Metrics{Service: service, Adds: true}
	add := func(measure hardware.Measure, value *float64) {
		if value != nil {
			id := uuid.NewSHA1(onces, []byte(measure.Name+" ok "+hardware.Once(container, now)))
			points.Points = append(points.Points,
				contract.Point{ID: id, At: now, Metric: measure.Name, Outcome: contract.OK, Value: value})
			what.Metrics = append(what.Metrics, contract.Metric{Name: measure.Name, About: measure.About, Unit: measure.Unit})
		}
	}
	add(hardware.Memory, seen.Memory)
	add(hardware.CPU, seen.CPU)
	if len(points.Points) == 0 {
		return nil // Linux keeps no such files here
	}
	took, err := h.Store.Take(ctx, points)
	if err == nil && len(took.Unsaid) > 0 {
		_, err = h.Store.Declare(ctx, what)
	}
	return err
}
