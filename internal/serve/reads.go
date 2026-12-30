package serve

import (
	"context"
	"errors"
	"net/http"
	"time"

	"github.com/danielgtaylor/huma/v2"

	"github.com/court-vision/moxie/internal/contract"
	"github.com/court-vision/moxie/internal/reads"
)

// Reads answers what is here. It knows no table but the four of this service, and is asked in these four ways only.
type Reads interface {
	Now(ctx context.Context) (contract.Now, error)
	Metrics(ctx context.Context, ask contract.AskMetrics) (contract.MetricsMeasured, error)
	Totals(ctx context.Context, ask contract.AskTotals) (contract.Totals, error)
	Points(ctx context.Context, ask contract.AskPoints) (contract.PointsKept, error)
}

const readTime = 20 * time.Second // they wait for each other

type (
	asked[T any]    struct{ Body T }
	answered[T any] struct{ Body T }
)

func (s *Server) reads(api huma.API) {
	read(s, api, "read_now", "/v1/read/now", "What is going on? The last 24 hours of everything, and what is wrong.",
		func(ctx context.Context, _ *struct{}) (contract.Now, error) { return s.Reads.Now(ctx) })
	read(s, api, "read_metrics", "/v1/read/metrics", "What is measured, how did it go over some days, and what was wrong?",
		func(ctx context.Context, in *asked[contract.AskMetrics]) (contract.MetricsMeasured, error) {
			return s.Reads.Metrics(ctx, in.Body)
		})
	read(s, api, "read_totals", "/v1/read/totals", "How many points were there, how did they go and how big were they?",
		func(ctx context.Context, in *asked[contract.AskTotals]) (contract.Totals, error) {
			return s.Reads.Totals(ctx, in.Body)
		})
	read(s, api, "read_points", "/v1/read/points", "The points themselves: the newest, or the slowest.",
		func(ctx context.Context, in *asked[contract.AskPoints]) (contract.PointsKept, error) {
			return s.Reads.Points(ctx, in.Body)
		})
}

// read is one of them. A read that fails says nothing about saving points, so it is no outage.
func read[I, O any](s *Server, api huma.API, id, path, summary string, find func(context.Context, *I) (O, error)) {
	huma.Register(api, huma.Operation{OperationID: id, Method: http.MethodPost, Path: path, Summary: summary},
		func(ctx context.Context, in *I) (*answered[O], error) {
			ctx, cancel := context.WithTimeout(ctx, readTime)
			defer cancel()
			found, err := find(ctx, in)
			switch {
			case err == nil:
				return &answered[O]{found}, nil
			case errors.Is(err, reads.ErrTooMany), errors.Is(err, reads.ErrNoTime):
				return nil, huma.Error422UnprocessableEntity(err.Error())
			case errors.Is(err, reads.ErrTooSlow):
				s.Log.Warn().Str("read", id).Msg("read_stopped")
				return nil, huma.Error504GatewayTimeout(err.Error())
			}
			s.Log.Error().Err(err).Str("read", id).Msg("not_read")
			return nil, huma.Error503ServiceUnavailable("not known now, ask again")
		})
}
